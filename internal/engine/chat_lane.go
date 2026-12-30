package engine

import (
	"context"
	"strings"

	"polo-agent/internal/agent"
	"polo-agent/internal/protocol"
	"polo-agent/internal/tools"
)

// dispatchChat 同一会话只启动一个消费者。模型调用期间不持锁，插话与取消可立即执行。
func (e *Engine) dispatchChat(sc *SessionCtx, text string, async bool) {
	sc.mu.Lock()
	if sc.chatCtx.Err() != nil {
		sc.mu.Unlock()
		return
	}
	sc.pendingChat = append(sc.pendingChat, text)
	if sc.chatBusy || sc.chatCheckpoint != nil {
		sc.mu.Unlock()
		return
	}
	sc.chatBusy = true
	sc.mu.Unlock()

	if async {
		go e.drainChat(sc)
		return
	}
	e.drainChat(sc)
}

func (e *Engine) drainChat(sc *SessionCtx) {
	for {
		sc.mu.Lock()
		if sc.chatCheckpoint != nil && sc.chatCtx.Err() == nil {
			sc.chatBusy = false
			sc.mu.Unlock()
			e.chatRecoveryChanged(sc)
			return
		}
		if len(sc.pendingChat) == 0 || sc.chatCtx.Err() != nil {
			sc.pendingChat = nil
			sc.chatBusy = false
			sc.mu.Unlock()
			return
		}
		text := sc.pendingChat[0]
		sc.pendingChat[0] = ""
		sc.pendingChat = sc.pendingChat[1:]
		sc.lastUserText = text
		sc.mu.Unlock()

		e.runChatTurnFor(sc, text, nil)
	}
}

// runChatTurnFor 处理一轮对话。每轮独立记录是否已路由，避免依赖活动会话或历史事件数量。
func (e *Engine) runChatTurnFor(sc *SessionCtx, text string, checkpoint *chatCheckpoint) {
	budget := agent.ChatBudget()
	mc := e.chatModelCard()
	spec := agent.AgentSpec{
		Role:              protocol.RoleChat,
		Model:             mc.Model,
		Budget:            budget,
		MaxTurns:          2,
		RequiresSelfCheck: false, // 对话轨不设门禁
		AllowAskUser:      true,
		ContextWindow:     mc.ContextWindow,
		MaxOutputTokens:   2048, // 对话轨回复不需要长输出
	}
	spec.SystemPrompt = agent.BuildChatPrompt(agent.PromptEnv{
		WorkspaceRoot: e.ws.Root, WorkspaceID: e.ws.ID,
		PrefsSection: e.prefs.PromptSection(),
		Role:         "chat",
	})
	rt := &runtimeImpl{e: e, role: protocol.RoleChat, runID: "chat:" + sc.ID, whitelist: chatWhitelist}
	eng := agent.NewEngine(spec, rt, e.llm)
	eng.RunID = "chat:" + sc.ID
	eng.ToolMeta = e.toolMetaMap()

	sc.mu.Lock()
	hist := append([]agent.Message{}, sc.chatHist...)
	historyLen := len(hist)
	sc.mu.Unlock()
	if checkpoint == nil {
		snapshot := e.RunSnapshotText(sc.ID)
		if snapshot == "" {
			snapshot = "当前没有未结束的任务"
		}
		hist = append(hist, agent.Message{Role: "user", Content: text, RunSnapshot: snapshot})
	} else {
		rt.routed = checkpoint.routed
		rt.resumedRoute = checkpoint.routed
		budget = checkpoint.budget
	}
	eng.Transcript = hist

	res := eng.Run(sc.chatCtx, &budget, &agent.RunClock{Start: nowUTC()})
	if sc.chatCtx.Err() != nil {
		return
	}

	sc.mu.Lock()
	// 保留模型响应期间新到达的 watcher 观察。
	sc.chatHist = append(eng.Transcript, sc.chatHist[historyLen:]...)
	if res.Outcome == "interrupted" {
		sc.chatCheckpoint = &chatCheckpoint{
			token: newID("retry"), text: text, reason: res.Reason, routed: rt.routed, budget: budget,
		}
	}
	sc.mu.Unlock()

	if res.Outcome == "error" {
		e.Emit(protocol.LaneChat, sc.ID, "", protocol.EvError, map[string]any{"message": res.Reason})
	}
	// A failed request has made no routing decision. Falling back here could
	// create a second task when the original conversation resumes.
	if res.Outcome == "interrupted" || res.Outcome == "error" || res.Outcome == "cancelled" {
		return
	}
	// 规则兜底（D14）：模型没给路由决定时，用规则决定
	if !rt.routed {
		e.ruleFallback(sc, text)
	}
}

