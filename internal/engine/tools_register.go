package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"polo-agent/internal/agent"
	"polo-agent/internal/protocol"
	"polo-agent/internal/tools"
)

// registerBuiltinTools 注册全部内置工具（§9.2）。
func (e *Engine) registerBuiltinTools() {
	// 文件
	e.reg.Register(&tools.FSRead{Ws: e.ws})
	e.reg.Register(&tools.FSWrite{Ws: e.ws})
	e.reg.Register(&tools.FSDelete{Ws: e.ws})
	e.reg.Register(&tools.FSList{Ws: e.ws})
	e.reg.Register(&tools.FSSearch{Ws: e.ws})
	// shell
	e.reg.Register(&tools.ShellExec{Hub: e.hub})
	e.reg.Register(&tools.ShellExecBackground{Hub: e.hub})
	e.reg.Register(&tools.ShellJobOutput{Hub: e.hub})
	e.reg.Register(&tools.ShellJobKill{Hub: e.hub})
	// 控制
	e.reg.Register(&selfCheckTool{})
	e.reg.Register(&askUserTool{})
	e.reg.Register(&objectionTool{})
	e.reg.Register(&routeMessageTool{})
	e.reg.Register(&runListTool{e: e})
	e.reg.Register(&runInspectTool{e: e})
	e.reg.Register(&watchAddTool{e: e})
	e.reg.Register(&watchRemoveTool{e: e})
	e.reg.Register(&watchListTool{e: e})
	e.reg.Register(&prefSetTool{e: e})
	e.reg.Register(&prefAddTool{e: e})
	e.reg.Register(&prefDeleteTool{e: e})
	e.reg.Register(&skillReadTool{e: e})
	e.reg.Register(&mcpActivateTool{e: e})
	e.reg.Register(&spawnSubagentsTool{})
	e.reg.Register(&runParallelTool{})
	e.reg.Register(&runParallelTool{legacy: true})
}

// ---- 控制类工具的 Spec 与占位 Execute ----

type selfCheckTool struct{}

func (t *selfCheckTool) ID() string { return "builtin.self_check" }
func (t *selfCheckTool) Spec() tools.Spec {
	return tools.Spec{
		Name: "self_check",
		Description: "自问记录：动手前先问自己（分类 solve/answer/chat、能力匹配 name+why、candidates 淘汰理由、next proceed/ask_user/object）。" +
			"什么时候用：任何能力工具（fs_read / shell_exec / skill_read / mcp_activate / spawn_subagents）调用之前，必须提交一次；" +
			"技能索引已在系统提示里，不要翻目录找。什么时候别用：纯聊天、只调控制工具时不用。",
		Parameters: tools.SchemaOf(map[string]any{
			"kind": tools.StrEnum("分类：solve=要解决的问题 / answer=要回答的问题 / chat=闲聊", "solve", "answer", "chat"),
			"skills": tools.Arr("命中的 skill（name + why）；没有就空数组", tools.SchemaOf(map[string]any{
				"name": tools.Str("skill 名"), "why": tools.Str("为什么命中（引用索引描述）"),
			}, "name", "why")),
			"candidates": tools.Arr("被淘汰的候选（name + verdict + why）。索引非空且 skills 为空时，至少一条", tools.SchemaOf(map[string]any{
				"name": tools.Str("skill 名"), "verdict": tools.Str("rejected"), "why": tools.Str("淘汰理由"),
			}, "name", "verdict", "why")),
			"mcps": tools.Arr("命中的 MCP（name + why）", tools.SchemaOf(map[string]any{
				"name": tools.Str("server 名"), "why": tools.Str("为什么命中"),
			}, "name", "why")),
			"next": tools.StrEnum("下一步：proceed / ask_user / object", "proceed", "ask_user", "object"),
		}, "kind", "next"),
		ParallelSafe: false, ReadOnly: true, Class: string(protocol.ClassControl),
	}
}
func (t *selfCheckTool) Execute(ctx context.Context, call tools.Call) tools.Result {
	return tools.OKResult("self_check 由内核处理")
}

