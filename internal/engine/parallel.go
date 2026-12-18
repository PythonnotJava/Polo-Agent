package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"

	"polo-agent/internal/protocol"
	"polo-agent/internal/tools"
)

// 批量执行的边界。
const (
	// parallelMaxJobs 一次 run_parallel 最多放多少个子任务（防止模型一口气塞 1000 个）。
	parallelMaxJobs = 64
	// parallelMaxResultChars 每个子任务回给模型的内容上限（超过就截，避免中间数据灌爆上下文）。
	parallelMaxResultChars = 2000
	// parallelMaxTotalChars 整批返回的总上限。
	parallelMaxTotalChars = 24000
	// parallelMaxWorkersCap 并发上限的天花板（核数 *2，但别开到离谱）。
	parallelMaxWorkersCap = 64
)

// parallelWorkers 按「CPU 核数 * 2」定并发度。
func parallelWorkers() int {
	n := runtime.NumCPU() * 2
	if n < 2 {
		n = 2
	}
	if n > parallelMaxWorkersCap {
		n = parallelMaxWorkersCap
	}
	return n
}

// parallelJob 是一个子任务：调哪个工具、传什么参数。
type parallelJob struct {
	Tool  string         `json:"tool"`
	Args  map[string]any `json:"args"`
	Label string         `json:"label,omitempty"`
}

// parallelJobResult 是一个子任务的结果。
type parallelJobResult struct {
	Index    int    `json:"index"`
	Tool     string `json:"tool"`
	Label    string `json:"label,omitempty"`
	OK       bool   `json:"ok"`
	Content  string `json:"content,omitempty"`
	Duration int64  `json:"durationMs"`
}

