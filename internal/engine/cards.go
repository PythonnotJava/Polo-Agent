package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"polo-agent/internal/agent"
	"polo-agent/internal/prefs"
	"polo-agent/internal/protocol"
	"polo-agent/internal/store"
	"polo-agent/internal/tools"
	"polo-agent/internal/watch"
)

// ---- 写租约（§5.7）----

// acquireLease 申请 path lease。同一路径同一时刻只允许一个 Run 写。
func (e *Engine) acquireLease(runID, rel string) (func(), string, bool) {
	key := strings.ToLower(filepath.ToSlash(filepath.Clean(rel)))
	e.leaseMu.Lock()
	defer e.leaseMu.Unlock()
	if owner, ok := e.leases[key]; ok {
		if owner == runID {
			// 同一 Run 可重入：不释放别人的
			return func() {}, owner, true
		}
		return nil, owner, false
	}
	e.leases[key] = runID
	e.emit(protocol.LaneTask, runID, protocol.EvLeaseAcquired, map[string]any{
		"path": key, "runId": runID,
	})
	var released bool
	return func() {
		e.leaseMu.Lock()
		defer e.leaseMu.Unlock()
		if released {
			return
		}
		released = true
		if e.leases[key] == runID {
			delete(e.leases, key)
			e.emit(protocol.LaneTask, runID, protocol.EvLeaseReleased, map[string]any{
				"path": key, "runId": runID,
			})
		}
	}, runID, true
}

// acquireShell 申请工作区级 shell 互斥锁。
func (e *Engine) acquireShell(runID string) (func(), string, bool) {
	e.leaseMu.Lock()
	defer e.leaseMu.Unlock()
	if e.shellOwner != "" && e.shellOwner != runID {
		return nil, e.shellOwner, false
	}
	e.shellOwner = runID
	return func() {
		e.leaseMu.Lock()
		defer e.leaseMu.Unlock()
		if e.shellOwner == runID {
			e.shellOwner = ""
		}
	}, runID, true
}

// LeaseSnapshot 返回当前租约（调试 / UI）。
func (e *Engine) LeaseSnapshot() map[string]string {
	e.leaseMu.Lock()
	defer e.leaseMu.Unlock()
	out := map[string]string{}
	for k, v := range e.leases {
		out[k] = v
	}
	return out
}

// ---- 审批 ----

// requestApproval 发审批卡，阻塞到用户回应。
func (e *Engine) requestApproval(ctx context.Context, role protocol.Role, runID, callID, tool string, args map[string]any, spec tools.Spec, isMCP bool, mcpReadOnly bool) (agent.ApprovalOutcome, error) {
	id := newID("ap")
	// 本会话该类工具已放行（always）
	if e.approvalAlwaysAllowed(tool) {
		return agent.ApprovalOutcome{Decision: "approve", ID: id}, nil
	}
	// 「仍然我的」= 对该 actionHash 的审批同意（§4.3）
	ah := actionHashOfCall(tool, args)
	if e.consumeGrant(runID, ah) {
		return agent.ApprovalOutcome{Decision: "approve", ID: id}, nil
	}

	argsJSON, _ := json.Marshal(args)
	_ = e.st.AddApproval(store.ApprovalRow{
		ID: id, SessionID: e.sessionForRun(runID), RunID: runID, CallID: callID,
		Tool: tool, ArgsJSON: string(argsJSON), Status: "pending",
	})

	ch := make(chan agent.ApprovalOutcome, 1)
	e.pendMu.Lock()
	e.approvals[id] = ch
	e.pendMu.Unlock()
	defer func() {
		e.pendMu.Lock()
		delete(e.approvals, id)
		e.pendMu.Unlock()
	}()

	diff := ""
	if tool == "fs_write" {
		diff = e.diffPreview(args)
	}
	e.emit(protocol.LaneTask, runID, protocol.EvApprovalRequested, map[string]any{
		"approvalId": id, "callId": callID, "tool": tool, "args": args,
		"diff": diff, "runId": runID, "irreversible": isIrreversible(tool, args, e),
	})
	// 阻塞等待
	select {
	case out := <-ch:
		e.emit(protocol.LaneTask, runID, protocol.EvApprovalResolved, map[string]any{
			"approvalId": id, "decision": out.Decision,
		})
		_ = e.st.ResolveApproval(id, out.Decision)
		if out.Decision == "always" {
			e.markApprovalAlways(tool)
		}
		return out, nil
	case <-ctx.Done():
		_ = e.st.ResolveApproval(id, "cancelled")
		return agent.ApprovalOutcome{}, ctx.Err()
	}
}