type askUserTool struct{}

func (t *askUserTool) ID() string { return "builtin.ask_user" }
func (t *askUserTool) Spec() tools.Spec {
	return tools.Spec{
		Name: "ask_user",
		Description: "反问卡：拿不准就先确认。带 understanding（我的理解）+ 2–3 个带 effect 的选项 + default。一次只问 1 个阻塞问题；同一 Run 最多 2 次。" +
			"什么时候用：歧义 / 缺关键信息 / 高代价不可逆 / 验收不清 / 路由不清；什么时候别用：能从工作区读出来的先读再问，风格偏好别问。",
		Parameters: tools.SchemaOf(map[string]any{
			"question":      tools.Str("一句话问题"),
			"understanding": tools.Str("我目前的理解是：……"),
			"options": tools.Arr("2–3 个选项（id + label + effect）", tools.SchemaOf(map[string]any{
				"id": tools.Str("选项 id"), "label": tools.Str("选项文案"), "effect": tools.Str("选了会怎样"),
			}, "id", "label")),
			"default":  tools.Str("默认选项 id"),
			"blocking": tools.Bool("是否阻塞（默认 true）；能带默认假设的先干的用 false"),
		}, "question", "understanding", "options"),
		ParallelSafe: false, ReadOnly: true, Class: string(protocol.ClassControl),
	}
}
func (t *askUserTool) Execute(ctx context.Context, call tools.Call) tools.Result {
	return tools.OKResult("ask_user 由内核处理")
}

type objectionTool struct{}

func (t *objectionTool) ID() string { return "builtin.raise_objection" }
func (t *objectionTool) Spec() tools.Spec {
	return tools.Spec{
		Name: "raise_objection",
		Description: "反驳卡：用户方案有硬伤就直接说，并给替代方案。必须先承认目标（goal），带证据（evidence，格式 路径:行号）、后果、≥1 个替代方案。" +
			"stance=block 会真的暂停本 Run；同一 (runId, actionHash) 只提一次。什么时候别用：审美/措辞/偏好；用户已说知道风险。",
		Parameters: tools.SchemaOf(map[string]any{
			"stance":       tools.StrEnum("block=暂停本 Run 等用户裁决 / warn=记录后继续", "block", "warn"),
			"goal":         tools.Str("我认同的目标"),
			"problem":      tools.Str("具体问题"),
			"evidence":     tools.Arr("证据：路径:行号 或 命令输出", tools.Str("一条证据")),
			"consequences": tools.Str("照做后会怎样"),
			"alternative":  tools.Arr("≥1 个可执行的替代方案", tools.Str("替代方案")),
			"question":     tools.Str("问用户的一句"),
		}, "stance", "goal", "problem", "evidence", "alternative", "question"),
		ParallelSafe: false, ReadOnly: true, Class: string(protocol.ClassControl),
	}
}
func (t *objectionTool) Execute(ctx context.Context, call tools.Call) tools.Result {
	return tools.OKResult("raise_objection 由内核处理")
}

type routeMessageTool struct{}

func (t *routeMessageTool) ID() string { return "builtin.route_message" }
func (t *routeMessageTool) Spec() tools.Spec {
	return tools.Spec{
		Name: "route_message",
		Description: "对话轨的路由决定：把用户这条消息交给谁。disposition 七选一：answer_now（在问进度/状态，用快照答，不打扰 Run）/ chat（闲聊）/ steer（给正在跑的 Run 补充修正，下一个安全点生效）/ interject（叫停当前工具调用后重新规划）/ new_run（另起一件）/ queue（之后再做）/ clarify（判断不了是给谁的）。",
		Parameters: tools.SchemaOf(map[string]any{
			"disposition": tools.StrEnum("处置", "answer_now", "chat", "steer", "interject", "new_run", "queue", "clarify"),
			"runId":       tools.Str("目标 Run id（steer / interject / answer_now 时给）"),
			"reason":      tools.Str("一句话理由"),
			"content":     tools.Str("要投递给 Run 的内容（steer / interject 时给）"),
		}, "disposition", "reason"),
		ParallelSafe: false, ReadOnly: true, Class: string(protocol.ClassControl),
	}
}
func (t *routeMessageTool) Execute(ctx context.Context, call tools.Call) tools.Result {
	return tools.OKResult("route_message 由内核处理")
}

