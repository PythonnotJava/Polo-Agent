package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"polo-agent/internal/agent"
	"polo-agent/internal/llm"
	"polo-agent/internal/settings"
	"polo-agent/internal/protocol"
	"polo-agent/internal/store"
	"polo-agent/internal/tools"
)

// inboxItemOf 造一个 inbox item。
func inboxItemOf(kind, content string) agent.InboxItem {
	return agent.InboxItem{Kind: kind, Content: content, At: time.Now().UTC().Format(time.RFC3339Nano)}
}

// safePoint 是 Runtime.SafePoint 的实现：取 inbox 里未消费的消息。
func (e *Engine) safePoint(runID string) ([]agent.InboxItem, bool) {
	rc := e.runCtx(runID)
	if rc == nil {
		return nil, false
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	out := []agent.InboxItem{}
	for i := range rc.inbox {
		if !rc.inbox[i].Consumed {
			rc.inbox[i].Consumed = true
			out = append(out, rc.inbox[i])
		}
	}
	interjected := rc.injectInterject
	rc.injectInterject = false
	if interjected && rc.interjectContent != "" {
		out = append(out, inboxItemOf("steer", rc.interjectContent))
		rc.interjectContent = ""
		// 同时把这条写进 transcript（interject 后重新规划）
		rc.Run.Transcript = append(rc.Run.Transcript, agent.Message{
			Role: "user", Content: "[用户插话·interject] " + out[len(out)-1].Content, Tag: "interject",
		})
	}
	return out, interjected
}

// ---- 对话轨一轮 ----

// chatWhitelist 是对话轨的工具白名单：**不能调能力工具**。
// 只允许控制类：route_message / run_list / run_inspect / pref_set / watch_* / ask_user / raise_objection。
// 注意 raise_objection 必须在里面 —— 对话轨的职责之一就是「承载反问卡 / 反驳卡」，
// 少了它模型只能拿 ask_user 顶替，用户永远看不到反驳卡。
var chatWhitelist = []string{
	"route_message", "run_list", "run_inspect", "pref_set", "pref_add", "pref_delete",
	"watch_add", "watch_remove", "watch_list", "ask_user", "raise_objection",
}

// toolMetaMap 把工具 spec 映射成 map（内核用）。
func (e *Engine) toolMetaMap() map[string]tools.Spec {
	out := map[string]tools.Spec{}
	for _, s := range e.reg.Definitions() {
		out[s.Name] = s
	}
	return out
}

// ---- Run 执行 ----

// CreateRun 新建一个 Run 并调度。
func (e *Engine) CreateRun(sessionID, goal, parentID string, lane protocol.Lane) *RunCtx {
	sc := e.EnsureSession(sessionID)
	id := newID("run")
	now := time.Now().UTC()
	run := &agent.Run{
		ID: id, SessionID: sessionID, Goal: goal,
		State: protocol.RunQueued, Phase: protocol.PhaseIdle,
		Budget: agent.DefaultBudget(), ParentID: parentID, Lane: lane,
		CreatedAt: now, UpdatedAt: now,
	}
	rc := &RunCtx{Run: run, subs: map[string]*SubCtx{}}
	sc.mu.Lock()
	sc.runs[id] = rc
	sc.mu.Unlock()
	e.persistRun(rc)
	e.emit(protocol.LaneTask, id, protocol.EvRunCreated, map[string]any{
		"runId": id, "goal": goal, "state": string(protocol.RunQueued), "parentId": parentID,
	})
	e.scheduleNext(sc)
	return rc
}


// startRun 启动一个 Run 的 goroutine。
func (e *Engine) startRun(rc *RunCtx) {
	rc.mu.Lock()
	// A stale scheduler snapshot must not resume an interrupted request.
	// Only ResumeRun may move the checkpoint back into the queue.
	if rc.Run.State != protocol.RunQueued {
		rc.mu.Unlock()
		return
	}
	rc.Run.State = protocol.RunRunning
	ctx, cancel := context.WithCancel(e.rootCtx)
	rc.cancel = cancel
	rc.Run.Ctx = ctx
	rc.clock = &agent.RunClock{Start: time.Now()}
	// 初始化 transcript（首条用户消息）
	if len(rc.Run.Transcript) == 0 {
		rc.Run.Transcript = []agent.Message{{Role: "user", Content: rc.Run.Goal}}
	}
	rc.mu.Unlock()
	e.emitRunState(rc)

	go e.execRun(rc)
}

// execRun 是 Run 的 goroutine 主体：跑完整 agent 循环，处理结果与 interject 重启。
func (e *Engine) execRun(rc *RunCtx) {
	ctx := rc.Run.Ctx
	for {
		eng := e.buildRunEngine(rc)
		res := eng.Run(ctx, &rc.Run.Budget, rc.clock)

		// 把最新 transcript 写回 Run（budget 是传指针进去的，已就地累加）
		rc.mu.Lock()
		rc.Run.Transcript = eng.Transcript
		if res.Outcome == "interrupted" {
			rc.resumeEngine = eng
		}
		rc.mu.Unlock()

		if res.Outcome == "cancelled" && rc.wasInterjected() {
			// interject：Run 进 paused，然后带着插话重新规划
			e.transitionState(rc, protocol.RunPaused, "interject")
			e.persistRun(rc)
			// 重新开一轮（保留 transcript + 插话已注入）
			rc.mu.Lock()
			ctx, cancel := context.WithCancel(e.rootCtx)
			rc.cancel = cancel
			rc.Run.Ctx = ctx
			rc.Run.State = protocol.RunRunning
			rc.Run.Phase = protocol.PhaseActing
			rc.clock = &agent.RunClock{Start: time.Now()}
			rc.mu.Unlock()
			e.emitRunState(rc)
			continue
		}

		e.finishRun(rc, res)
		return
	}
}

func budget(b *agent.Budget) *agent.Budget { return b }

func (rc *RunCtx) wasInterjected() bool {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if !rc.interjected {
		return false
	}
	rc.interjected = false
	return true
}

// buildRunEngine 为 Run 建一个内核实例。
func (e *Engine) buildRunEngine(rc *RunCtx) *agent.Engine {
	rc.mu.Lock()
	run := rc.Run
	eng := rc.resumeEngine
	rc.resumeEngine = nil
	rc.mu.Unlock()
	mc := e.mainModelCard()
	spec := agent.AgentSpec{
		Role:              protocol.RoleMain,
		Model:             mc.Model,
		Budget:            run.Budget,
		MaxTurns:          run.Budget.MaxTurns,
		Timeout:           time.Duration(run.Budget.MaxDurationSec) * time.Second,
		RequiresSelfCheck: true,
		AllowAskUser:      true,
		AllowSpawn:        true,
		ContextWindow:     mc.ContextWindow,
		MaxOutputTokens:   mc.MaxOutputTokens,
	}
	spec.SystemPrompt = agent.BuildSystemPrompt(agent.PromptEnv{
		WorkspaceRoot: e.ws.Root, WorkspaceID: e.ws.ID,
		SkillSection: e.refreshedSkillSection(),
		MCPSection:   e.mcp.PromptSection(),
		PrefsSection: e.prefs.PromptSection(),
		ToolList:     e.toolListText(),
		Role:         "main",
	})
	rt := &runtimeImpl{e: e, role: protocol.RoleMain, runID: run.ID}
	if eng == nil {
		eng = agent.NewEngine(spec, rt, e.llm)
	} else {
		eng.Spec, eng.RT, eng.Client = spec, rt, e.llm
	}
	eng.RunID = run.ID
	eng.ToolMeta = e.toolMetaMap()
	eng.Transcript = append([]agent.Message{}, run.Transcript...)
	if n := len(eng.Transcript); n > 0 {
		last := &eng.Transcript[n-1]
		if last.Role == "user" && last.RunSnapshot == "" {
			last.RunSnapshot = e.RunSnapshotText(run.SessionID)
			if n == 1 && isWorkspaceOverview(last.Content, e.ws.Root) {
				last.RunSnapshot += workspacePreview(e.ws.Root)
			}
		}
	}
	return eng
}

func (e *Engine) refreshedSkillSection() string {
	idx := e.RefreshSkills()
	return idx.PromptSection()
}

func (e *Engine) toolListText() string {
	var sb strings.Builder
	for _, s := range e.reg.Definitions() {
		desc := s.Description
		if i := strings.Index(desc, "。"); i > 0 && i < 60 {
			desc = desc[:i]
		}
		if len([]rune(desc)) > 40 {
			desc = string([]rune(desc)[:40]) + "…"
		}
		sb.WriteString(fmt.Sprintf("- `%s`（%s, %s）：%s\n", s.Name, s.Class,
			map[bool]string{true: "只读", false: "有副作用"}[s.ReadOnly], desc))
	}
	return sb.String()
}

func (e *Engine) mainModelName() string { return e.mainModelCard().Model }

// mainModelCard 返回主模型的模型卡（没有配置时返回零值）。
func (e *Engine) mainModelCard() settings.ModelCard {
	if e.set != nil {
		if m, ok := e.set.MainModel(); ok {
			return m
		}
	}
	return settings.ModelCard{}
}

// chatModelCard 返回对话轨模型卡（空则沿用主模型）。
func (e *Engine) chatModelCard() settings.ModelCard {
	if e.set != nil {
		if m, ok := e.set.ChatModel(); ok {
			return m
		}
	}
	return settings.ModelCard{}
}

// transitionState 改 Run 状态并推事件。
func (e *Engine) transitionState(rc *RunCtx, st protocol.RunState, reason string) {
	rc.mu.Lock()
	rc.Run.State = st
	rc.Run.UpdatedAt = time.Now().UTC()
	rc.mu.Unlock()
	e.emit(protocol.LaneTask, rc.Run.ID, protocol.EvRunState, map[string]any{
		"runId": rc.Run.ID, "state": string(st), "reason": reason,
	})
}

// finishRun 收尾：落终态、推完成卡、调度队列。
func (e *Engine) finishRun(rc *RunCtx, res agent.EngineResult) {
	rc.mu.Lock()
	run := rc.Run
	final := ""
	switch res.Outcome {
	case "done":
		run.State = protocol.RunDone
		run.Phase = protocol.PhaseDone
		final = res.Message
	case "awaiting_user":
		run.State = protocol.RunAwaitingUser
	case "budget":
		run.State = protocol.RunPaused
		run.Error = res.Reason
	case "cancelled":
		run.State = protocol.RunCancelled
	case "interrupted":
		run.State = protocol.RunInterrupted
		run.Error = res.Reason
	case "error":
		run.State = protocol.RunError
		run.Error = res.Reason
	default:
		run.State = protocol.RunDone
	}
	run.UpdatedAt = time.Now().UTC()
	rc.mu.Unlock()

	e.persistRun(rc)
	e.emitRunState(rc)

	if final != "" {
		// 存对话流里的完成卡（Run 的输出不逐字进对话轨，只有完成卡）
		_ = e.st.AddMessage(store.Message{
			ID: newID("m"), SessionID: run.SessionID, RunID: run.ID,
			Lane: string(protocol.LaneTask), Role: "assistant", Content: final,
			MetaJSON: `{"card":"run_done"}`,
		})
		e.emit(protocol.LaneTask, run.ID, protocol.EvMessageCompleted, map[string]any{
			"runId": run.ID, "role": "assistant", "content": final, "final": true, "card": "run_done",
		})
	}
	if res.Outcome == "budget" {
		e.emit(protocol.LaneTask, run.ID, protocol.EvBudgetUpdated, map[string]any{
			"runId": run.ID, "exhausted": true, "reason": res.Reason,
		})
	}
	// 调度队列
	if sc := e.sessionOf(run.SessionID); sc != nil {
		// 队列里的文字 → 新 Run
		e.drainQueue(sc)
		e.scheduleNext(sc)
	}
}

// drainQueue 把 session 待办（queue）转成新 Run。
func (e *Engine) drainQueue(sc *SessionCtx) {
	sc.mu.Lock()
	if len(sc.queue) == 0 {
		sc.mu.Unlock()
		return
	}
	texts := sc.queue
	sc.queue = nil
	sc.mu.Unlock()
	for _, t := range texts {
		e.CreateRun(sc.ID, t, "", protocol.LaneTask)
	}
}

// ---- 状态查询 ----



// TranslateJSON 只是工具函数。
func jsonOf(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

var _ = llm.NewClient
