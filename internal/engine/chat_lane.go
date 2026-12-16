package engine

import (
	"context"
	"strings"

	"polo-agent/internal/agent"
	"polo-agent/internal/protocol"
	"polo-agent/internal/tools"
)

// runChatTurnFor 跑对话轨一轮（Role=Chat 的内核实例）。
// 关键：对话轨调用 route_message 时必须由这里落地（它的 ExecuteTool 走 chat 分支）。
func (e *Engine) runChatTurnFor(sc *SessionCtx, text string) {
	// 递归保护：对话轨一轮里绝不允许再进一轮（否则 route → chat → route 会打转）
	sc.chatMu.Lock()
	if sc.chatDepth > 0 {
		sc.chatMu.Unlock()
		return
	}
	sc.chatDepth++
	sc.chatMu.Unlock()
	defer func() {
		sc.chatMu.Lock()
		sc.chatDepth--
		sc.chatMu.Unlock()
	}()
	e.chatSeq(sc)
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
		RunsSnapshot: e.RunSnapshotText(sc.ID),
		PrefsSection: e.prefs.PromptSection(),
		Role:         "chat",
	})
	rt := &runtimeImpl{e: e, role: protocol.RoleChat, runID: "chat:" + sc.ID, whitelist: chatWhitelist}
	eng := agent.NewEngine(spec, rt, e.llm)
	eng.RunID = "chat:" + sc.ID
	eng.ToolMeta = e.toolMetaMap()

	sc.mu.Lock()
	hist := append([]agent.Message{}, sc.chatHist...)
	sc.lastUserText = text
	sc.mu.Unlock()
	hist = append(hist, agent.Message{Role: "user", Content: text})
	eng.Transcript = hist

	// 记录本轮之前的事件数，判断模型是否调了 route_message
	before := len(e.eventsOfType(protocol.EvRouteDecided))

	res := eng.Run(context.Background(), &budget, &agent.RunClock{Start: nowUTC()})

	sc.mu.Lock()
	sc.chatHist = eng.Transcript
	sc.mu.Unlock()

	if res.Outcome == "error" {
		e.emit(protocol.LaneChat, "", protocol.EvError, map[string]any{"message": res.Reason})
	}
	// 规则兜底（D14）：模型没给路由决定时，用规则决定
	if len(e.eventsOfType(protocol.EvRouteDecided)) == before {
		e.ruleFallback(sc, text)
	}
}

// ruleFallback 是「对话轨模型判断为主、规则兜底」的兜底分支。
func (e *Engine) ruleFallback(sc *SessionCtx, text string) {
	active := e.activeRuns(sc)
	t := strings.TrimSpace(text)
	if len(active) > 0 && isProgressQuestion(t) {
		// 只记一条 route.decided —— 对话轨模型自己的文本回复就是答案。
		// 注意：这里绝不能调 applyRoute（它会回落到 chatReply → runChatTurnFor → 递归）。
		e.emit(protocol.LaneChat, "", protocol.EvRouteDecided, map[string]any{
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
	e.emit(protocol.LaneChat, "", protocol.EvRouteDecided, map[string]any{
		"disposition": string(protocol.DispNewRun), "runId": "", "reason": "兜底规则：可执行的新任务", "by": "rule-fallback",
	})
	if len(active) >= e.maxConcurrent() {
		// 超上限 → 排队
		sc.mu.Lock()
		sc.queue = append(sc.queue, text)
		sc.mu.Unlock()
		return
	}
	e.CreateRun(sc.ID, text, "", protocol.LaneTask)
}

func (e *Engine) maxConcurrent() int {
	if e.set != nil && e.set.MaxConcurrentRuns > 0 {
		return e.set.MaxConcurrentRuns
	}
	return 2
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
		msg, _ := e.handleRouteMessage(sessionID, call.Args)
		return tools.Result{OK: true, Content: msg}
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