type runListTool struct{ e *Engine }

func (t *runListTool) ID() string { return "builtin.run_list" }
func (t *runListTool) Spec() tools.Spec {
	return tools.Spec{
		Name:        "run_list",
		Description: "列出本 session 的 Run 与状态（只读）。什么时候用：想知道有哪些任务在跑/等待/完成时。",
		Parameters:  tools.SchemaOf(map[string]any{}),
		ParallelSafe: true, ReadOnly: true, Class: string(protocol.ClassControl),
	}
}
func (t *runListTool) Execute(ctx context.Context, call tools.Call) tools.Result {
	sid := call.SessionID
	if sid == "" {
		sid = t.e.SessionID()
	}
	rows, err := t.e.st.ListRuns(sid)
	if err != nil {
		return tools.ErrorResult("TOOL_EXECUTION_FAILED", err.Error(), "")
	}
	out := []map[string]any{}
	for _, r := range rows {
		out = append(out, map[string]any{"id": r.ID, "goal": r.Goal, "state": r.State, "phase": r.Phase, "runId": r.ID})
	}
	return tools.JSONResult(map[string]any{"runs": out})
}

type runInspectTool struct{ e *Engine }

func (t *runInspectTool) ID() string { return "builtin.run_inspect" }
func (t *runInspectTool) Spec() tools.Spec {
	return tools.Spec{
		Name:        "run_inspect",
		Description: "只读看某个 Run 的快照（status，默认）/ 尾部事件（tail）/ 当前待决问题（question）。什么时候用：对话轨回答「到哪了」时。**不能读 Run 的 transcript**。",
		Parameters: tools.SchemaOf(map[string]any{
			"runId": tools.Str("Run id"),
			"mode":  tools.StrEnum("查看模式", "status", "tail", "question"),
		}, "runId"),
		ParallelSafe: true, ReadOnly: true, Class: string(protocol.ClassControl),
	}
}
func (t *runInspectTool) Execute(ctx context.Context, call tools.Call) tools.Result {
	runID, _ := call.Args["runId"].(string)
	mode, _ := call.Args["mode"].(string)
	if mode == "" {
		mode = "status"
	}
	if runID == "" {
		return tools.ErrorResult("INVALID_ARGS", "缺少 runId", "先用 run_list 看有哪些 Run")
	}
	rc := t.e.runCtx(runID)
	if rc == nil || (call.SessionID != "" && rc.Run.SessionID != call.SessionID) {
		return tools.ErrorResult("RUN_NOT_FOUND", "没有这个 Run: "+runID, "先用 run_list")
	}
	switch mode {
	case "tail":
		evs := t.e.bus.Replay(rc.Run.SessionID, 0)
		tail := []map[string]any{}
		for _, ev := range evs {
			if ev.RunID == runID {
				tail = append(tail, map[string]any{"seq": ev.Seq, "type": ev.Type, "payload": string(ev.Payload)})
			}
		}
		if len(tail) > 10 {
			tail = tail[len(tail)-10:]
		}
		return tools.JSONResult(map[string]any{"runId": runID, "tail": tail})
	case "question":
		return tools.JSONResult(map[string]any{"runId": runID, "question": t.e.pendingQuestion(runID)})
	default:
		return tools.JSONResult(t.e.runSnapshot(runID))
	}
}

type watchAddTool struct{ e *Engine }