// ruleFallback 是「对话轨模型判断为主、规则兜底」的兜底分支。
func (e *Engine) ruleFallback(sc *SessionCtx, text string) {
	active := e.activeRuns(sc)
	t := strings.TrimSpace(text)
	if len(active) > 0 && isProgressQuestion(t) {
		// 只记一条 route.decided —— 对话轨模型自己的文本回复就是答案。
		// 此处仅记录决定，不能再发起一轮对话。
		e.Emit(protocol.LaneChat, sc.ID, "", protocol.EvRouteDecided, map[string]any{
			"disposition": string(protocol.DispAnswerNow),
			"runId":       active[len(active)-1].Run.ID,
			"reason":      "兜底规则：进度问句",
			"by":          "rule-fallback",
		})
		return
	}
	if isChatty(t) {
		return // 纯闲聊：模型自己的文本回复就是答案
	}
	// 其余默认当作一件新任务（另起 Run）
	e.Emit(protocol.LaneChat, sc.ID, "", protocol.EvRouteDecided, map[string]any{
		"disposition": string(protocol.DispNewRun), "runId": "", "reason": "兜底规则：可执行的新任务", "by": "rule-fallback",
	})
	// 统一由任务调度器执行并发限制，排队的任务也能立即持久化。
	e.CreateRun(sc.ID, text, "", protocol.LaneTask)
}

// isChatty 判断是不是纯闲聊/元对话（不该起 Run）。
func isChatty(t string) bool {
	t = strings.TrimSpace(strings.TrimRight(t, "。！!？?~… "))
	chatty := map[string]bool{
		"你好": true, "在吗": true, "嗨": true, "hi": true, "hello": true,
		"谢谢": true, "好的": true, "嗯": true, "再见": true, "你是谁": true,
		"早上好": true, "晚上好": true, "辛苦了": true,
	}
	if chatty[strings.ToLower(t)] {
		return true
	}
	// 很短的、不含动词的句子当闲聊
	if len([]rune(t)) <= 3 {
		return true
	}
	return false
}

// executeChatTool 是对话轨的工具执行：只允许控制类；route_message 落地路由。
func (e *Engine) executeChatTool(ctx context.Context, sessionID string, call tools.Call) tools.Result {
	if call.Name == "route_message" {
		msg, ok := e.handleRouteMessage(sessionID, call.Args)
		return tools.Result{OK: ok, Content: msg}
	}
	switch call.Name {
	case "run_list", "run_inspect", "pref_set", "watch_add", "watch_remove", "watch_list", "ask_user":
		// 控制类工具，正常执行（不设 self_check 门禁）
		return e.reg.Execute(ctx, call)
	}
	// 对话轨绝不允许能力工具
	if agent.IsCapabilityTool(call.Name) {
		return tools.ErrorResult("CHAT_LANE_FORBIDDEN",
			"对话轨不能调用能力工具 "+call.Name,
			"用 route_message 把活交给任务轨，或直接回答")
	}
	return e.reg.Execute(ctx, call)
}

// sessionFromChatRunID 把 "chat:xxx" 转成 xxx。
func sessionFromChatRunID(runID string) string {
	if strings.HasPrefix(runID, "chat:") {
		return strings.TrimPrefix(runID, "chat:")
	}
	return ""
}
