package engine

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"polo-agent/internal/protocol"
)

// 文件读写小工具。

func readFile(p string) ([]byte, error) { return os.ReadFile(p) }

func writeFileAtomic(p string, b []byte) error {
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func head(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "\n…（截断）"
}

// ---- 事件辅助 ----

// emitRunState 推 run.state。
func (e *Engine) emitRunState(rc *RunCtx) {
	rc.mu.Lock()
	state := rc.Run.State
	phase := rc.Run.Phase
	goal := rc.Run.Goal
	errMsg := rc.Run.Error
	budget := rc.Run.Budget
	rc.mu.Unlock()
	e.emit(protocol.LaneTask, rc.Run.ID, protocol.EvRunState, map[string]any{
		"runId": rc.Run.ID, "state": string(state), "phase": string(phase),
		"goal": goal, "error": errMsg, "budget": budget,
	})
}

// ---- 会话级属性 ----

// SessionSnapshot 返回某会话的全部 Run 快照（RUNS 段，§5.5）。
// 对话轨只能看这个，不能读 Run 的 transcript。
func (e *Engine) RunSnapshotText(sessionID string) string {
	sc := e.sessionOf(sessionID)
	if sc == nil {
		return ""
	}
	sc.mu.Lock()
	list := make([]*RunCtx, 0, len(sc.runs))
	for _, rc := range sc.runs {
		list = append(list, rc)
	}
	sc.mu.Unlock()
	if len(list) == 0 {
		return ""
	}
	// 按创建时间排序
	for i := 0; i < len(list); i++ {
		for j := i + 1; j < len(list); j++ {
			if list[j].Run.CreatedAt.Before(list[i].Run.CreatedAt) {
				list[i], list[j] = list[j], list[i]
			}
		}
	}
	lines := []string{}
	for _, rc := range list {
		s := e.runSnapshotLine(rc)
		if s != "" {
			lines = append(lines, s)
		}
	}
	return strings.Join(lines, "\n")
}

func (e *Engine) runSnapshotLine(rc *RunCtx) string {
	rc.mu.Lock()
	st := rc.Run.State
	goal := rc.Run.Goal
	phase := rc.Run.Phase
	waiting := rc.waiting
	budget := rc.Run.Budget
	created := rc.Run.CreatedAt
	id := rc.Run.ID
	rc.mu.Unlock()

	if st == protocol.RunDone || st == protocol.RunCancelled || st == protocol.RunError {
		return "" // 已结束的不进快照
	}
	tag := "运行中"
	if st == protocol.RunAwaitingUser {
		tag = "等待用户"
	} else if st == protocol.RunPaused {
		tag = "已暂停"
	} else if st == protocol.RunQueued {
		tag = "排队中"
	}
	extra := "无待决"
	if waiting == "clarification" {
		extra = "有一张未回答的提问卡"
	} else if waiting == "objection" {
		extra = "有一张待裁决的异议卡"
	}
	return fmt.Sprintf("[%s] %s 「%s」 · 第 %d 轮 · 阶段 %s · 用时 %s · %s",
		tag, id, goal, budget.Turns, phase, time.Since(created).Round(time.Second), extra)
}

// runSnapshot 返回 run_inspect(status) 的内容。
func (e *Engine) runSnapshot(runID string) map[string]any {
	rc := e.runCtx(runID)
	if rc == nil {
		return map[string]any{"runId": runID, "error": "run not found"}
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return map[string]any{
		"runId":   runID,
		"goal":    rc.Run.Goal,
		"state":   string(rc.Run.State),
		"phase":   string(rc.Run.Phase),
		"turns":   rc.Run.Budget.Turns,
		"waiting": rc.waiting,
		"elapsed": time.Since(rc.Run.CreatedAt).String(),
		"budget":  rc.Run.Budget,
	}
}

// ---- 队列与并发上限 ----

// scheduleNext 检查排队，有空位就启动下一个 queued Run。
func (e *Engine) scheduleNext(sc *SessionCtx) {
	max := e.set.MaxConcurrentRuns
	if max <= 0 {
		max = 2
	}
	sc.mu.Lock()
	running := 0
	queued := []*RunCtx{}
	for _, rc := range sc.runs {
		rc.mu.Lock()
		st := rc.Run.State
		skip := rc.noAutoStart
		rc.mu.Unlock()
		if st == protocol.RunRunning || st == protocol.RunAwaitingUser || st == protocol.RunPaused {
			running++
		} else if st == protocol.RunQueued && !skip {
			queued = append(queued, rc)
		}
	}
	sc.mu.Unlock()
	if running >= max || len(queued) == 0 {
		return
	}
	// 按创建时间先进先出
	for i := 0; i < len(queued); i++ {
		for j := i + 1; j < len(queued); j++ {
			if queued[j].Run.CreatedAt.Before(queued[i].Run.CreatedAt) {
				queued[i], queued[j] = queued[j], queued[i]
			}
		}
	}
	next := queued[0]
	e.startRun(next)
}

// ---- 持久化 Run ----

// persistRun 把 Run 落库（transcript / inbox / budget / state）。
func (e *Engine) persistRun(rc *RunCtx) {
	rc.mu.Lock()
	r := rc.Run
	transcript, _ := json.Marshal(r.Transcript)
	inbox, _ := json.Marshal(r.Inbox)
	budget, _ := json.Marshal(r.Budget)
	row := storeRunRow{
		ID: r.ID, SessionID: r.SessionID, Goal: r.Goal,
		State: string(r.State), Phase: string(r.Phase), ParentID: r.ParentID,
		Lane: string(r.Lane), BudgetJSON: string(budget),
		TranscriptJS: string(transcript), InboxJSON: string(inbox),
		Error: r.Error,
	}
	rc.mu.Unlock()
	_ = e.st.UpsertRun(row)
}

// ---- 对话轨（L0）----

// chatLane 处理一条用户消息：先规则，再对话轨模型，最后落地处置。
func (e *Engine) chatLane(sc *SessionCtx, text string) {
	// 1) 规则路由（零成本）
	if disp, runID, reason, ok := e.ruleRoute(sc, text); ok {
		e.applyRoute(sc, disp, runID, text, reason, "rule")
		return
	}
	// 2) 对话轨模型
	e.chatModelRoute(sc, text)
}

// ruleRoute 第一级：规则（零成本，命中即走）。
func (e *Engine) ruleRoute(sc *SessionCtx, text string) (protocol.Disposition, string, string, bool) {
	t := strings.TrimSpace(text)
	active := e.activeRuns(sc)
	// 显式命令
	if strings.HasPrefix(t, "/stop") {
		if len(active) > 0 {
			return protocol.DispInterject, active[len(active)-1].Run.ID, "用户 /stop 命令", true
		}
		return protocol.DispChat, "", "/stop 但没有活动 Run", true
	}
	if strings.HasPrefix(t, "/new") {
		return protocol.DispNewRun, "", "用户 /new 命令", true
	}
	if strings.HasPrefix(t, "@run-") {
		parts := strings.SplitN(t[1:], " ", 2)
		return protocol.DispSteer, strings.TrimSpace(parts[0]), "用户 @ 指名", true
	}
	// 含取消词且指向正在跑的 Run
	cancelWords := []string{"停", "算了", "先别做了", "别做了", "取消", "停一下"}
	if len(active) > 0 && containsAny(t, cancelWords) {
		return protocol.DispInterject, active[len(active)-1].Run.ID, "含取消词", true
	}
	// 明显的进度问句
	if len(active) > 0 && isProgressQuestion(t) {
		return protocol.DispAnswerNow, active[len(active)-1].Run.ID, "明显的进度问句", true
	}
	return "", "", "", false
}

func containsAny(s string, subs []string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func isProgressQuestion(t string) bool {
	for _, w := range []string{"到哪了", "在干嘛", "怎么样了", "进度", "做到哪"} {
		if strings.Contains(t, w) {
			return true
		}
	}
	return false
}

// activeRuns 返回正在跑/等用户的 Run（按创建时间）。
func (e *Engine) activeRuns(sc *SessionCtx) []*RunCtx {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	out := []*RunCtx{}
	for _, rc := range sc.runs {
		rc.mu.Lock()
		st := rc.Run.State
		rc.mu.Unlock()
		if st == protocol.RunRunning || st == protocol.RunAwaitingUser || st == protocol.RunPaused || st == protocol.RunQueued {
			out = append(out, rc)
		}
	}
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j].Run.CreatedAt.Before(out[i].Run.CreatedAt) {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

// applyRoute 落地一个路由决定。
func (e *Engine) applyRoute(sc *SessionCtx, disp protocol.Disposition, runID, text, reason, by string) {
	e.emit(protocol.LaneChat, "", protocol.EvRouteDecided, map[string]any{
		"disposition": string(disp), "runId": runID, "reason": reason, "by": by,
	})
	switch disp {
	case protocol.DispChat, protocol.DispAnswerNow:
		// 由对话轨直接回答（调用 chatModelReply）
		e.chatReply(sc, text)
	case protocol.DispSteer:
		e.steerRun(sc, runID, text)
	case protocol.DispInterject:
		e.interjectRun(sc, runID, text)
	case protocol.DispNewRun:
		e.createRunFromMessage(sc, text)
	case protocol.DispQueue:
		sc.mu.Lock()
		sc.queue = append(sc.queue, text)
		sc.mu.Unlock()
	case protocol.DispClarify:
		e.chatClarify(sc, text)
	}
}

// steerRun 把消息写进该 Run 的 inbox（下一个安全点生效）。
func (e *Engine) steerRun(sc *SessionCtx, runID, text string) {
	rc := e.runCtx(runID)
	if rc == nil {
		e.createRunFromMessage(sc, text)
		return
	}
	rc.mu.Lock()
	rc.inbox = append(rc.inbox, inboxItemOf("steer", text))
	rc.mu.Unlock()
	e.emit(protocol.LaneTask, runID, protocol.EvRunSteered, map[string]any{
		"runId": runID, "kind": "steer", "content": text,
	})
	// 立刻尝试在安全点投递（如果 Run 在等 LLM，会在下次安全点拿到）
}

// interjectRun 取消当前 Run 的工具调用 → paused → 带着这句话重新规划。
func (e *Engine) interjectRun(sc *SessionCtx, runID, text string) {
	rc := e.runCtx(runID)
	if rc == nil {
		e.createRunFromMessage(sc, text)
		return
	}
	e.emit(protocol.LaneTask, runID, protocol.EvRunSteered, map[string]any{
		"runId": runID, "kind": "interject", "content": text,
	})
	rc.mu.Lock()
	rc.injectInterject = true
	rc.interjectContent = text
	rc.interjected = true
	cancel := rc.cancel
	rc.mu.Unlock()
	// 取消当前 ctx（正在跑的 shell/MCP 调用被杀）
	if cancel != nil {
		cancel()
	}
}

// createRunFromMessage 新建 Run 并启动。
func (e *Engine) createRunFromMessage(sc *SessionCtx, text string) {
	e.CreateRun(sc.ID, text, "", protocol.LaneTask)
}

// chatClarify 对话轨问一句「这句话是给谁的」。
func (e *Engine) chatClarify(sc *SessionCtx, text string) {
	active := e.activeRuns(sc)
	if len(active) == 0 {
		e.createRunFromMessage(sc, text)
		return
	}
	rc := active[len(active)-1]
	options := []map[string]string{
		{"id": "steer", "label": "交给 " + rc.Run.ID, "effect": "作为插话进入该任务"},
		{"id": "new_run", "label": "另起一件", "effect": "新建一个任务"},
	}
	// 用对话轨的提问卡（阻塞对话轨这一轮，不影响 Run）
	e.emit(protocol.LaneChat, "", protocol.EvClarificationAsked, map[string]any{
		"clarificationId": newID("q"), "question": "这句话是给正在跑的任务，还是另起一件？",
		"understanding": "我不确定你这句是补充给 " + rc.Run.ID + "，还是新任务",
		"options": options, "default": "steer", "blocking": false, "routeClarify": true,
	})
	// 默认假设：steer
	e.steerRun(sc, rc.Run.ID, text)
}

// chatReply 让对话轨（Role=Chat 的同一内核实例）直接回答。
func (e *Engine) chatReply(sc *SessionCtx, text string) {
	e.runChatTurn(sc, text)
}

// chatModelRoute 用对话轨模型决定处置（route_message / 直接回答）。
func (e *Engine) chatModelRoute(sc *SessionCtx, text string) {
	switch e.runChatTurn(sc, text) {
	case "handled":
		return
	}
}
