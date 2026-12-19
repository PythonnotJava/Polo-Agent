package engine

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"polo-agent/internal/llm"
	"polo-agent/internal/protocol"
)

// waitRunTerminal 等一个 Run 走到终态（复用 parallel_test 的写法）。
func waitRunTerminal(t *testing.T, rc *RunCtx, d time.Duration) protocol.RunState {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		rc.mu.Lock()
		st := rc.Run.State
		rc.mu.Unlock()
		if st == protocol.RunDone || st == protocol.RunError || st == protocol.RunCancelled {
			return st
		}
		time.Sleep(30 * time.Millisecond)
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return rc.Run.State
}

// 思考计时：每次 LLM 调用前后各发一个事件，done 里带 durationMs。
func TestThinkingEventsAroundLLMCall(t *testing.T) {
	e, _ := newTestEngine(t, map[string]string{"a.md": "hi"})
	fake := llm.NewFake(llm.Text("直接回答")...)
	e.llm.Provider = fake

	rc := e.CreateRun("sess-think", "简单问题", "", protocol.LaneTask)
	if st := waitRunTerminal(t, rc, 15*time.Second); st != protocol.RunDone {
		t.Fatalf("最终状态 = %v, want done", st)
	}

	started := e.eventsOfType(protocol.EvThinkingStarted)
	done := e.eventsOfType(protocol.EvThinkingDone)
	if len(started) == 0 || len(done) == 0 {
		t.Fatalf("应该发 thinking.started / thinking.done，实际 %d / %d", len(started), len(done))
	}
	if len(started) != len(done) {
		t.Fatalf("thinking 事件应成对：started=%d done=%d", len(started), len(done))
	}
	var p map[string]any
	if err := json.Unmarshal(done[0].Payload, &p); err != nil {
		t.Fatal(err)
	}
	if _, ok := p["durationMs"]; !ok {
		t.Fatalf("thinking.done 应该带 durationMs：%s", string(done[0].Payload))
	}
	if ok, _ := p["ok"].(bool); !ok {
		t.Fatalf("成功路径 ok 应为 true：%s", string(done[0].Payload))
	}
}

// 空回复不是「完成」：先催 3 次，救不回来才报错（借鉴 RemindAI V2.0 的 stall retry）。
func TestEmptyReplyStallRetryThenError(t *testing.T) {
	e, _ := newTestEngine(t, map[string]string{"a.md": "hi"})
	fake := llm.NewFake(
		llm.FakeTurn{Content: ""},
		llm.FakeTurn{Content: ""},
		llm.FakeTurn{Content: ""},
		llm.FakeTurn{Content: ""},
		llm.FakeTurn{Content: ""},
	)
	e.llm.Provider = fake

	rc := e.CreateRun("sess-stall", "随便做点什么", "", protocol.LaneTask)
	st := waitRunTerminal(t, rc, 20*time.Second)
	if st != protocol.RunError {
		t.Fatalf("空回复 5 次后应是 error，实际 %v", st)
	}

	rc.mu.Lock()
	errMsg := rc.Run.Error
	rc.mu.Unlock()
	if !strings.Contains(errMsg, "没有进展") {
		t.Fatalf("错误文案应说明没有进展：%q", errMsg)
	}

	// 催办提示应该出现在 transcript 里，且带 <stall_retry> 块
	rc.mu.Lock()
	tr := append([]interface{}{}, nil...)
	_ = tr
	transcript := rc.Run.Transcript
	rc.mu.Unlock()
	n := 0
	for _, m := range transcript {
		if m.Tag == "stall_retry" {
			n++
			if !strings.Contains(m.Content, "<stall_retry") {
				t.Fatalf("催办提示应是 <stall_retry> 块：%q", m.Content)
			}
		}
	}
	if n != 3 {
		t.Fatalf("应催办 3 次，实际 %d", n)
	}
	// steer 事件也该有 3 条（UI 能看见「催了一下」）
	steers := 0
	for _, ev := range e.eventsOfType(protocol.EvRunSteered) {
		var p map[string]any
		_ = json.Unmarshal(ev.Payload, &p)
		if p["kind"] == "stall_retry" {
			steers++
		}
	}
	if steers != 3 {
		t.Fatalf("run.steered(stall_retry) 应 3 条，实际 %d", steers)
	}
}

// 空回复后模型恢复正常 → 直接成功，不报错。
func TestEmptyReplyRecoversAfterNudge(t *testing.T) {
	e, _ := newTestEngine(t, map[string]string{"a.md": "hi"})
	fake := llm.NewFake(llm.FakeTurn{Content: ""})
	fake.Push(llm.Text("好了，我说人话")...)
	e.llm.Provider = fake

	rc := e.CreateRun("sess-stall-ok", "随便做点什么", "", protocol.LaneTask)
	if st := waitRunTerminal(t, rc, 20*time.Second); st != protocol.RunDone {
		rc.mu.Lock()
		msg := rc.Run.Error
		rc.mu.Unlock()
		t.Fatalf("催办后应恢复成功，实际 %v（err=%s）", st, msg)
	}
}
