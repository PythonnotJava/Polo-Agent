package llm

import (
	"context"
	"errors"
	"time"
)

// Client 是 Provider 的包装：优先级调度 + 瞬态故障重连 + max_tokens 降档。
type Client struct {
	Provider  Provider
	Sched     *Scheduler
	MaxRetry  int
	BaseDelay time.Duration
	// OnRetry 非空时每次重试前回调（日志/事件）。
	OnRetry func(attempt int, err error, nextDelay time.Duration)
}

// NewClient 建一个带调度与重试的客户端。
func NewClient(p Provider, s *Scheduler) *Client {
	return &Client{Provider: p, Sched: s, MaxRetry: 5, BaseDelay: 5 * time.Second}
}

// 每次请求单独占调度位，等待重连期间允许其他任务通过。
func (c *Client) attempt(ctx context.Context, req Request) (*Response, error) {
	prio := PriorityFor(req.Purpose)
	release := func() {}
	if c.Sched != nil {
		r, err := c.Sched.Acquire(ctx, prio)
		if err != nil {
			return nil, err
		}
		release = r
	}
	defer release()
	return c.Provider.Complete(ctx, req)
}

func (c *Client) Complete(ctx context.Context, req Request) (*Response, error) {
	attempt := 0
	maxTokens := req.MaxTokens
	for {
		if ctx.Err() != nil {
			return nil, ErrContextCanceled
		}
		r2 := req
		r2.MaxTokens = maxTokens
		resp, err := c.attempt(ctx, r2)
		if ctx.Err() != nil || errors.Is(err, ErrContextCanceled) || errors.Is(err, context.Canceled) {
			return nil, ErrContextCanceled
		}
		if err == nil {
			err = checkCompleteResponse(resp)
		}
		if err == nil {
			return resp, nil
		}
		// max_tokens 被拒 → 降档重试（不消耗重试次数）
		var mtErr *ErrMaxTokensRejected
		if errors.As(err, &mtErr) && maxTokens > 256 {
			next := maxTokens / 2
			if next < 256 {
				next = 256
			}
			if c.OnRetry != nil {
				c.OnRetry(attempt, err, 0)
			}
			maxTokens = next
			continue
		}
		if !transient(err) {
			return nil, err
		}
		if attempt >= c.MaxRetry {
			return nil, &RetriesExhausted{Attempts: attempt, Err: err}
		}
		delay := c.retryDelay(attempt, err, time.Now())
		attempt++
		if c.OnRetry != nil {
			c.OnRetry(attempt, err, delay)
		}
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, ErrContextCanceled
		}
	}
}

// Stream 走同一条调度/重试路径，但返回流。
func (c *Client) Stream(ctx context.Context, req Request) (<-chan StreamChunk, error) {
	resp, err := c.Complete(ctx, req)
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
