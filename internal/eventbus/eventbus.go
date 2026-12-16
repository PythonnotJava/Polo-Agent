// Package eventbus 负责事件分发：每 session 单调递增的 seq、订阅、重放。
// 跨轨唯一的两条通信路径之一（另一条是 Run.Inbox）。
package eventbus

import (
	"encoding/json"
	"sync"
	"time"

	"polo-agent/internal/protocol"
	"polo-agent/internal/store"
)

// Bus 是事件总线。seq 由 store.events 的自增主键提供（落库即分配），保证重启后仍单调。
type Bus struct {
	mu   sync.RWMutex
	subs map[string]map[chan protocol.EventEnvelope]struct{} // sessionID -> subs
	all  map[chan protocol.EventEnvelope]struct{}             // 全量订阅（headless --json 用）
	st   *store.Store
	seq  map[string]int64 // sessionID -> 已分配的最大 seq
}

// New 建一个总线。st 可以为 nil（纯内存，测试用）。
func New(st *store.Store) *Bus {
	b := &Bus{
		subs: map[string]map[chan protocol.EventEnvelope]struct{}{},
		all:  map[chan protocol.EventEnvelope]struct{}{},
		st:   st,
		seq:  map[string]int64{},
	}
	if st != nil {
		if rows, err := st.ListEventsAfter("", 0, 0); err == nil {
			_ = rows
		}
	}
	return b
}

// Subscribe 订阅某 session 的事件（带缓冲）；返回 channel 与取消函数。
func (b *Bus) Subscribe(sessionID string) (chan protocol.EventEnvelope, func()) {
	ch := make(chan protocol.EventEnvelope, 512)
	b.mu.Lock()
	if b.subs[sessionID] == nil {
		b.subs[sessionID] = map[chan protocol.EventEnvelope]struct{}{}
	}
	b.subs[sessionID][ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		if m := b.subs[sessionID]; m != nil {
			delete(m, ch)
			if len(m) == 0 {
				delete(b.subs, sessionID)
			}
		}
		b.mu.Unlock()
	}
}

// SubscribeAll 订阅所有 session 的事件。
func (b *Bus) SubscribeAll() (chan protocol.EventEnvelope, func()) {
	ch := make(chan protocol.EventEnvelope, 1024)
	b.mu.Lock()
	b.all[ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		delete(b.all, ch)
		b.mu.Unlock()
	}
}

// Publish 落库并分发一条事件，返回带 seq 的信封。
func (b *Bus) Publish(ev protocol.EventEnvelope) protocol.EventEnvelope {
	if ev.TS == "" {
		ev.TS = time.Now().UTC().Format(time.RFC3339Nano)
	}
	payload := string(ev.Payload)
	if payload == "" {
		payload = "{}"
	}

	b.mu.Lock()
	// 分配 seq：优先用 store 的自增主键；没有 store 时用内存计数。
	if b.st != nil {
		if seq, err := b.st.AppendEvent(store.EventRow{
			SessionID: ev.SessionID, TS: ev.TS, Lane: string(ev.Lane),
			RunID: ev.RunID, Type: string(ev.Type), Payload: payload,
		}); err == nil {
			ev.Seq = seq
			if seq > b.seq[ev.SessionID] {
				b.seq[ev.SessionID] = seq
			}
		} else {
			b.seq[ev.SessionID]++
			ev.Seq = b.seq[ev.SessionID]
		}
	} else {
		b.seq[ev.SessionID]++
		ev.Seq = b.seq[ev.SessionID]
	}
	// 复制一份 payload，避免调用方复用缓冲区。
	ev.Payload = json.RawMessage(payload)

	subs := make([]chan protocol.EventEnvelope, 0, len(b.subs[ev.SessionID]))
	for ch := range b.subs[ev.SessionID] {
		subs = append(subs, ch)
	}
	alls := make([]chan protocol.EventEnvelope, 0, len(b.all))
	for ch := range b.all {
		alls = append(alls, ch)
	}
	b.mu.Unlock()

	for _, ch := range subs {
		select {
		case ch <- ev:
		default: // 订阅者太慢，丢实时流（可经 Replay 补齐）
		}
	}
	for _, ch := range alls {
		select {
		case ch <- ev:
		default:
		}
	}
	return ev
}

// Replay 从 store 重放 seq > afterSeq 的事件（断线重连补齐）。
func (b *Bus) Replay(sessionID string, afterSeq int64) []protocol.EventEnvelope {
	if b.st == nil {
		return nil
	}
	rows, err := b.st.ListEventsAfter(sessionID, afterSeq, 2000)
	if err != nil {
		return nil
	}
	out := make([]protocol.EventEnvelope, 0, len(rows))
	for _, r := range rows {
		out = append(out, protocol.EventEnvelope{
			Seq: r.Seq, TS: r.TS, SessionID: r.SessionID,
			Lane: protocol.Lane(r.Lane), RunID: r.RunID,
			Type: protocol.EventType(r.Type), Payload: json.RawMessage(r.Payload),
		})
	}
	return out
}

// Close 关闭所有订阅。
func (b *Bus) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for sid := range b.subs {
		for ch := range b.subs[sid] {
			close(ch)
		}
		delete(b.subs, sid)
	}
	for ch := range b.all {
		close(ch)
	}
	b.all = map[chan protocol.EventEnvelope]struct{}{}
}
