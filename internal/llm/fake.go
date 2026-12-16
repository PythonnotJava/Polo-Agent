package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"
)

// FakeTurn 是脚本化的一轮补全返回。
type FakeTurn struct {
	Content   string
	ToolCalls []ToolCall
	Usage     Usage
	// Delay 在返回前等待（用于优先级/并发断言）。
	Delay time.Duration
	// Err 非空则返回该错误（测重试/失败路径）。
	Err error
	// Match 非空时，只有请求里包含该子串才消费这一轮（用于多轨并发脚本）。
	Match string
}

// FakeProvider 是脚本化的 provider：不联网，按脚本返回 assistant 消息。
type FakeProvider struct {
	mu       sync.Mutex
	turns    []FakeTurn
	queues   map[string][]FakeTurn // runID -> 该 Run 专属脚本（多轨并发测隔离用）
	Requests []Request
	// OnRequest 若非空，则每次请求先调它；返回 nil 表示回落到脚本。
	OnRequest func(req Request) (*Response, error)
	// Default 是脚本耗尽后的兜底回复（避免测试挂死）。
	Default *Response
	// gate 用于阻塞请求（测优先级/并发），key 是 purpose。
	gates map[string]chan struct{}
}

// NewFake 用给定脚本建一个 fake provider。
func NewFake(turns ...FakeTurn) *FakeProvider {
	return &FakeProvider{turns: turns, queues: map[string][]FakeTurn{}}
}

// PushFor 给某个 RunID（或 "chat:<sessionId>"）单独排一段脚本。
// 多轨并发测试靠它做隔离：不同 Run 各吃自己的脚本，互不抢。
func (f *FakeProvider) PushFor(runID string, turns ...FakeTurn) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.queues == nil {
		f.queues = map[string][]FakeTurn{}
	}
	f.queues[runID] = append(f.queues[runID], turns...)
}

// Name 实现 Provider。
func (f *FakeProvider) Name() string { return "fake" }

// Push 追加脚本轮次（并发安全）。
func (f *FakeProvider) Push(turns ...FakeTurn) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.turns = append(f.turns, turns...)
}

// Gate 为某个 purpose 装一道闸：该 purpose 的请求会阻塞到 gate 被关闭。
func (f *FakeProvider) Gate(purpose string) (release func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.gates == nil {
		f.gates = map[string]chan struct{}{}
	}
	ch := make(chan struct{})
	f.gates[purpose] = ch
	return func() {
		f.mu.Lock()
		if g := f.gates[purpose]; g == ch {
			close(g)
			delete(f.gates, purpose)
		}
		f.mu.Unlock()
	}
}

// RequestsOf 返回以某 purpose 发起过的请求（断言用）。
func (f *FakeProvider) RequestsOf(purpose string) []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Request
	for _, r := range f.Requests {
		if r.Purpose == purpose {
			out = append(out, r)
		}
	}
	return out
}

// AllRequests 返回全部请求的副本。
func (f *FakeProvider) AllRequests() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Request, len(f.Requests))
	copy(out, f.Requests)
	return out
}

// Text 是构造 fake 回复的小工具。
func Text(s string) []FakeTurn { return []FakeTurn{{Content: s}} }

// Tool 是构造「调用某工具」的 fake 轮次。
func Tool(name string, args map[string]any) FakeTurn {
	b, _ := json.Marshal(args)
	return FakeTurn{ToolCalls: []ToolCall{{ID: "call_" + name, Name: name, Args: b}}}
}

// Call 是构造带自定义 callId 的工具轮次。
func Call(id, name string, args map[string]any) FakeTurn {
	b, _ := json.Marshal(args)
	return FakeTurn{ToolCalls: []ToolCall{{ID: id, Name: name, Args: b}}}
}

