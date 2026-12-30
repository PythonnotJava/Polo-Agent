// Package engine 是装配层：把手工作区、存储、事件总线、LLM、工具、Skill、MCP、watcher
// 装在一起，实现 agent.Runtime，并驱动 Run 调度、路由、审批、卡片、租约。
package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"polo-agent/internal/agent"
	"polo-agent/internal/approval"
	"polo-agent/internal/llm"
	"polo-agent/internal/protocol"
	"polo-agent/internal/store"
	"polo-agent/internal/tools"
)

// runtimeImpl 是一个 Agent 实例的 Runtime（角色不同 → 工具白名单不同）。
type runtimeImpl struct {
	e            *Engine
	role         protocol.Role
	runID        string
	whitelist    []string // 空 = 全部
	routed       bool     // 仅用于本轮对话，route_message 串行执行
	resumedRoute bool     // 继续前已成功路由，不能重复创建任务
}

var _ agent.Runtime = (*runtimeImpl)(nil)

func (r *runtimeImpl) SessionID() string       { return r.e.sessionForRun(r.runID) }
func (r *runtimeImpl) WorkspaceRoot() string   { return r.e.ws.Root }

func (r *runtimeImpl) Emit(lane protocol.Lane, runID string, typ protocol.EventType, payload any) {
	if runID == "" {
		runID = r.runID
	}
	// 取消后模型仍可能返回收尾事件，不能再向已删除的会话写入。
	if sid := sessionFromChatRunID(runID); sid != "" {
		sc := r.e.sessionOf(sid)
		if sc == nil || sc.chatCtx.Err() != nil {
			return
		}
	}
	// 对话轨的最终回复要落库：以前只发事件不落库，重启后历史里就只剩「你」说的话，
	// 助手的回答凭空消失。任务轨的最终回复由 run.go 自己落（带 card=run_done），这里只管对话轨。
	if typ == protocol.EvMessageCompleted && strings.HasPrefix(runID, "chat:") {
		if m, ok := payload.(map[string]any); ok {
			role, _ := m["role"].(string)
			content, _ := m["content"].(string)
			final, _ := m["final"].(bool)
			if role == "assistant" && final && strings.TrimSpace(content) != "" {
				if sid := sessionFromChatRunID(runID); sid != "" {
					_ = r.e.st.AddMessage(store.Message{
						ID: newID("m"), SessionID: sid, Lane: string(protocol.LaneChat),
						Role: "assistant", Content: content, MetaJSON: `{"lane":"chat"}`,
					})
				}
			}
		}
	}
	r.e.emit(lane, runID, typ, payload)
}

// RequestApproval 请求审批。autoApprove 或「仍然我的」授权可免。
func (r *runtimeImpl) RequestApproval(ctx context.Context, runID, callID, tool string, args map[string]any, spec tools.Spec, isMCP bool, mcpReadOnly bool) (agent.ApprovalOutcome, error) {
	return r.e.requestApproval(ctx, r.role, runID, callID, tool, args, spec, isMCP, mcpReadOnly)
}

func (r *runtimeImpl) AskUser(ctx context.Context, runID string, c agent.Clarification) (agent.ClarifyAnswer, error) {
	return r.e.askUser(ctx, r.role, runID, c)
}

func (r *runtimeImpl) RaiseObjection(ctx context.Context, runID string, o agent.Objection) (agent.ObjectionDecision, error) {
	return r.e.raiseObjection(ctx, r.role, runID, o)
}

func (r *runtimeImpl) LeaseWrite(runID, rel string) (func(), string, bool) {
	return r.e.acquireLease(runID, rel)
}

func (r *runtimeImpl) LockShell(runID string) (func(), string, bool) {
	return r.e.acquireShell(runID)
}

func (r *runtimeImpl) SkillBody(name string) (string, int, error) {
	return r.e.skillBody(name)
}

func (r *runtimeImpl) SkillIndexNames() []string {
	return r.e.skillIndexNames()
}

func (r *runtimeImpl) ActivateMCP(ctx context.Context, name string) ([]llm.ToolDef, error) {
	return r.e.activateMCP(ctx, name)
}

func (r *runtimeImpl) MCPToolDefs() []llm.ToolDef {
	return r.e.mcpToolDefs(r.whitelist)
}

func (r *runtimeImpl) SpawnSubAgents(ctx context.Context, runID string, tasks []agent.SubTask) []agent.SubResult {
	return r.e.spawnSubAgents(ctx, runID, tasks)
}

func (r *runtimeImpl) RecordSelfCheck(runID string, sc agent.SelfCheck) error {
	return r.e.recordSelfCheck(runID, sc)
}

