package engine

import (
	"context"
	"fmt"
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
//   - 只允许「并行安全 + 无需审批」的只读工具；写操作/审批类/控制类直接拒绝整批
//     （否则会出现「同时弹一堆审批框」这种没法用的场景）；
//   - 子 Agent 角色下，内层工具还要过 subToolAllowed（第二道闸）；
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
		sub, _ := m["args"].(map[string]any)
		if sub == nil {
			sub = map[string]any{}
		}
		label, _ := m["label"].(string)
		if reason := r.parallelWhyNot(name); reason != "" {
			return tools.ErrorResult("INVALID_ARGS",
				fmt.Sprintf("jobs[%d] 不能用 run_parallel：%s（%s）", i, name, reason),
				"只能放「并行安全 + 只读 + 无需审批」的工具；写操作请单独调，让它自己走审批").Content, "continue"
		}
		jobs = append(jobs, parallelJob{Tool: name, Args: sub, Label: label})
	}

	// 2) 抢占式工作池：N 个 worker 抢同一条队列。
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

	// 3) 汇总成一份紧凑文本（模型看到的是结论 + 计数，不是原始中间数据）。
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

// parallelWhyNot 说明某工具为什么不能进 run_parallel（空串 = 可以）。
func (r *runtimeImpl) parallelWhyNot(name string) string {
	e := r.e
	if strings.HasPrefix(name, "mcp__") {
		if e.mcpReadOnly(name) {
			return ""
		}
		return "MCP 工具带写副作用"
	}
	spec, ok := e.reg.SpecOf(name)
	if !ok {
		return "未注册的工具"
	}
	if !spec.ParallelSafe {
		return "不是并行安全的（会并发写同一处）"
	}
	if spec.RequiresApproval {
		return "需要审批（并行会同时弹多个审批框）"
	}
	if spec.Class == string(protocol.ClassControl) {
		return "控制类工具（改流程的，不该并行）"
	}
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
		"tool":  tools.Str("要调的工具名（并行安全、只读、无需审批）"),
		"args":  tools.Str("该工具的参数对象"),
		"label": tools.Str("可选：这个子任务干什么（出现在结果里，方便回看）"),
	}, "tool")
	return tools.Spec{
		Name: "run_parallel",
		Description: "一次并行跑多个工具调用（工作池，并发度 = CPU 核数×2；谁先跑完谁补下一条）。" +
			"什么时候用：要同时读多个文件 / 查多个 pattern / 做多条互不依赖的检查，一次调用搞定，省很多轮。" +
			"什么时候别用：子任务之间有依赖（先看 A 才知道 B 怎么弄）→ 分开调；" +
			"写操作 / 需要审批的 / shell → 不能放进来（会整批报错）。" +
			"每个子任务结果截到 2000 字，所以只拿结论、别指望拿全文。",
		Parameters: tools.SchemaOf(map[string]any{
			"jobs": tools.Arr("要并行跑的子任务列表（≤64）", jobsSchema),
		}, "jobs"),
		ParallelSafe: false, ReadOnly: true, Class: string(protocol.ClassCapability),
	}
}
func (t *runParallelTool) Execute(ctx context.Context, call tools.Call) tools.Result {
	return tools.ErrorResult("TOOL_EXECUTION_FAILED", "run_parallel 由引擎实现，不该走到这里", "")
}