// Complete 实现 Provider。
func (f *FakeProvider) Complete(ctx context.Context, req Request) (*Response, error) {
	f.mu.Lock()
	f.Requests = append(f.Requests, cloneRequest(req))
	gate := f.gates[req.Purpose]
	hook := f.OnRequest
	f.mu.Unlock()

	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ErrContextCanceled
		}
	}
	if hook != nil {
		if r, err := hook(req); err != nil {
			return nil, err
		} else if r != nil {
			return r, nil
		}
	}

	// 先看该 Run 的专属队列（多轨并发隔离）；没有就等一小会儿（测试常在 CreateRun 之后才排脚本）
	if req.RunID != "" {
		if t, ok, popped := f.popFor(req.RunID); popped {
			if t.Delay > 0 {
				if err := sleepCtx(ctx, t.Delay); err != nil {
					return nil, err
				}
			}
			if t.Err != nil {
				return nil, t.Err
			}
			return &Response{Content: t.Content, ToolCalls: t.ToolCalls, FinishReason: finishOf(t), Usage: t.Usage}, nil
		} else if ok {
			return &Response{Content: "（fake 脚本耗尽）", FinishReason: "stop"}, nil
		}
	}

	f.mu.Lock()
	idx := -1
	for i, t := range f.turns {
		if t.Match == "" || contains(req, t.Match) {
			idx = i
			break
		}
	}
	var turn FakeTurn
	if idx >= 0 {
		turn = f.turns[idx]
		f.turns = append(f.turns[:idx], f.turns[idx+1:]...)
	} else if f.Default != nil {
		f.mu.Unlock()
		return cloneResponse(f.Default), nil
	} else {
		f.mu.Unlock()
		return &Response{Content: "（fake provider 脚本已耗尽）", FinishReason: "stop"}, nil
	}
	f.mu.Unlock()

	if turn.Delay > 0 {
		select {
		case <-time.After(turn.Delay):
		case <-ctx.Done():
			return nil, ErrContextCanceled
		}
	}
	if turn.Err != nil {
		return nil, turn.Err
	}
	return &Response{
		Content:      turn.Content,
		ToolCalls:    turn.ToolCalls,
		FinishReason: finishOf(turn),
		Usage:        turn.Usage,
	}, nil
}

func finishOf(t FakeTurn) string {
	if len(t.ToolCalls) > 0 {
		return "tool_calls"
	}
	return "stop"
}

func contains(req Request, sub string) bool {
	for _, m := range req.Messages {
		if jsonContains(m.Content, sub) {
			return true
		}
		for _, tc := range m.ToolCalls {
			if jsonContains(string(tc.Args), sub) {
				return true
			}
		}
	}
	return jsonContains(req.System, sub)
}

func jsonContains(s, sub string) bool {
	if sub == "" {
		return true
	}
	return len(s) >= len(sub) && (indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func cloneRequest(r Request) Request {
	out := r
	out.Messages = make([]Message, len(r.Messages))
	copy(out.Messages, r.Messages)
	out.Tools = make([]ToolDef, len(r.Tools))
	copy(out.Tools, r.Tools)
	return out
}

func cloneResponse(r *Response) *Response {
	out := *r
	out.ToolCalls = make([]ToolCall, len(r.ToolCalls))
	copy(out.ToolCalls, r.ToolCalls)
	return &out
}

// Stream 实现 Provider：把 Complete 的结果包装成流式（测试只用非流式语义）。
func (f *FakeProvider) Stream(ctx context.Context, req Request) (<-chan StreamChunk, error) {
	resp, err := f.Complete(ctx, req)
	if err != nil {
		return nil, err
	}
	ch := make(chan StreamChunk, 4)
	go func() {
		defer close(ch)
		if resp.Content != "" {
			ch <- StreamChunk{DeltaText: resp.Content}
		}
		ch <- StreamChunk{Final: resp}
	}()
	return ch, nil
}

// ErrFake 生成一个 fake 错误（便于脚本里断言失败路径）。
func ErrFake(msg string) error { return fmt.Errorf("fake: %s", msg) }

// popFor 检查某 runID 是否有专属脚本。返回值: (turn, hasQueue, popped)
func (f *FakeProvider) popFor(runID string) (FakeTurn, bool, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	q, ok := f.queues[runID]
	if !ok {
		return FakeTurn{}, false, false
	}
	if len(q) == 0 {
		return FakeTurn{}, true, false
	}
	t := q[0]
	f.queues[runID] = q[1:]
	return t, true, true
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ErrContextCanceled
	}
}

// QueueReport 返回各 runID 队列长度（诊断用）。
func (f *FakeProvider) QueueReport() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := "queues:"
	for k, v := range f.queues {
		out += " " + k + "=" + itoa(len(v))
	}
	out += " global=" + itoa(len(f.turns))
	return out
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}