func (t *watchAddTool) ID() string { return "builtin.watch_add" }
func (t *watchAddTool) Spec() tools.Spec {
	return tools.Spec{
		Name: "watch_add",
		Description: "添加一个监听（监听轨，不耗 LLM）：file（文件变更，path glob）、schedule（定时，everyMs 或 rrule）、mcp（MCP 通知）。" +
			"sink：notify（对话轨观察卡）/ feed:<runId>（进该 Run inbox）/ drop。",
		Parameters: tools.SchemaOf(map[string]any{
			"id":         tools.Str("watcher id（可选）"),
			"type":       tools.StrEnum("类型", "file", "schedule", "mcp"),
			"path":       tools.Str("文件 glob，如 src/**/*.ts"),
			"events":     tools.Arr("触发事件：write / create / rename", tools.Str("事件名")),
			"debounceMs": tools.Str("合并窗口毫秒，默认 2000"),
			"sink":       tools.Str("notify | feed:<runId> | drop"),
			"everyMs":    tools.Str("schedule 间隔毫秒"),
			"server":     tools.Str("mcp server 名"),
		}, "type", "sink"),
		ParallelSafe: true, ReadOnly: true, Class: string(protocol.ClassControl),
	}
}
func (t *watchAddTool) Execute(ctx context.Context, call tools.Call) tools.Result {
	w := parseWatcher(call.Args)
	if err := t.e.AddWatcher(w); err != nil {
		return tools.ErrorResult("TOOL_EXECUTION_FAILED", err.Error(), "")
	}
	return tools.JSONResult(map[string]any{"ok": true, "id": w.ID})
}

type watchRemoveTool struct{ e *Engine }

func (t *watchRemoveTool) ID() string { return "builtin.watch_remove" }
func (t *watchRemoveTool) Spec() tools.Spec {
	return tools.Spec{
		Name: "watch_remove", Description: "移除一个监听（按 id）。",
		Parameters: tools.SchemaOf(map[string]any{"id": tools.Str("watcher id")}, "id"),
		ParallelSafe: true, ReadOnly: true, Class: string(protocol.ClassControl),
	}
}
func (t *watchRemoveTool) Execute(ctx context.Context, call tools.Call) tools.Result {
	id, _ := call.Args["id"].(string)
	if id == "" {
		return tools.ErrorResult("INVALID_ARGS", "缺少 id", "")
	}
	t.e.RemoveWatcher(id)
	return tools.OKResult("已移除 " + id)
}

type watchListTool struct{ e *Engine }

func (t *watchListTool) ID() string { return "builtin.watch_list" }
func (t *watchListTool) Spec() tools.Spec {
	return tools.Spec{
		Name: "watch_list", Description: "列出当前所有监听配置（只读）。",
		Parameters: tools.SchemaOf(map[string]any{}),
		ParallelSafe: true, ReadOnly: true, Class: string(protocol.ClassControl),
	}
}
func (t *watchListTool) Execute(ctx context.Context, call tools.Call) tools.Result {
	return tools.JSONResult(map[string]any{"watchers": t.e.watch.List()})
}

type prefSetTool struct{ e *Engine }

func (t *prefSetTool) ID() string { return "builtin.pref_set" }
func (t *prefSetTool) Spec() tools.Spec {
	return tools.Spec{
		Name: "pref_set",
		Description: "写一条偏好记忆（.agent/preferences.json，条目化）。key 只能是：" +
			"ask_policy（值 default|never，never = 以后别弹阻塞反问）/ objection_policy（default|never）/ " +
			"defaults.<名字>（如 defaults.language=zh-CN）/ note（追加一条备注，value 是那句话）。" +
			"什么时候用：用户说「以后别问了」「都按中文来」这类明确偏好——不用等他开口说「记住」，你自己判断就写；写完一句带过。" +
			"未知 key 会报错并列出可用键。",
		Parameters: tools.SchemaOf(map[string]any{
			"key":   tools.Str("偏好键：ask_policy | objection_policy | defaults.<名> | note"),
			"value": tools.Str("值，如 never / zh-CN / 一句备注"),
		}, "key", "value"),
		// 它写文件，所以 ReadOnly 必须是 false（以前写成 true，清单里显示「只读」，是错的）
		ParallelSafe: false, ReadOnly: false, Class: string(protocol.ClassControl),
	}
}
func (t *prefSetTool) Execute(ctx context.Context, call tools.Call) tools.Result {
	key, _ := call.Args["key"].(string)
	val, ok := call.Args["value"]
	if key == "" || !ok {
		return tools.ErrorResult("INVALID_ARGS", "需要 key 与 value", "")
	}
	// 数字/布尔统一成字符串（value 可能是 "never"）
	if s, ok := val.(string); ok {
		val = strings.TrimSpace(s)
	}
	if err := t.e.SetPref(key, val); err != nil {
		return tools.ErrorResult("TOOL_EXECUTION_FAILED", err.Error(),
			"可用键："+strings.Join(prefsKeyNames(), " | "))
	}
	return tools.OKResult(fmt.Sprintf("已写入偏好 %s；下个 Run 生效，重启仍在", key))
}