// ResolveApproval 由 UI 命令调用。
func (e *Engine) ResolveApproval(id, decision string) error {
	e.pendMu.Lock()
	ch := e.approvals[id]
	e.pendMu.Unlock()
	if ch == nil {
		return fmt.Errorf("没有待决的审批: %s", id)
	}
	select {
	case ch <- agent.ApprovalOutcome{Decision: decision, ID: id}:
		return nil
	default:
		return fmt.Errorf("审批 %s 已处理", id)
	}
}

func (e *Engine) approvalAlwaysAllowed(tool string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.alwaysAllowed != nil && e.alwaysAllowed[tool]
}

func (e *Engine) markApprovalAlways(tool string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.alwaysAllowed == nil {
		e.alwaysAllowed = map[string]bool{}
	}
	e.alwaysAllowed[tool] = true
}

// isIrreversible 判断这次调用是否属于不可逆清单（auto 也绕不过）。
func isIrreversible(tool string, args map[string]any, e *Engine) bool {
	switch tool {
	case "fs_delete", "shell_exec", "shell_exec_background":
		return true
	case "fs_write":
		if p, ok := args["path"].(string); ok && e.pathExists(p) {
			return true
		}
	}
	if strings.HasPrefix(tool, "mcp__") {
		return !e.mcpReadOnly(tool)
	}
	return false
}

// diffPreview 给 fs_write 生成简单 diff 预览。
func (e *Engine) diffPreview(args map[string]any) string {
	rel, _ := args["path"].(string)
	newContent, _ := args["content"].(string)
	abs, err := e.ws.Resolve(rel)
	if err != nil {
		return "(路径被拒绝)"
	}
	old := ""
	if raw, err := readFile(abs); err == nil {
		old = string(raw)
	}
	if old == "" {
		return fmt.Sprintf("新文件 %s（%d 字节）\n%s", rel, len(newContent), head(newContent, 600))
	}
	return fmt.Sprintf("覆盖 %s\n--- 原内容（%d 字节）---\n%s\n+++ 新内容（%d 字节）+++\n%s",
		rel, len(old), head(old, 400), len(newContent), head(newContent, 400))
}

// PendingCardIDs 只恢复本会话中仍有等待者的卡片，已取消或重启前的记录不可再次提交。
func (e *Engine) PendingCardIDs(questions []store.ClarificationRow, objections []store.ObjectionRow) map[string]bool {
	e.pendMu.Lock()
	defer e.pendMu.Unlock()
	live := make(map[string]bool)
	for _, q := range questions {
		if e.clarifies[q.ID] != nil {
			live[q.ID] = true
		}
	}
	for _, o := range objections {
		if e.objections[o.ID] != nil {
			live[o.ID] = true
		}
	}
	return live
}

// ---- 反问卡 ----