// RunParallel 执行一批并行子任务（工作池 + 抢占式队列）。
// 由 agent 内核的 runOne 在收到 run_parallel 时调进来（内核不碰 concurrency 细节）。
//
// 设计要点：
//   - 并发度 = CPU 核数 * 2（不是固定 8）；
//   - 队列是「谁跑完谁取下一条」的抢占式，不是静态分片 —— 慢任务不会拖住别人；
//   - **读写删改都能放进来**，唯一的要求是「互不冲突」：
//     同一路径不能出现在两个 job 里（读+写同一文件也是冲突）、一个批次最多 1 条 shell_exec、
//     shell 不与写操作同批（命令字符串看不出它会碰哪个文件）；
//     「有没有前后依赖」由模型自己判断（它的活），「有没有硬冲突」由这里拦（我们的活）；
//   - 控制类工具（self_check / ask_user / pref_* / watch_* / route_message …）不能并行 ——
//     它们改的是流程本身，混在一起没有意义；
//   - 需要审批的工具可以并行：审批卡会各自弹（auto 模式直接过）；
//   - 子 Agent 角色下，内层工具还要过 subToolAllowed（第二道闸，仍然只读）；
//   - 每个子任务结果截到 2000 字、整批截到 24000 字：模型拿到的是结论不是中间数据。
func (r *runtimeImpl) RunParallel(ctx context.Context, runID, callID string, args map[string]any) (string, string) {
	e := r.e
	if runID == "" {
		runID = r.runID
	}
	raw, _ := args["jobs"]
	list, ok := raw.([]any)
	if !ok || len(list) == 0 {
		return tools.ErrorResult("INVALID_ARGS", "jobs 必须是非空数组",
			`{"jobs":[{"tool":"fs_read","args":{"path":"a.md"}},{"tool":"fs_search","args":{"pattern":"TODO"}}]}`).Content, "continue"
	}
	if len(list) > parallelMaxJobs {
		return tools.ErrorResult("INVALID_ARGS",
			fmt.Sprintf("jobs 太多了（%d > %d），请分批", len(list), parallelMaxJobs), "").Content, "continue"
	}

	// 1) 逐个校验（任一不合规 → 整批拒绝；静默跳过会让模型以为它跑了）
	jobs := make([]parallelJob, 0, len(list))
	for i, it := range list {
		m, ok := it.(map[string]any)
		if !ok {
			return tools.ErrorResult("INVALID_ARGS", fmt.Sprintf("jobs[%d] 不是对象", i), "").Content, "continue"
		}
		name, _ := m["tool"].(string)
		name = strings.TrimSpace(name)
		if name == "" {
			return tools.ErrorResult("INVALID_ARGS", fmt.Sprintf("jobs[%d] 缺 tool", i), "").Content, "continue"
		}
		if name == "run_parallel" {
			return tools.ErrorResult("INVALID_ARGS", "run_parallel 不能嵌套自己", "").Content, "continue"
		}
		sub := argsOf(m["args"])
		label, _ := m["label"].(string)
		if reason := r.parallelWhyNot(name); reason != "" {
			return tools.ErrorResult("INVALID_ARGS",
				fmt.Sprintf("jobs[%d] 不能用 run_parallel：%s（%s）", i, name, reason),
				"读写删改都能进来，只要互不冲突；控制类工具（self_check / ask_user / pref_* / watch_*）不能放").Content, "continue"
		}
		jobs = append(jobs, parallelJob{Tool: name, Args: sub, Label: label})
	}

	// 2) 冲突检查：「有没有前后依赖」是模型的活，「有没有硬冲突」是本地的活。
	//    - 同一个 path 不能出现在两个 job 里（读+写同一文件也算冲突）
	//    - shell 是工作区级互斥：一个批次最多 1 条 shell_exec / shell_exec_background
	seen := map[string]int{}
	shellJobs := 0
	writeJobs := 0
	for i, j := range jobs {
		if j.Tool == "shell_exec" || j.Tool == "shell_exec_background" {
			shellJobs++
			if shellJobs > 1 {
				return tools.ErrorResult("INVALID_ARGS",
					fmt.Sprintf("jobs[%d] 是第 %d 条 shell：shell 是工作区级互斥，一个批次里最多放 1 条", i, shellJobs),
					"把 shell 单独调（它本来就独占），其余读/写可以继续并行").Content, "continue"
			}
		}
		if isPathWriteTool(j.Tool) {
			writeJobs++
		}
		for _, k := range conflictKeys(j.Tool, j.Args) {
			if prev, dup := seen[k]; dup {
				return tools.ErrorResult("INVALID_ARGS",
					fmt.Sprintf("jobs[%d] 和 jobs[%d] 冲突：都碰 %s", i, prev, k),
					"同一个路径的读/写/删不要放同一批（谁先跑结果都不一样）；拆成两次调用").Content, "continue"
			}
			seen[k] = i
		}
	}
	// shell 的命令字符串看不出它会碰哪些文件，所以「shell + 写操作」同批 = 无法判定冲突。
	if shellJobs > 0 && writeJobs > 0 {
		return tools.ErrorResult("INVALID_ARGS",
			fmt.Sprintf("批次里既有 shell 又有 %d 个写操作：shell 的命令看不出会碰哪个文件，判不了冲突", writeJobs),
			"shell 和 fs_write/fs_delete 分两批调（读操作可以和 shell 同批）").Content, "continue"
	}

	// 3) 抢占式工作池：N 个 worker 抢同一条队列。
	workers := parallelWorkers()
	if workers > len(jobs) {
		workers = len(jobs)
	}
	results := make([]parallelJobResult, len(jobs))
	var cursor int64 = -1
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(atomic.AddInt64(&cursor, 1))
				if i >= len(jobs) {
					return
				}
				job := jobs[i]
				start := nowUTC()
				call := tools.Call{
					ID:   fmt.Sprintf("%s#%d", callID, i),
					Name: job.Tool, Args: job.Args,
				}
				res := e.executeTool(ctx, r.role, runID, call)
				results[i] = parallelJobResult{
					Index: i, Tool: job.Tool, Label: job.Label, OK: res.OK,
					Content:  capText(res.Content, parallelMaxResultChars),
					Duration: nowUTC().Sub(start).Milliseconds(),
				}
			}
		}()
	}
	wg.Wait()

	// 4) 汇总成一份紧凑文本（模型看到的是结论 + 计数，不是原始中间数据）。
	okCount := 0
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("并行跑了 %d 个子任务（并发度 %d）：\n", len(jobs), workers))
	for _, jr := range results {
		if jr.OK {
			okCount++
		}
		head := fmt.Sprintf("\n--- [%d] %s", jr.Index, jr.Tool)
		if jr.Label != "" {
			head += " (" + jr.Label + ")"
		}
		status := "FAILED"
		if jr.OK {
			status = "ok"
		}
		head += fmt.Sprintf(" %s %dms ---\n", status, jr.Duration)
		sb.WriteString(head)
		sb.WriteString(jr.Content)
		sb.WriteString("\n")
	}
	sb.WriteString(fmt.Sprintf("\n合计：%d/%d 成功。", okCount, len(jobs)))
	out := sb.String()
	if len(out) > parallelMaxTotalChars {
		out = out[:parallelMaxTotalChars] + "\n[整批输出过长已截断 —— 请缩小 jobs 或减少每个任务的返回量]"
	}
	return out, "continue"
}

// argsOf 解析子任务的 args：正常是对象；也容错「模型把 JSON 当字符串传」的情况
// （实测 deepseek 会这么干，然后被拒两次才改——不该让模型背这个锅）。
func argsOf(v any) map[string]any {
	switch x := v.(type) {
	case map[string]any:
		return x
	case string:
		if strings.TrimSpace(x) == "" {
			return map[string]any{}
		}
		var m map[string]any
		if json.Unmarshal([]byte(x), &m) == nil && m != nil {
			return m
		}
		return map[string]any{}
	}
	return map[string]any{}
}

