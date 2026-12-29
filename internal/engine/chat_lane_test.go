package engine

import (
	"slices"
	"testing"
	"time"

	"polo-agent/internal/llm"
	"polo-agent/internal/protocol"
)

func waitChatCondition(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("等待对话轨超时")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestChatFollowupsKeepOrderAndQueuedGoal(t *testing.T) {
	e, _ := newTestEngine(t, nil)
	sc := e.EnsureSession("a")
	fake := llm.NewFake(
		llm.Tool("route_message", map[string]any{"disposition": "queue", "content": "模型复述"}),
		llm.FakeTurn{Content: "已排队"},
		llm.FakeTurn{Content: "你好"},
		llm.FakeTurn{Content: "不客气"},
	)
	release := fake.Gate("chat")
	defer release()
	e.SetProvider(fake)

	const original = "稍后整理一下工作区"
	e.SendMessageAsync(sc.ID, original)
	waitChatCondition(t, func() bool { return len(fake.RequestsOf("chat")) == 1 })
	e.SendMessageAsync(sc.ID, "hi")
	e.SendMessageAsync(sc.ID, "谢谢")
	sc.mu.Lock()
	pending := slices.Clone(sc.pendingChat)
	sc.mu.Unlock()
	if !slices.Equal(pending, []string{"hi", "谢谢"}) {
		t.Fatalf("第一轮返回前待发消息 = %q", pending)
	}
	release()
	waitChatCondition(t, func() bool {
		sc.mu.Lock()
		defer sc.mu.Unlock()
		return !sc.chatBusy
	})

	if !slices.Equal(sc.queue, []string{original}) {
		t.Fatalf("待办 = %q，期望只保留第一轮用户原文", sc.queue)
	}
	var users []string
	for _, msg := range sc.chatHist {
		if msg.Role == "user" {
			users = append(users, msg.Content)
		}
	}
	if !slices.Equal(users, []string{original, "hi", "谢谢"}) {
		t.Fatalf("对话历史中的用户消息 = %q", users)
	}
	if len(e.RunsOf(sc.ID)) != 0 {
		t.Fatal("模型已排队，兜底规则不应再创建任务")
	}
}

func TestChatRoutesFollowOriginSession(t *testing.T) {
	e, _ := newTestEngine(t, nil)
	e.EnsureSession("a")
	e.EnsureSession("b")
	e.SetCurrentSession("b")
	fake := llm.NewFake(
		llm.Tool("route_message", map[string]any{"disposition": "chat"}),
		llm.FakeTurn{Content: "回答"},
	)
	e.SetProvider(fake)
	e.SendMessage("a", "解释一下这段话")
	if err := e.RouteOverride("a", "queue", "", "稍后再做"); err != nil {
		t.Fatal(err)
	}
	requests := fake.AllRequests()
	if len(requests) != 2 || len(e.RunsOf("a")) != 0 {
		t.Fatalf("模型已决定直接回答，请求次数 = %d，任务数 = %d", len(requests), len(e.RunsOf("a")))
	}
	for _, req := range requests {
		if req.SessionID != "a" {
			t.Fatalf("模型请求记到了会话 %q", req.SessionID)
		}
	}
	count := map[protocol.EventType]int{}
	for _, ev := range e.bus.Replay("a", 0) {
		count[ev.Type]++
	}
	if count[protocol.EvRouteDecided] != 1 || count[protocol.EvRouteOverridden] != 1 || count[protocol.EvMessageCompleted] < 2 {
		t.Fatalf("原会话事件不完整：%v", count)
	}
	if events := e.bus.Replay("b", 0); len(events) != 0 {
		t.Fatalf("其他会话收到了 %d 条事件", len(events))
	}
}

func TestChatDeleteCancelsPendingMessages(t *testing.T) {
	e, _ := newTestEngine(t, nil)
	sc := e.EnsureSession("drop")
	fake := llm.NewFake(llm.Text("结束")...)
	release := fake.Gate("chat")
	defer release()
	e.SetProvider(fake)
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.SendMessage(sc.ID, "请整理工作区")
	}()
	waitChatCondition(t, func() bool { return len(fake.RequestsOf("chat")) == 1 })
	e.SendMessageAsync(sc.ID, "接着统计文件数")
	if err := e.DeleteSession(sc.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("删除会话后没有结束模型请求")
	}
	if events := e.bus.Replay(sc.ID, 0); len(events) != 0 {
		t.Fatalf("已删除的会话仍收到 %d 个事件", len(events))
	}
	if e.sessionOf(sc.ID) != nil || len(fake.AllRequests()) != 1 {
		t.Fatal("删除会话后不应再执行待发消息或兜底任务")
	}
}