func (e *Engine) askUser(ctx context.Context, role protocol.Role, runID string, c agent.Clarification) (agent.ClarifyAnswer, error) {
	id := newID("q")
	c.ID = id
	optsJSON, _ := json.Marshal(c.Options)
	_ = e.st.AddClarification(store.ClarificationRow{
		ID: id, SessionID: e.sessionForRun(runID), RunID: runID,
		Question: c.Question, Understanding: c.Understanding,
		OptionsJSON: string(optsJSON), DefaultID: c.Default,
		Blocking: c.Blocking, Status: "open",
	})

	// 先把待决通道挂上，再发事件（避免 UI 立刻回答时的竞态）
	var ch chan agent.ClarifyAnswer
	if c.Blocking {
		ch = make(chan agent.ClarifyAnswer, 1)
		e.pendMu.Lock()
		e.clarifies[id] = ch
		e.pendMu.Unlock()
	}
	// 标记 Run 进入 awaiting_user（只暂停这一个 Run）
	if rc := e.runCtx(runID); rc != nil && c.Blocking {
		e.setRunWaiting(rc, "clarification", id)
	}
	e.emit(protocol.LaneTask, runID, protocol.EvClarificationAsked, map[string]any{
		"clarificationId": id, "question": c.Question, "understanding": c.Understanding,
		"options": c.Options, "default": c.Default, "blocking": c.Blocking, "runId": runID,
	})
	e.emit(protocol.LaneTask, runID, protocol.EvPhaseChanged, map[string]any{
		"runId": runID, "phase": string(protocol.PhaseClarifying),
	})

	if !c.Blocking {
		// 非阻塞：按默认假设继续，同时把卡片标成已处理（否则 DB 里永远是 open）
		def := c.Default
		if def == "" && len(c.Options) > 0 {
			def = c.Options[0].ID
		}
		_ = e.st.AnswerClarification(id, def, "(未阻塞：按默认假设继续)")
		e.emit(protocol.LaneTask, runID, protocol.EvClarificationDone, map[string]any{
			"clarificationId": id, "optionId": def, "text": "未阻塞：按默认假设继续",
		})
		return agent.ClarifyAnswer{OptionID: def}, nil
	}

	defer func() {
		e.pendMu.Lock()
		delete(e.clarifies, id)
		e.pendMu.Unlock()
	}()

	select {
	case ans := <-ch:
		_ = e.st.AnswerClarification(id, ans.OptionID, ans.Text)
		if rc := e.runCtx(runID); rc != nil {
			e.clearRunWaiting(rc)
		}
		e.emit(protocol.LaneTask, runID, protocol.EvClarificationDone, map[string]any{
			"clarificationId": id, "optionId": ans.OptionID, "text": ans.Text,
		})
		e.emit(protocol.LaneTask, runID, protocol.EvPhaseChanged, map[string]any{
			"runId": runID, "phase": string(protocol.PhaseActing),
		})
		return ans, nil
	case <-ctx.Done():
		_ = e.st.AnswerClarification(id, "", "")
		return agent.ClarifyAnswer{}, ctx.Err()
	}
}

// AnswerClarification 由 UI 命令调用：不重新路由、不重跑 self_check。
func (e *Engine) AnswerClarification(id, optionID, text string) error {
	optionID, text = strings.TrimSpace(optionID), strings.TrimSpace(text)
	if optionID == "" && text == "" {
		return fmt.Errorf("请选择选项或输入你的回答")
	}
	e.pendMu.Lock()
	defer e.pendMu.Unlock()
	ch := e.clarifies[id]
	if ch == nil {
		return fmt.Errorf("没有待决的提问卡: %s", id)
	}
	select {
	case ch <- agent.ClarifyAnswer{OptionID: optionID, Text: text}:
		delete(e.clarifies, id)
		return nil
	default:
		return fmt.Errorf("提问卡 %s 已处理", id)
	}
}

// ---- 反驳卡 ----