func (r *runtimeImpl) PrefsAskNever() bool       { return r.e.prefs.AskNever() }
func (r *runtimeImpl) PrefsObjectionNever() bool { return r.e.prefs.ObjectionNever() }

func (r *runtimeImpl) ObjectionSeen(runID, hash string) bool {
	return r.e.objectionSeen(runID, hash)
}

func (r *runtimeImpl) MarkObjection(runID, hash, stance string) string {
	return r.e.markObjection(runID, hash, stance)
}

func (r *runtimeImpl) ConsumeApprovalGrant(runID, hash string) bool {
	return r.e.consumeGrant(runID, hash)
}

func (r *runtimeImpl) SyncTranscript(runID string, ms []agent.Message) {
	if runID == "" {
		return
	}
	if rc := r.e.runCtx(runID); rc != nil {
		rc.mu.Lock()
		rc.Run.Transcript = append([]agent.Message{}, ms...)
		rc.mu.Unlock()
	}
}

func (r *runtimeImpl) SafePoint(ctx context.Context, runID string) ([]agent.InboxItem, bool) {
	return r.e.safePoint(runID)
}

func (r *runtimeImpl) ToolDefs(runID string) []llm.ToolDef {
	return r.e.toolDefs(r.whitelist)
}

func (r *runtimeImpl) ExecuteTool(ctx context.Context, runID string, call tools.Call) tools.Result {
	if runID == "" {
		runID = r.runID
	}
	if r.resumedRoute && call.Name == "route_message" {
		return tools.OKResult("本轮已完成路由，直接使用上次的结果。")
	}
	res := r.e.executeTool(ctx, r.role, runID, call)
	if r.role == protocol.RoleChat && call.Name == "route_message" && res.OK {
		r.routed = true
	}
	return res
}

func (r *runtimeImpl) PathExists(rel string) bool {
	abs, err := r.e.ws.Resolve(rel)
	if err != nil {
		return false
	}
	_, err = statFile(abs)
	return err == nil
}

// ---- 引擎侧的小工具 ----

// toolDefs 拼出给模型的工具定义：白名单过滤 + 控制工具 + 已激活的 MCP 工具。
func (e *Engine) toolDefs(whitelist []string) []llm.ToolDef {
	allow := map[string]bool{}
	for _, n := range whitelist {
		allow[n] = true
	}
	out := []llm.ToolDef{}
	for _, s := range e.reg.Definitions() {
		if len(whitelist) > 0 && !allow[s.Name] {
			continue
		}
		out = append(out, llm.ToolDef{Name: s.Name, Description: s.Description, Parameters: s.Parameters})
	}
	// Keep the stable built-in prefix intact when an MCP server is activated.
	mcp := e.mcpToolDefs(whitelist)
	slices.SortStableFunc(mcp, func(a, b llm.ToolDef) int { return strings.Compare(a.Name, b.Name) })
	return append(out, mcp...)
}

// mcpToolDefs 生成已激活 server 的 mcp__<server>__<tool> 定义。
func (e *Engine) mcpToolDefs(whitelist []string) []llm.ToolDef {
	out := []llm.ToolDef{}
	if e.mcp == nil {
		return out
	}
	// 只有主 Agent 能用 MCP（子 Agent 只在白名单含 mcp__* 时才给只读工具）
	isSub := false
	allowMCP := true
	if len(whitelist) > 0 {
		allowMCP = false
		for _, n := range whitelist {
			if strings.HasPrefix(n, "mcp__") {
				allowMCP = true
				break
			}
		}
		isSub = true
	}
	if !allowMCP {
		return out
	}
	for _, srv := range e.mcp.Activated() {
		for _, t := range e.mcp.Tools(srv) {
			if isSub && !t.Annotations.ReadOnlyHint {
				continue // 子 Agent 只给只读 MCP 工具
			}
			out = append(out, llm.ToolDef{
				Name:        "mcp__" + srv + "__" + t.Name,
				Description: "[MCP " + srv + "] " + t.Description,
				Parameters:  t.InputSchema,
			})
		}
	}
	return out
}

// ---- 工具执行（含租约、审批、门禁后的实际调用） ----