// prefAddTool 追加一条备注（条目化偏好里最常用的那条路：不需要记 key）。
type prefAddTool struct{ e *Engine }

func (t *prefAddTool) ID() string { return "builtin.pref_add" }
func (t *prefAddTool) Spec() tools.Spec {
	return tools.Spec{
		Name: "pref_add",
		Description: "往偏好记忆里追加一条「备注」条目（比 pref_set 更省事：不用管 key）。" +
			"适合记用户的长期要求：语言、语气、输出格式、别做什么。" +
			"什么时候用：你判断某条要求以后还会用得上；或用户明确说「记住这点」。写完一句带过，别大段复述。",
		Parameters: tools.SchemaOf(map[string]any{
			"text": tools.Str("要记的那句话（一条一事，别写成段落）"),
		}, "text"),
		ParallelSafe: false, ReadOnly: false, Class: string(protocol.ClassControl),
	}
}
func (t *prefAddTool) Execute(ctx context.Context, call tools.Call) tools.Result {
	text, _ := call.Args["text"].(string)
	text = strings.TrimSpace(text)
	if text == "" {
		return tools.ErrorResult("INVALID_ARGS", "text 不能为空", `{"text":"用户希望回答用中文"}`)
	}
	if err := t.e.SetPref("note", text); err != nil {
		return tools.ErrorResult("TOOL_EXECUTION_FAILED", err.Error(), "")
	}
	return tools.OKResult("已记下这条偏好备注：" + text)
}

// prefDeleteTool 删掉一条偏好条目。
type prefDeleteTool struct{ e *Engine }

func (t *prefDeleteTool) ID() string { return "builtin.pref_delete" }
func (t *prefDeleteTool) Spec() tools.Spec {
	return tools.Spec{
		Name: "pref_delete",
		Description: "删掉一条偏好条目。key 用系统提示 PREFERENCES 段里显示的标识：" +
			"ask_policy / objection_policy（删 = 恢复 default）/ defaults.<名> / note.<序号>。" +
			"什么时候用：用户说「不用记这条了」「恢复默认吧」。",
		Parameters: tools.SchemaOf(map[string]any{
			"key": tools.Str("要删的条目：defaults.language | note.1 | ask_policy …"),
		}, "key"),
		ParallelSafe: false, ReadOnly: false, Class: string(protocol.ClassControl),
	}
}
func (t *prefDeleteTool) Execute(ctx context.Context, call tools.Call) tools.Result {
	key, _ := call.Args["key"].(string)
	key = strings.TrimSpace(key)
	if key == "" {
		return tools.ErrorResult("INVALID_ARGS", "需要 key", "")
	}
	if err := t.e.DelPref(key); err != nil {
		return tools.ErrorResult("TOOL_EXECUTION_FAILED", err.Error(),
			"可用键："+strings.Join(prefsKeyNames(), " | "))
	}
	return tools.OKResult("已删除偏好条目 " + key)
}

// prefsKeyNames 是可用键提示。
func prefsKeyNames() []string {
	return []string{"ask_policy", "objection_policy", "defaults.<名>", "note"}
}