func (e *Engine) raiseObjection(ctx context.Context, role protocol.Role, runID string, o agent.Objection) (agent.ObjectionDecision, error) {
	id := newID("ob")
	o.ID = id
	// Go 侧校验 evidence 里的 路径:行号 是否真的存在
	o.Unverified = !e.verifyEvidence(o.Evidence)
	payload, _ := json.Marshal(o)
	_ = e.st.AddObjection(store.ObjectionRow{
		ID: id, SessionID: e.sessionForRun(runID), RunID: runID,
		Stance: o.Stance, ActionHash: o.ActionHash, Payload: string(payload), Status: "open",
	})
	var ch chan agent.ObjectionDecision
	if o.Stance == "block" {
		ch = make(chan agent.ObjectionDecision, 1)
		e.pendMu.Lock()
		e.objections[id] = ch
		e.pendMu.Unlock()
	}
	if rc := e.runCtx(runID); rc != nil && o.Stance == "block" {
		e.setRunWaiting(rc, "objection", id)
	}
	e.emit(protocol.LaneTask, runID, protocol.EvObjectionRaised, map[string]any{
		"objectionId": id, "stance": o.Stance, "headline": o.Headline, "goal": o.Goal, "problem": o.Problem,
		"evidence": o.Evidence, "consequences": o.Consequences, "alternative": o.Alternative,
		"question": o.Question, "actionHash": o.ActionHash, "unverified": o.Unverified, "runId": runID,
	})
	if o.Stance != "block" {
		_ = e.st.ResolveObjection(id, "warn", "")
		return agent.ObjectionDecision{Choice: "warn"}, nil
	}
	e.emit(protocol.LaneTask, runID, protocol.EvPhaseChanged, map[string]any{
		"runId": runID, "phase": string(protocol.PhaseObjecting),
	})

	defer func() {
		e.pendMu.Lock()
		delete(e.objections, id)
		e.pendMu.Unlock()
	}()

	select {
	case choice := <-ch:
		_ = e.st.ResolveObjection(id, choice.Choice, choice.Text)
		if rc := e.runCtx(runID); rc != nil {
			e.clearRunWaiting(rc)
		}
		e.emit(protocol.LaneTask, runID, protocol.EvObjectionResolved, map[string]any{
			"objectionId": id, "choice": choice.Choice, "text": choice.Text,
		})
		e.emit(protocol.LaneTask, runID, protocol.EvPhaseChanged, map[string]any{
			"runId": runID, "phase": string(protocol.PhaseActing),
		})
		return choice, nil
	case <-ctx.Done():
		_ = e.st.ResolveObjection(id, "cancelled", "")
		return agent.ObjectionDecision{}, ctx.Err()
	}
}

// ResolveObjection 由 UI 命令调用（accept | override）。
func (e *Engine) ResolveObjection(id, choice string) error {
	if choice != "accept" && choice != "override" {
		return fmt.Errorf("未知的反驳卡选项")
	}
	return e.submitObjection(id, agent.ObjectionDecision{Choice: choice})
}

func (e *Engine) ReplyObjection(id, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return fmt.Errorf("请输入你的方案")
	}
	return e.submitObjection(id, agent.ObjectionDecision{Choice: "custom", Text: text})
}

func (e *Engine) submitObjection(id string, choice agent.ObjectionDecision) error {
	e.pendMu.Lock()
	defer e.pendMu.Unlock()
	ch := e.objections[id]
	if ch == nil {
		return fmt.Errorf("没有待决的异议卡: %s", id)
	}
	select {
	case ch <- choice:
		delete(e.objections, id)
		return nil
	default:
		return fmt.Errorf("异议卡 %s 已处理", id)
	}
}

// verifyEvidence 校验 evidence 里的 路径:行号 是否存在。
// 规则：含 `path:line` 形式就检查文件存在且行数覆盖该行；纯命令输出/描述性证据不校验。
func (e *Engine) verifyEvidence(evidence []string) bool {
	ok := true
	for _, ev := range evidence {
		path, line, hasLine := splitPathLine(ev)
		if path == "" {
			continue
		}
		abs, err := e.ws.Resolve(path)
		if err != nil {
			// 也允许是绝对路径
			abs = path
		}
		raw, err := readFile(abs)
		if err != nil {
			ok = false
			continue
		}
		if hasLine && line > 0 {
			n := strings.Count(string(raw), "\n") + 1
			if line > n {
				ok = false
			}
		}
	}
	return ok
}

