package engine

import (
	"encoding/json"
	"errors"
	"sort"
	"time"

	"polo-agent/internal/agent"
	"polo-agent/internal/protocol"
)

type chatCheckpoint struct {
	token, text, reason string
	routed              bool
	budget              agent.Budget
}

func (e *Engine) chatRecoveryChanged(sc *SessionCtx) {
	e.Emit(protocol.LaneChat, sc.ID, "chat:"+sc.ID, protocol.EvModelRecovery, map[string]any{"changed": true})
}

// ResolveChatRecovery consumes the one-shot token under the queue lock. A late
// click from an old card cannot repeat the request or skip a new interruption.
func (e *Engine) ResolveChatRecovery(sessionID, token string, resume bool) error {
	sc := e.sessionOf(sessionID)
	if sc == nil {
		return errors.New("会话已关闭")
	}
	sc.mu.Lock()
	cp := sc.chatCheckpoint
	if cp == nil || cp.token != token || sc.chatBusy || sc.chatCtx.Err() != nil {
		sc.mu.Unlock()
		return errors.New("这条对话已经处理")
	}
	sc.chatCheckpoint = nil
	if !resume {
		// Keep the next message from implicitly reissuing the skipped instruction.
		sc.chatHist = append(sc.chatHist, agent.Message{Role: "assistant", Content: "用户已跳过本轮后续操作。"})
	}
	sc.chatBusy = true
	sc.mu.Unlock()
	e.chatRecoveryChanged(sc)
	go func() {
		if resume {
			e.runChatTurnFor(sc, cp.text, cp)
		}
		e.drainChat(sc)
	}()
	return nil
}

// Recoveries returns only safe model checkpoints, not an arbitrary interrupted
// action whose tool outcome might be unknown after a crash.
func (e *Engine) Recoveries(sessionID string) []map[string]string {
	sc := e.sessionOf(sessionID)
	out := []map[string]string{}
	if sc == nil {
		return out
	}
	sc.mu.Lock()
	if cp := sc.chatCheckpoint; cp != nil && !sc.chatBusy {
		out = append(out, map[string]string{"runId": "chat:" + sc.ID, "token": cp.token, "goal": cp.text, "reason": cp.reason})
	}
	for _, rc := range sc.runs {
		rc.mu.Lock()
		if r := rc.Run; r.State == protocol.RunInterrupted && r.Error != "" {
			out = append(out, map[string]string{"runId": r.ID, "goal": r.Goal, "reason": r.Error})
		}
		rc.mu.Unlock()
	}
	sc.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i]["runId"] < out[j]["runId"] })
	return out
}

// Network interruptions persist the last completed tool response in the normal
// run transcript. A crash-interrupted run has no network error and stays inert.
func (e *Engine) restoreNetworkRuns(sc *SessionCtx) {
	rows, err := e.st.ListNetworkRuns(sc.ID)
	if err != nil {
		return
	}
	for _, row := range rows {
		r := &agent.Run{ID: row.ID, SessionID: sc.ID, ParentID: row.ParentID, Goal: row.Goal,
			Lane: protocol.Lane(row.Lane), Phase: protocol.Phase(row.Phase),
			State: protocol.RunInterrupted, Error: row.Error, Budget: agent.DefaultBudget()}
		if json.Unmarshal([]byte(row.TranscriptJS), &r.Transcript) != nil || len(r.Transcript) == 0 ||
			json.Unmarshal([]byte(row.BudgetJSON), &r.Budget) != nil {
			continue
		}
		last := r.Transcript[len(r.Transcript)-1]
		if last.Role != "user" && last.Role != "tool" {
			continue
		}
		r.CreatedAt, _ = time.Parse(time.RFC3339Nano, row.CreatedAt)
		r.UpdatedAt, _ = time.Parse(time.RFC3339Nano, row.UpdatedAt)
		sc.runs[r.ID] = &RunCtx{Run: r, subs: map[string]*SubCtx{}}
	}
}
