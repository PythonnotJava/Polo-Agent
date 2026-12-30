package engine

import (
	"io"
	"strings"
	"testing"
	"time"

	"polo-agent/internal/llm"
	"polo-agent/internal/protocol"
)

func TestChatRecoveryPreservesRoutingAndQueue(t *testing.T) {
	e, _ := newTestEngine(t, nil)
	sc := e.EnsureSession("chat-recovery")
	fake := llm.NewFake(
		llm.Tool("route_message", map[string]any{"disposition": "queue"}),
		llm.FakeTurn{Err: io.ErrUnexpectedEOF}, llm.FakeTurn{Err: io.ErrUnexpectedEOF},
		llm.FakeTurn{Content: "已排队"}, llm.FakeTurn{Content: "你好"},
	)
	e.SetProvider(fake)
	e.llm.MaxRetry = 1
	e.llm.BaseDelay = 0
	e.SendMessage(sc.ID, "稍后整理项目结构")
	cards := e.Recoveries(sc.ID)
	if len(cards) != 1 || len(sc.queue) != 1 || len(fake.AllRequests()) != 3 {
		t.Fatalf("missing recovery card or repeated route: %+v", cards)
	}
	e.SendMessage(sc.ID, "hi")
	if len(fake.AllRequests()) != 3 {
		t.Fatal("follow-up overtook interrupted message")
	}
	token := cards[0]["token"]
	if err := e.ResolveChatRecovery(sc.ID, token, true); err != nil {
		t.Fatal(err)
	}
	if err := e.ResolveChatRecovery(sc.ID, token, true); err == nil {
		t.Fatal("reused stale token")
	}
	waitChatCondition(t, func() bool { sc.mu.Lock(); defer sc.mu.Unlock(); return !sc.chatBusy })
	requests := fake.AllRequests()
	if len(requests) != 5 || len(sc.queue) != 1 || len(e.Recoveries(sc.ID)) != 0 || len(e.RunsOf(sc.ID)) != 0 {
		t.Fatalf("calls=%d queue=%v cards=%v", len(requests), sc.queue, e.Recoveries(sc.ID))
	}
	msgs := requests[3].Messages
	if len(msgs) != 3 || msgs[2].Role != "tool" || msgs[2].Name != "route_message" {
		t.Fatalf("lost checkpoint: %+v", msgs)
	}
}

func TestChatRecoverySkipDoesNotRunFallback(t *testing.T) {
	e, _ := newTestEngine(t, nil)
	sc := e.EnsureSession("skip")
	fake := llm.NewFake(llm.FakeTurn{Err: io.EOF}, llm.FakeTurn{Content: "你好"})
	e.SetProvider(fake)
	e.llm.MaxRetry = 0
	e.SendMessage(sc.ID, "请修改项目配置")
	cards := e.Recoveries(sc.ID)
	if len(cards) != 1 || len(e.RunsOf(sc.ID)) != 0 {
		t.Fatal("network failure started a task")
	}
	e.SendMessage(sc.ID, "hi")
	if err := e.ResolveChatRecovery(sc.ID, cards[0]["token"], false); err != nil {
		t.Fatal(err)
	}
	waitChatCondition(t, func() bool { sc.mu.Lock(); defer sc.mu.Unlock(); return !sc.chatBusy })
	if len(e.RunsOf(sc.ID)) != 0 || len(fake.AllRequests()) != 2 {
		t.Fatal("skip retried or launched interrupted task")
	}
}

func waitForInterruption(t *testing.T, e *Engine, sid string) {
	t.Helper()
	waitChatCondition(t, func() bool {
		for _, ev := range e.bus.Replay(sid, 0) {
			if ev.Type == protocol.EvRunState && strings.Contains(string(ev.Payload), `"state":"interrupted"`) {
				return true
			}
		}
		return false
	})
}

func TestTaskRecoveryKeepsSelfCheck(t *testing.T) {
	e, _ := newTestEngine(t, map[string]string{"alpha.txt": "example-content"})
	fake := llm.NewFake(
		llm.Tool("self_check", map[string]any{"kind": "solve"}),
		llm.FakeTurn{Err: io.EOF},
		llm.Tool("fs_read", map[string]any{"path": "alpha.txt"}),
		llm.FakeTurn{Content: "已完成"},
	)
	e.SetProvider(fake)
	e.llm.MaxRetry = 0
	rc := e.CreateRun("check", "查看文件", "", protocol.LaneTask)
	waitForInterruption(t, e, "check")
	if err := e.ResumeRun(rc.Run.ID); err != nil {
		t.Fatal(err)
	}
	if st := waitRunTerminal(t, rc, 5*time.Second); st != protocol.RunDone {
		t.Fatal(st)
	}
	requests := fake.AllRequests()
	if len(requests) != 4 {
		t.Fatal(len(requests))
	}
	msgs := requests[3].Messages
	if len(msgs) != 5 || !strings.Contains(msgs[4].Content, "example-content") {
		t.Fatalf("resumed engine lost self check: %+v", msgs)
	}
}

func TestTaskRecoveryResumesAfterToolOnce(t *testing.T) {
	e, _ := newTestEngine(t, nil)
	sid := "run-recovery"
	fake := llm.NewFake(
		llm.Tool("run_list", map[string]any{}),
		llm.FakeTurn{Err: io.ErrUnexpectedEOF}, llm.FakeTurn{Err: io.ErrUnexpectedEOF},
		llm.FakeTurn{Content: "已完成"},
	)
	e.SetProvider(fake)
	e.llm.MaxRetry = 1
	e.llm.BaseDelay = 0
	rc := e.CreateRun(sid, "列出任务", "", protocol.LaneTask)
	waitForInterruption(t, e, sid)
	e.startRun(rc) // simulate a stale scheduler snapshot
	cards := e.Recoveries(sid)
	if len(cards) != 1 || cards[0]["runId"] != rc.Run.ID {
		t.Fatal(cards)
	}
	snapshot := &SessionCtx{ID: sid, runs: map[string]*RunCtx{}}
	e.restoreNetworkRuns(snapshot)
	restored := snapshot.runs[rc.Run.ID]
	if restored == nil || len(restored.Run.Transcript) != 3 || restored.Run.Transcript[2].Role != "tool" {
		t.Fatal("persisted run lost completed tool result")
	}
	if err := e.ResumeRun(rc.Run.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.ResumeRun(rc.Run.ID); err == nil {
		t.Fatal("double resume accepted")
	}
	if st := waitRunTerminal(t, rc, 5*time.Second); st != protocol.RunDone {
		t.Fatalf("state=%v", st)
	}
	requests := fake.AllRequests()
	if len(requests) != 4 || len(e.Recoveries(sid)) != 0 {
		t.Fatalf("requests=%d, cards=%v", len(requests), e.Recoveries(sid))
	}
	msgs := requests[3].Messages
	if len(msgs) != 3 || msgs[2].Role != "tool" || msgs[2].Name != "run_list" {
		t.Fatalf("lost checkpoint: %+v", msgs)
	}
	var tools, retries int
	for _, ev := range e.bus.Replay(sid, 0) {
		switch ev.Type {
		case protocol.EvToolCall:
			tools++
		case protocol.EvModelRecovery:
			retries++
		}
	}
	if tools != 1 || retries != 1 {
		t.Fatalf("tools=%d, retries=%d", tools, retries)
	}
}