// splitPathLine 从 "internal/store/store.go:41" 里拆出路径与行号。
func splitPathLine(s string) (path string, line int, hasLine bool) {
	s = strings.TrimSpace(s)
	// 去掉括号说明
	if i := strings.IndexAny(s, " （("); i > 0 {
		s = s[:i]
	}
	i := strings.LastIndex(s, ":")
	if i <= 0 {
		return "", 0, false
	}
	n := 0
	_, err := fmt.Sscanf(s[i+1:], "%d", &n)
	if err != nil {
		return "", 0, false
	}
	return s[:i], n, true
}

// ---- 自问记录 ----

func (e *Engine) recordSelfCheck(runID string, sc agent.SelfCheck) error {
	payload, _ := json.Marshal(sc)
	return e.st.AddSelfCheck(store.SelfCheckRow{
		ID: newID("sc"), SessionID: e.sessionForRun(runID), RunID: runID,
		Kind: sc.Kind, Payload: string(payload),
	})
}

// ---- 反驳去重 ----

func (e *Engine) objectionSeen(runID, hash string) bool {
	e.objectionMu.Lock()
	defer e.objectionMu.Unlock()
	return e.objectionsSeen[runID+"|"+hash]
}

func (e *Engine) markObjection(runID, hash, stance string) string {
	e.objectionMu.Lock()
	defer e.objectionMu.Unlock()
	k := runID + "|" + hash
	e.objectionsSeen[k] = true
	return k
}

// recordGrant 记录「仍然我的」授权（对同一 actionHash 不再弹审批）。
func (e *Engine) recordGrant(runID, hash string) {
	e.objectionMu.Lock()
	defer e.objectionMu.Unlock()
	e.grants[runID+"|"+hash] = true
}

// consumeGrant 检查并消费授权。
func (e *Engine) consumeGrant(runID, hash string) bool {
	e.objectionMu.Lock()
	defer e.objectionMu.Unlock()
	k := runID + "|" + hash
	if e.grants[k] {
		delete(e.grants, k)
		return true
	}
	return false
}

func actionHashOfCall(tool string, args map[string]any) string {
	b, _ := json.Marshal(args)
	return actionHashOfStr(tool + "|" + string(b))
}

func actionHashOfStr(s string) string {
	// 用 FNV 简化（只需稳定短哈希）
	var h uint64 = 1469598103934665603
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= 1099511628211
	}
	return fmt.Sprintf("%016x", h)
}

// ---- 待决问题的查询（run_inspect question mode）----

func (e *Engine) pendingQuestion(runID string) map[string]any {
	rows, err := e.st.ListClarifications(e.SessionID())
	if err == nil {
		for _, c := range rows {
			if c.RunID == runID && c.Status == "open" {
				return map[string]any{"type": "clarification", "id": c.ID, "question": c.Question}
			}
		}
	}
	obs, err := e.st.ListObjections(e.SessionID())
	if err == nil {
		for _, o := range obs {
			if o.RunID == runID && o.Status == "open" {
				return map[string]any{"type": "objection", "id": o.ID, "payload": o.Payload}
			}
		}
	}
	return nil
}

// setRunWaiting / clearRunWaiting 维护 Run 的 awaiting_user 状态。
func (e *Engine) setRunWaiting(rc *RunCtx, kind, id string) {
	rc.mu.Lock()
	rc.waiting = kind
	rc.Run.State = protocol.RunAwaitingUser
	rc.mu.Unlock()
	e.emitRunState(rc)
}

func (e *Engine) clearRunWaiting(rc *RunCtx) {
	rc.mu.Lock()
	rc.waiting = ""
	rc.Run.State = protocol.RunRunning
	rc.mu.Unlock()
	e.emitRunState(rc)
}