type skillReadTool struct{ e *Engine }

func (t *skillReadTool) ID() string { return "builtin.skill_read" }
func (t *skillReadTool) Spec() tools.Spec {
	return tools.Spec{
		Name:        "skill_read",
		Description: "读一个 skill 的 SKILL.md 正文（命中后才调，不要用它翻目录）。什么时候用：self_check 命中某 skill 之后。",
		Parameters:  tools.SchemaOf(map[string]any{"name": tools.Str("skill 名（来自系统提示里的 SKILL 索引）")}, "name"),
		ParallelSafe: true, ReadOnly: true, Class: string(protocol.ClassCapability),
	}
}
func (t *skillReadTool) Execute(ctx context.Context, call tools.Call) tools.Result {
	return tools.OKResult("skill_read 由内核处理")
}

type mcpActivateTool struct{ e *Engine }

func (t *mcpActivateTool) ID() string { return "builtin.mcp_activate" }
func (t *mcpActivateTool) Spec() tools.Spec {
	return tools.Spec{
		Name:        "mcp_activate",
		Description: "连接一台 MCP server，拉 tools/list 并把工具 schema 注入下一轮。什么时候用：self_check 命中某 MCP 之后。",
		Parameters:  tools.SchemaOf(map[string]any{"server": tools.Str("MCP server 名（来自 MCP 目录）")}, "server"),
		ParallelSafe: false, ReadOnly: true, Class: string(protocol.ClassCapability),
	}
}
func (t *mcpActivateTool) Execute(ctx context.Context, call tools.Call) tools.Result {
	return tools.OKResult("mcp_activate 由内核处理")
}

type spawnSubagentsTool struct{}

func (t *spawnSubagentsTool) ID() string { return "builtin.spawn_subagents" }
func (t *spawnSubagentsTool) Spec() tools.Spec {
	return tools.Spec{
		Name: "spawn_subagents",
		Description: "批量派生子 Agent（同一内核 + 收窄的 AgentSpec：只读、上下文隔离、12 轮、3 分钟、并发 ≤3、取消级联）。" +
			"每项载荷自包含：task / context / constraints / deliverable / acceptance（它就是子 Agent 的自问记录）。",
		Parameters: tools.SchemaOf(map[string]any{
			"tasks": tools.Arr("要并行派出的任务", tools.SchemaOf(map[string]any{
				"task":        tools.Str("任务"),
				"context":     tools.Str("上下文"),
				"constraints": tools.Str("约束"),
				"deliverable": tools.Str("交付物"),
				"acceptance":  tools.Str("验收"),
			}, "task", "deliverable")),
		}, "tasks"),
		ParallelSafe: false, ReadOnly: true, Class: string(protocol.ClassCapability),
	}
}
func (t *spawnSubagentsTool) Execute(ctx context.Context, call tools.Call) tools.Result {
	return tools.OKResult("spawn_subagents 由内核处理")
}

// parseWatcher 把工具参数转成 watch.Watcher。
func parseWatcher(args map[string]any) watchWatcher {
	w := watchWatcher{}
	w.ID, _ = args["id"].(string)
	w.Type, _ = args["type"].(string)
	w.Path, _ = args["path"].(string)
	w.Sink, _ = args["sink"].(string)
	w.Server, _ = args["server"].(string)
	w.Enabled = true
	if v, ok := args["debounceMs"]; ok {
		w.DebounceMs = int(toFloat(v))
	}
	if v, ok := args["everyMs"]; ok {
		w.EveryMs = int(toFloat(v))
	}
	if evs, ok := args["events"].([]any); ok {
		for _, x := range evs {
			if s, ok := x.(string); ok {
				w.Events = append(w.Events, s)
			}
		}
	}
	return w
}

func toFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case string:
		var f float64
		fmt.Sscanf(x, "%g", &f)
		return f
	case json.Number:
		f, _ := x.Float64()
		return f
	}
	return 0
}

var _ = agent.IsCapabilityTool
