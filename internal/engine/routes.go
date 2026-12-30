package engine

import (
	"encoding/json"
	"fmt"
	"strings"

	"polo-agent/internal/agent"
	"polo-agent/internal/protocol"
	"polo-agent/internal/store"
)

// handleRouteMessage 是对话轨调 route_message 工具的落地逻辑（§5.3）。
// 注意：answer_now / chat 没有副作用 —— 模型自己的文本回复就是答案。
func (e *Engine) handleRouteMessage(sessionID string, args map[string]any) (string, bool) {
	disp, _ := args["disposition"].(string)
	runID, _ := args["runId"].(string)
	reason, _ := args["reason"].(string)
	content, _ := args["content"].(string)
	if disp == "" {
		return tools1("route_message 需要 disposition"), false
	}
	sc := e.sessionOf(sessionID)
	if sc == nil {
		return tools1("没有这个 session"), false
	}
	active := e.activeRuns(sc)
	// 没给 runId 时，默认最后一个活动 Run
	if runID == "" && len(active) > 0 {
		runID = active[len(active)-1].Run.ID
	}

	e.Emit(protocol.LaneChat, sc.ID, "", protocol.EvRouteDecided, map[string]any{
		"disposition": disp, "runId": runID, "reason": reason, "by": "chat-model",
	})
	e.rememberRoute(sessionID, disp, runID, content)

	switch protocol.Disposition(disp) {
	case protocol.DispSteer:
		if content == "" {
			content = reason
		}
		e.steerRun(sc, runID, content)
		return tools1(fmt.Sprintf("已把这句话作为插话投递给 %s（下一个安全点生效）", runID)), true
	case protocol.DispInterject:
		if content == "" {
			content = reason
		}
		e.interjectRun(sc, runID, content)
		return tools1(fmt.Sprintf("已叫停 %s 当前动作（paused → 重新规划）", runID)), true
	case protocol.DispNewRun:
		rc := e.CreateRun(sessionID, e.goalFor(sc, content), "", protocol.LaneTask)
		return tools1(fmt.Sprintf("已新建 Run %s", rc.Run.ID)), true
	case protocol.DispQueue:
		sc.enqueueTask(e.goalFor(sc, content))
		return tools1("已存入 session 待办（queue）"), true
	case protocol.DispClarify:
		e.chatClarify(sc, firstNonEmpty(content, reason))
		return tools1("已向用户澄清这句话给谁"), true
	default:
		// answer_now / chat：没有副作用，模型直接答
		return tools1("已记录路由：" + disp + "（你自己回答即可，不要打扰 Run）"), true
	}
}

func tools1(msg string) string {
	b, _ := json.Marshal(map[string]any{"ok": true, "message": msg})
	return string(b)
}