// ---- watcher 接线 ----

func (e *Engine) wireWatch() {
	e.watch.SetOnFire(func(f watch.Fire) {
		obs := f.Observation
		// 先落库（UI 能列出 + 能删），再推事件；id 一起发出去，前端才能删到同一条
		pathsJSON, _ := json.Marshal(obs.Paths)
		obsID := newID("obs")
		_ = e.st.AddObservation(store.ObservationRow{
			ID: obsID, SessionID: e.SessionID(), WatcherID: obs.WatcherID,
			Type: obs.Type, Summary: obs.Summary, Events: obs.Events,
			PathsJSON: string(pathsJSON), Sink: obs.Sink, At: obs.At,
		})
		e.emit(protocol.LaneWatch, "", protocol.EvObservationRaised, map[string]any{
			"id": obsID,
			"watcherId": obs.WatcherID, "type": obs.Type, "summary": obs.Summary,
			"events": obs.Events, "paths": obs.Paths, "sink": obs.Sink, "at": obs.At,
		})
		switch {
		case strings.HasPrefix(f.Sink, "feed:"):
			runID := strings.TrimPrefix(f.Sink, "feed:")
			rc := e.runCtx(runID)
			if rc == nil || !e.runAlive(rc) {
				// Run 不在了（没跑过 / 已经结束）→ 明确告警，别让观察石沉大海
				e.emit(protocol.LaneWatch, "", protocol.EvError, map[string]any{
					"kind": "watch_feed_missing_run",
					"message": fmt.Sprintf("监听 %s 的 sink=feed:%s 找不到在跑的 Run，这条观察被丢掉（改成 notify 或换一个 Run）",
						obs.WatcherID, runID),
					"watcherId": obs.WatcherID, "runId": runID,
				})
				return
			}
			rc.mu.Lock()
			rc.inbox = append(rc.inbox, agent.InboxItem{
				Kind: "observation", Content: obs.Summary, At: obs.At,
			})
			rc.mu.Unlock()
		case f.Sink == "drop":
			// 只记日志
		default:
			// notify → 进对话轨：下一轮对话它就能看到（当作一条观察消息）
			e.feedChatObservation(obs)
		}
	})
	e.watch.SetOnFired(func(id string, count int) {
		e.emit(protocol.LaneWatch, "", protocol.EvWatcherFired, map[string]any{
			"watcherId": id, "events": count,
		})
	})
}

// runAlive 判断这个 Run 还在跑（还是终态了）。
// feed:<runId> 的观察只对「还活着的」Run 有意义；对死 Run 塞 inbox 永远不会被消费。
func (e *Engine) runAlive(rc *RunCtx) bool {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	switch rc.Run.State {
	case protocol.RunDone, protocol.RunCancelled, protocol.RunError:
		return false
	}
	return true
}

// feedChatObservation 把一条观察塞进对话轨，让下一轮对话能看到。
// 之前 notify 分支只发 UI 卡片就完了 —— 模型永远不知道有这事。
func (e *Engine) feedChatObservation(obs watch.Observation) {
	sc := e.sessionOf(e.SessionID())
	if sc == nil {
		return
	}
	text := fmt.Sprintf("[观察] %s（%s）", obs.Summary, obs.WatcherID)
	if len(obs.Paths) > 0 {
		text += " 涉及：" + strings.Join(obs.Paths, ", ")
	}
	sc.mu.Lock()
	sc.chatHist = append(sc.chatHist, agent.Message{
		Role: "user", Content: text, Tag: "observation",
	})
	sc.mu.Unlock()
	// 也给 UI 一条提示消息（对话流里能看到「有观察进来了」）
	_ = e.st.AddMessage(store.Message{
		ID: newID("m"), SessionID: sc.ID, Lane: string(protocol.LaneChat),
		Role: "assistant", Content: text, MetaJSON: `{"card":"observation"}`,
	})
	e.Emit(protocol.LaneChat, sc.ID, "", protocol.EvMessageCompleted, map[string]any{
		"role": "assistant", "content": text, "card": "observation",
	})
}