func (e *Engine) executeTool(ctx context.Context, role protocol.Role, runID string, call tools.Call) tools.Result {
	call.SessionID = e.sessionForRun(runID)
	if role == protocol.RoleChat {
		return e.executeChatTool(ctx, call.SessionID, call)
	}
	start := time.Now()
	e.emit(protocol.LaneTask, runID, protocol.EvToolCall, map[string]any{"callId": call.ID, "name": call.Name})
	if ctx.Err() != nil {
		res := tools.ErrorResult("CANCELLED", "工具已取消", "")
		e.emitToolResult(runID, call, res, start, 0)
		return res
	}
	spec, known := e.reg.SpecOf(call.Name)
	isMCP := strings.HasPrefix(call.Name, "mcp__")

	// 1) 未注册 → UNKNOWN_TOOL（MCP 工具单独处理）
	if !known && !isMCP {
		res := tools.ErrorResult("UNKNOWN_TOOL", fmt.Sprintf("未知工具 %q", call.Name), "可用："+strings.Join(e.reg.Names(), ", "))
		e.emitToolResult(runID, call, res, start, 0)
		return res
	}

	// 2) 子 Agent 只读双闸（注册表已过滤；这里再拦一次）
	if role == protocol.RoleSub && !subToolAllowed(call.Name, e) {
		res := tools.Result{OK: false, Content: agent.ReadOnlyModeJSON(call.Name)}
		e.emitToolResult(runID, call, res, start, 0)
		return res
	}

	// 3) 写租约（fs_write / fs_delete）
	var releaseLease func()
	if call.Name == "fs_write" || call.Name == "fs_delete" {
		if p, ok := call.Args["path"].(string); ok && p != "" {
			rel, owner, ok := e.acquireLease(runID, p)
			if !ok {
				res := tools.ErrorResult("LEASE_BUSY", fmt.Sprintf("%s 正在写该路径", owner), "换路径或等它结束；不要盲目重试")
				e.emitToolResult(runID, call, res, start, 0)
				return res
			}
			releaseLease = rel
			defer releaseLease()
		}
	}

	// 4) 审批
	needApproval := false
	if isMCP {
		needApproval = !e.mcpReadOnly(call.Name)
	} else if spec.RequiresApproval {
		needApproval = true
	}
	if needApproval {
		exists := false
		if call.Name == "fs_write" {
			if p, ok := call.Args["path"].(string); ok {
				exists = e.pathExists(p)
			}
		}
		mode := e.approvalMode()
		need := approval.NeedsApproval(mode, call.Name, spec.RequiresApproval, exists, e.mcpReadOnly(call.Name), isMCP)
		if need {
			out, err := e.requestApproval(ctx, role, runID, call.ID, call.Name, call.Args, spec, isMCP, e.mcpReadOnly(call.Name))
			if err != nil {
				res := tools.ErrorResult("CANCELLED", "审批被取消", "")
				e.emitToolResult(runID, call, res, start, 0)
				return res
			}
			if out.Decision == "reject" {
				res := tools.Result{OK: false, Content: approval.DeniedResult()}
				e.emitToolResult(runID, call, res, start, 0)
				return res
			}
		}
	}

	// 审批期间也可能取消，避免放行后继续写文件或启动命令。
	if ctx.Err() != nil {
		res := tools.ErrorResult("CANCELLED", "工具已取消", "")
		e.emitToolResult(runID, call, res, start, 0)
		return res
	}

	// 5) 落库 pending（崩溃后标 unknown，不盲目重放）
	rowID := e.nextID("tc")
	argsJSON, _ := json.Marshal(call.Args)
	_ = e.st.BeginToolCall(storeToolCall(rowID, call.SessionID, runID, call, string(argsJSON)))

	// 6) 执行
	var res tools.Result
	if isMCP {
		res = e.callMCPTool(ctx, call)
	} else {
		res = e.reg.Execute(ctx, call)
	}
	dur := time.Since(start).Milliseconds()
	_ = e.st.EndToolCall(rowID, res.Content, res.OK, dur, "done")
	e.emitToolResult(runID, call, res, start, dur)
	return res
}

// emitToolResult 推 tool.result 事件（含耗时、大小、ok）。
func (e *Engine) emitToolResult(runID string, call tools.Call, res tools.Result, start time.Time, durMs int64) {
	e.emit(protocol.LaneTask, runID, protocol.EvToolResult, map[string]any{
		"callId":    call.ID,
		"name":      call.Name,
		"ok":        res.OK,
		"size":      len(res.Content),
		"durationMs": durMs,
		"truncated": strings.Contains(res.Content, "truncated=\"true\"") || strings.Contains(res.Content, "\"truncated\":true"),
	})
}

func subToolAllowed(name string, e *Engine) bool {
	switch name {
	case "fs_read", "fs_list", "fs_search", "self_check", "parallel", "run_parallel":
		return true
	}
	if strings.HasPrefix(name, "mcp__") {
		return e.mcpReadOnly(name)
	}
	return false
}

func storeToolCall(id, sessionID, runID string, call tools.Call, args string) storeToolCallRow {
	return storeToolCallRow{
		ID: id, SessionID: sessionID, RunID: runID,
		CallID: call.ID, Name: call.Name, ArgsJSON: args,
	}
}