func firstNonEmpty(a ...string) string {
	for _, s := range a {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

// goalFor 决定一个 Run 的 goal：优先用用户原话（route_message 的 content 只是模型复述）。
func (e *Engine) goalFor(sc *SessionCtx, content string) string {
	sc.mu.Lock()
	orig := sc.lastUserText
	sc.mu.Unlock()
	if strings.TrimSpace(orig) != "" {
		return orig
	}
	return content
}

func (e *Engine) rememberRoute(sessionID, disp, runID, content string) {
	sc := e.sessionOf(sessionID)
	if sc == nil {
		return
	}
	sc.mu.Lock()
	sc.lastRoute[runID] = disp + "\x00" + content
	sc.mu.Unlock()
}

func (sc *SessionCtx) enqueueTask(goal string) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.queue = append(sc.queue, goal)
}

// ---- 消息入口 ----

// SendMessage 在命令行中同步处理消息，返回已接收的消息数。
func (e *Engine) SendMessage(sessionID, text string) int64 {
	e.sendMessage(sessionID, text, false)
	return 1
}

// SendMessageAsync 在界面调用返回前完成入队，模型请求交给后台处理。
func (e *Engine) SendMessageAsync(sessionID, text string) {
	e.sendMessage(sessionID, text, true)
}

func (e *Engine) sendMessage(sessionID, text string, async bool) {
	sc := e.EnsureSession(sessionID)
	// 第一句话进来时给会话自动起名（标题还是默认值才动手）
	e.maybeAutoTitle(sessionID, text)
	// 落库用户消息（对话流）
	_ = e.st.AddMessage(store.Message{
		ID: newID("m"), SessionID: sessionID, Lane: string(protocol.LaneChat),
		Role: "user", Content: text, MetaJSON: `{"lane":"chat"}`,
	})
	e.Emit(protocol.LaneChat, sc.ID, "", protocol.EvMessageCompleted, map[string]any{
		"role": "user", "content": text, "lane": "chat",
	})
	if disp, runID, reason, ok := e.ruleRoute(sc, text); ok {
		e.applyRoute(sc, disp, runID, text, reason, async)
		return
	}
	e.dispatchChat(sc, text, async)
}

// RouteOverride 让用户一键改判路由（UI 的 route.override）。
func (e *Engine) RouteOverride(sessionID, disp, runID, content string) error {
	sc := e.sessionOf(sessionID)
	if sc == nil {
		return fmt.Errorf("没有这个 session")
	}
	valid := map[string]bool{
		"answer_now": true, "chat": true, "steer": true, "interject": true,
		"new_run": true, "queue": true, "clarify": true,
	}
	if !valid[disp] {
		return fmt.Errorf("未知 disposition: %s", disp)
	}
	e.Emit(protocol.LaneChat, sc.ID, "", protocol.EvRouteOverridden, map[string]any{
		"disposition": disp, "runId": runID, "content": content,
	})
	switch protocol.Disposition(disp) {
	case protocol.DispSteer:
		e.steerRun(sc, runID, content)
	case protocol.DispInterject:
		e.interjectRun(sc, runID, content)
	case protocol.DispNewRun:
		e.CreateRun(sessionID, content, "", protocol.LaneTask)
	case protocol.DispQueue:
		sc.enqueueTask(content)
	case protocol.DispAnswerNow, protocol.DispChat:
		e.dispatchChat(sc, content, false)
	}
	return nil
}

// CancelRun 取消一个 Run（不影响对话轨与其它 Run）。
func (e *Engine) CancelRun(runID string) error {
	rc := e.runCtx(runID)
	if rc == nil {
		return fmt.Errorf("没有这个 Run: %s", runID)
	}
	rc.mu.Lock()
	cancel := rc.cancel
	rc.resumeEngine = nil
	rc.interjected = false
	rc.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	e.transitionState(rc, protocol.RunCancelled, "user cancel")
	e.cancelSubsOf(rc)
	e.persistRun(rc)
	return nil
}

// PauseRun 暂停一个 Run。
func (e *Engine) PauseRun(runID string) error {
	rc := e.runCtx(runID)
	if rc == nil {
		return fmt.Errorf("没有这个 Run: %s", runID)
	}
	e.transitionState(rc, protocol.RunPaused, "user pause")
	rc.mu.Lock()
	if rc.cancel != nil {
		rc.cancel()
	}
	rc.mu.Unlock()
	return nil
}

// ResumeRun 继续一个 paused / interrupted 的 Run（带上文续跑一轮新预算）。
func (e *Engine) ResumeRun(runID string) error {
	rc := e.runCtx(runID)
	if rc == nil {
		return fmt.Errorf("没有这个 Run: %s", runID)
	}
	rc.mu.Lock()
	st := rc.Run.State
	if st != protocol.RunPaused && st != protocol.RunInterrupted && st != protocol.RunQueued {
		rc.mu.Unlock()
		return fmt.Errorf("Run %s 当前状态 %s 不能继续", runID, st)
	}
	if st == protocol.RunPaused {
		rc.Run.Budget = agent.DefaultBudget()
	}
	rc.Run.Error = ""
	rc.Run.State = protocol.RunQueued
	rc.mu.Unlock()
	// Clear the persisted checkpoint before a new model or tool can run.
	e.persistRun(rc)
	e.emitRunState(rc)
	if sc := e.sessionOf(rc.Run.SessionID); sc != nil {
		e.scheduleNext(sc)
	} else {
		e.startRun(rc)
	}
	return nil
}

func (e *Engine) cancelSubsOf(rc *RunCtx) {
	// 子 Agent 的 ctx 是 Run ctx 的子 ctx（ctx 链），Run ctx 取消即级联。
	// 这里只更新面板状态。
	rc.subMu.Lock()
	for _, s := range rc.subs {
		if s.State == "running" {
			s.State = "cancelled"
		}
	}
	rc.subMu.Unlock()
}

// ---- 恢复（重启后）----

// RecoverInterrupted 把 db 里 running/queued 的 Run 标 interrupted（崩溃安全），
// 并把未落结果的工具调用标 unknown（不盲目重放）。
func (e *Engine) RecoverInterrupted() (int, int, error) {
	nRuns, err := e.st.MarkRunningInterrupted()
	if err != nil {
		return 0, 0, err
	}
	nCalls, err := e.st.MarkOrphanToolCallsUnknown()
	return int(nRuns), int(nCalls), err
}

// InterruptedRuns 返回 db 里 interrupted 的 Run（UI 给「继续 / 取消」）。
func (e *Engine) InterruptedRuns(sessionID string) ([]map[string]any, error) {
	rows, err := e.st.ListRuns(sessionID)
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, r := range rows {
		if r.State == string(protocol.RunInterrupted) {
			out = append(out, map[string]any{"runId": r.ID, "goal": r.Goal, "state": r.State})
		}
	}
	return out, nil
}

// UnknownToolCalls 返回 st 里 status=unknown 的工具调用（断言用）。
func (e *Engine) UnknownToolCalls(sessionID string) ([]store.ToolCallRow, error) {
	rows, err := e.st.ListToolCalls(sessionID, "")
	if err != nil {
		return nil, err
	}
	out := []store.ToolCallRow{}
	for _, r := range rows {
		if r.Status == "unknown" {
			out = append(out, r)
		}
	}
	return out, nil
}