// conflictKeys 返回这次调用「占用的资源键」。同一个键在一批里出现两次 = 冲突。
//
// 只对带 path 的文件类工具产生键（读也算）：fs_read / fs_list / fs_write / fs_delete。
// 读也算的原因：读和写同一个文件就是「前者依赖后者」——谁先跑结果都不一样。
// 其它工具（fs_search 的 glob、shell 的命令）没法从参数上判定冲突，靠下面的 shell 计数兜。
func conflictKeys(tool string, args map[string]any) []string {
	switch tool {
	case "fs_read", "fs_list", "fs_write", "fs_delete":
		if p, ok := args["path"].(string); ok && strings.TrimSpace(p) != "" {
			return []string{"path:" + normPath(p)}
		}
	}
	return nil
}

// normPath 归一化路径：反斜杠转正斜杠、去掉 . 和 ..、统一小写（Windows 大小写不敏感）。
func normPath(p string) string {
	p = strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	p = path.Clean("/" + p)
	return strings.ToLower(p)
}

// isPathWriteTool 判断是不是「带 path 的写操作」（可以并行，但要过冲突检测）。
func isPathWriteTool(name string) bool {
	return name == "fs_write" || name == "fs_delete"
}

// parallelWhyNot 说明某工具为什么不能进 run_parallel（空串 = 可以）。
func (r *runtimeImpl) parallelWhyNot(name string) string {
	e := r.e
	if strings.HasPrefix(name, "mcp__") {
		if e.mcpReadOnly(name) {
			return ""
		}
		// 写入型 MCP 工具的参数字段名各家不同，判不了冲突 → 不放进来
		return "写入型 MCP 工具无法判定冲突（参数里没有统一的 path）"
	}
	spec, ok := e.reg.SpecOf(name)
	if !ok {
		return "未注册的工具"
	}
	// 控制类（self_check / ask_user / pref_* / watch_* / route_message / shell_job_* …）
	// 改的是流程本身，并行没意义 —— 一律拒。
	if spec.Class == string(protocol.ClassControl) {
		return "控制类工具（改流程的，不该并行）"
	}
	// 其余（读 + fs_write/fs_delete + shell_exec）都放行，冲突由下面单独检查。
	// 注意：ParallelSafe=false 现在**不再是**拒绝理由 —— 写操作只要路径不撞就能并行。
	switch r.role {
	case protocol.RoleSub:
		if !subToolAllowed(name, e) {
			return "子 Agent 只能调只读工具"
		}
	case protocol.RoleChat:
		if !inList(chatWhitelist, name) {
			return "对话轨只能调白名单里的工具"
		}
	}
	return ""
}

func inList(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// capText 截断超长文本。
func capText(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + fmt.Sprintf("\n[已截断：%d 字 → %d 字]", len(s), max)
}

// runParallelTool 是 run_parallel 的 Spec 载体（真正执行在 runtimeImpl.RunParallel）。
type runParallelTool struct{}

func (t *runParallelTool) ID() string { return "builtin.run_parallel" }
func (t *runParallelTool) Spec() tools.Spec {
	jobsSchema := tools.SchemaOf(map[string]any{
		"tool":  tools.Str("要调的工具名（读写删改都行，只要不冲突；控制类工具不行）"),
		"args":  tools.AnyObj("该工具的参数对象（原样转发，键名看那个工具的定义）"),
		"label": tools.Str("可选：这个子任务干什么（出现在结果里，方便回看）"),
	}, "tool")
	return tools.Spec{
		Name: "run_parallel",
		Description: "一次并行跑多个工具调用（工作池，并发度 = CPU 核数×2；谁先跑完谁补下一条）。" +
			"**读写删改都能放进来，只要互不冲突**：" +
			"(1) 同一个路径不要出现在两个 job 里（读+写同一文件也算冲突，谁先跑结果都不一样）；" +
			"(2) 一个批次最多 1 条 shell_exec（shell 是工作区级互斥）；" +
			"(3) 任务之间如果有前后依赖（要先看 A 的结果才知道 B 怎么做）→ 不要放同一批，分开调；" +
			"(4) 控制类工具（self_check / ask_user / pref_* / watch_* / route_message）不能放。" +
			"冲突/越界会整批被拒并告诉你哪两个 job 撞了。每个子任务结果截到 2000 字，只拿结论别指望全文。",
		Parameters: tools.SchemaOf(map[string]any{
			"jobs": tools.Arr("要并行跑的子任务列表（≤64）", jobsSchema),
		}, "jobs"),
		ParallelSafe: false, ReadOnly: true, Class: string(protocol.ClassCapability),
	}
}
func (t *runParallelTool) Execute(ctx context.Context, call tools.Call) tools.Result {
	return tools.ErrorResult("TOOL_EXECUTION_FAILED", "run_parallel 由引擎实现，不该走到这里", "")
}