// AddWatcher 添加 watcher 并落库 + 写 .agent/config.json。
// id 必须在这里先分配：watch.Manager.Add 是按值收参的，它内部补的 id 传不回来，
// 否则下面落库/写盘拿到的还是空 id（watchers 表里会出现 id='' 的行）。
func (e *Engine) AddWatcher(w watch.Watcher) error {
	if w.ID == "" {
		w.ID = newID("w")
	}
	if err := e.watch.Add(w); err != nil {
		return err
	}
	conf, _ := json.Marshal(w)
	_ = e.st.SaveWatcher(store.WatcherRow{ID: w.ID, SessionID: e.SessionID(), Type: w.Type, Config: string(conf)})
	e.persistWatchers()
	return nil
}

// RemoveWatcher 移除 watcher。
func (e *Engine) RemoveWatcher(id string) {
	e.watch.Remove(id)
	_ = e.st.DeleteWatcher(id)
	e.persistWatchers()
}

// restoreWatchers 从 .agent/config.json 读回 watcher 列表。
// watcher 是「工作区级」的（写盘存在 .agent/config.json），所以打开工作区时必须读回来 ——
// 不然重启后监听列表是空的，写盘等于白写。
func (e *Engine) restoreWatchers() int {
	raw, err := readFile(e.ws.ConfigPath())
	if err != nil {
		return 0
	}
	var cfg struct {
		Watchers []watch.Watcher `json:"watchers"`
	}
	if json.Unmarshal(raw, &cfg) != nil {
		return 0
	}
	n := 0
	for _, w := range cfg.Watchers {
		if w.Type == "" {
			continue
		}
		if w.Enabled == false {
			w.Enabled = true
		}
		if err := e.watch.Add(w); err != nil {
			continue // 单条坏了不影响其余
		}
		n++
	}
	return n
}

// persistWatchers 把 watcher 列表写进 .agent/config.json。
func (e *Engine) persistWatchers() {
	list := e.watch.List()
	cfg := map[string]any{}
	if raw, err := readFile(e.ws.ConfigPath()); err == nil {
		_ = json.Unmarshal(raw, &cfg)
	}
	cfg["watchers"] = list
	b, _ := json.MarshalIndent(cfg, "", "  ")
	_ = writeFileAtomic(e.ws.ConfigPath(), b)
}

// SetPref 写偏好并镜像进 db。
func (e *Engine) SetPref(key string, val any) error {
	if err := e.prefs.Set(key, val); err != nil {
		return err
	}
	_ = e.st.SetPref(key, val)
	// 同步写回 preferences.json（prefs.Set 已写）
	return nil
}

// DelPref 删掉一条偏好条目（镜像进 db：删完把整份偏好刷一遍）。
func (e *Engine) DelPref(key string) error {
	if err := e.prefs.Delete(key); err != nil {
		return err
	}
	p := e.prefs.Get()
	_ = e.st.SetPref("ask_policy", p.AskPolicy)
	_ = e.st.SetPref("objection_policy", p.ObjectionPolicy)
	_ = e.st.SetPref("notes", p.Notes)
	return nil
}

// PrefEntries 返回条目化偏好（设置页用）。
func (e *Engine) PrefEntries() []prefs.PrefEntry { return e.prefs.Entries() }

// Prefs 返回偏好存储。
func (e *Engine) Prefs() interface{ PromptSection() string } { return e.prefs }

// WatchManager 返回 watcher 管理器（UI 用）。
func (e *Engine) WatchManager() *watch.Manager { return e.watch }

// MCPManager 返回 MCP 管理器（UI 用）。
func (e *Engine) MCPManager() interface{} { return e.mcp }

var _ = time.Now
