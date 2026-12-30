package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"polo-agent/internal/protocol"
	"polo-agent/internal/tools"
)

// 批量执行的边界。
const (
	// parallelMaxJobs 一次 run_parallel 最多放多少个子任务（防止模型一口气塞 1000 个）。
	parallelMaxJobs = 512
	// parallelMaxResultChars 每个子任务回给模型的内容上限（超过就截，避免中间数据灌爆上下文）。
	parallelMaxResultChars = 2000
	// parallelMaxTotalChars 整批返回的总上限。
	parallelMaxTotalChars = 24000
)

func parallelWorkers() int { return tools.QueueLimit() }

func (r *runtimeImpl) ToolAccess(name string, args map[string]any) tools.Access {
	if strings.HasPrefix(name, "mcp__") && r.e.mcpReadOnly(name) {
		// 只读 MCP 的具体作用域未知，与整个工作区的写操作互斥。
		return tools.WorkspaceRead()
	}
	return tools.ToolAccess(r.WorkspaceRoot(), name, args)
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

// RunParallel 先校验整批参数和权限，再按资源范围调度。每个子调用各自经过
// executeTool 的写租约、审批、沙箱和事件回传，结果按 jobs 的顺序汇总。
func (r *runtimeImpl) RunParallel(ctx context.Context, runID, callID string, args map[string]any) (string, string) {
	e := r.e
	if runID == "" {
		runID = r.runID
	}
	list, ok := args["jobs"].([]any)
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
		if name == "run_parallel" || name == "parallel" {
			return tools.ErrorResult("INVALID_ARGS", "并行工具不能嵌套调用", "").Content, "continue"
		}
		sub := argsOf(m["args"])
		if sub == nil {
			return tools.ErrorResult("INVALID_ARGS", fmt.Sprintf("jobs[%d].args 必须是 JSON 对象", i), "").Content, "continue"
		}
		label, _ := m["label"].(string)
		if reason := r.parallelWhyNot(name); reason != "" {
			return tools.ErrorResult("INVALID_ARGS",
				fmt.Sprintf("jobs[%d] 不能放入并行队列：%s（%s）", i, name, reason),
				"控制类工具请单独调用").Content, "continue"
		}
		jobs = append(jobs, parallelJob{Tool: name, Args: sub, Label: label})
	}

	workers := min(parallelWorkers(), len(jobs))
	access := make([]tools.Access, len(jobs))
	results := make([]parallelJobResult, len(jobs))
	for i, job := range jobs {
		access[i] = r.ToolAccess(job.Tool, job.Args)
		results[i] = parallelJobResult{Index: i, Tool: job.Tool, Label: job.Label, Content: "已取消，未执行"}
	}
	outcome := tools.RunQueue(ctx, access, workers, func(i int) string {
		job := jobs[i]
		start := nowUTC()
		call := tools.Call{
			ID:   fmt.Sprintf("%s#%d", callID, i),
			Name: job.Tool, Args: job.Args,
		}
		res := e.executeTool(ctx, r.role, runID, call)
		results[i].OK = res.OK
		results[i].Content = capText(res.Content, parallelMaxResultChars)
		results[i].Duration = nowUTC().Sub(start).Milliseconds()
		return "continue"
	})

	okCount := 0
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("并行队列共 %d 个子任务（并发度上限 %d）：\n", len(jobs), workers))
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
	out := capText(sb.String(), parallelMaxTotalChars)
	return out + fmt.Sprintf("\n合计：%d/%d 成功。", okCount, len(jobs)), outcome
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
	case nil:
		return map[string]any{}
	}
	return nil
}

// parallelWhyNot 说明某工具为什么不能进 run_parallel（空串 = 可以）。
func (r *runtimeImpl) parallelWhyNot(name string) string {
	e := r.e
	if r.role == protocol.RoleChat {
		return "对话轨不能调用并行工具"
	}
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
	if r.role == protocol.RoleSub && !subToolAllowed(name, e) {
		return "子 Agent 只能调只读工具"
	}
	return ""
}

// capText 截断超长文本。
func capText(s string, max int) string {
	if len(s) <= max {
		return s
	}
	n := utf8.RuneCountInString(s)
	if n <= max {
		return s
	}
	return string([]rune(s)[:max]) + fmt.Sprintf("\n[已截断：%d 字 → %d 字]", n, max)
}

// runParallelTool 是 run_parallel 的 Spec 载体（真正执行在 runtimeImpl.RunParallel）。
type runParallelTool struct{ legacy bool }

func (t *runParallelTool) name() string {
	if t.legacy {
		return "run_parallel"
	}
	return "parallel"
}

func (t *runParallelTool) ID() string { return "builtin." + t.name() }
func (t *runParallelTool) Spec() tools.Spec {
	jobsSchema := tools.SchemaOf(map[string]any{
		"tool":  tools.Str("工具名（文件操作、命令、只读 MCP）"),
		"args":  tools.AnyObj("该工具的参数对象（原样转发，键名看那个工具的定义）"),
		"label": tools.Str("可选：这个子任务干什么（出现在结果里，方便回看）"),
	}, "tool")
	return tools.Spec{
		Name: t.name(),
		Description: "并行执行独立的工具调用。并发上限为逻辑 CPU 核数×2，完成一项即补位。" +
			"冲突读写和 shell 命令按提交顺序执行，写入仍需遵循审批。依赖前项输出的任务请分轮调用。" +
			"禁止嵌套及控制类工具。每项最多返回 2000 字，整批最多 24000 字。",
		Parameters: tools.SchemaOf(map[string]any{
			"jobs": tools.Arr(fmt.Sprintf("子任务列表（最多 %d 条，受剩余工具预算限制）", parallelMaxJobs), jobsSchema),
		}, "jobs"),
		ParallelSafe: false, ReadOnly: true, Class: string(protocol.ClassCapability),
	}
}
func (t *runParallelTool) Execute(ctx context.Context, call tools.Call) tools.Result {
	return tools.ErrorResult("TOOL_EXECUTION_FAILED", "run_parallel 由引擎实现，不该走到这里", "")
}
