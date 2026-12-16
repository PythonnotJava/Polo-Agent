package llm

import (
	"context"
	"errors"
	"time"
)

// Client 是 Provider 的包装：优先级调度 + 指数退避重试 + max_tokens 降档。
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
	return &Client{Provider: p, Sched: s, MaxRetry: 3, BaseDelay: 400 * time.Millisecond}
}

// Complete 做一次补全：先拿优先级槽，再重试。
func (c *Client) Complete(ctx context.Context, req Request) (*Response, error) {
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

	attempt := 0
	maxTokens := req.MaxTokens
	for {
		r2 := req
		r2.MaxTokens = maxTokens
		resp, err := c.Provider.Complete(ctx, r2)
		if err == nil {
			return resp, nil
		}
		if ctx.Err() != nil || errors.Is(err, ErrContextCanceled) {
			return nil, ErrContextCanceled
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
		// 是否值得重试
		retryable := true
		var he *HTTPError
		if errors.As(err, &he) {
			retryable = he.Retryable()
		}
		if !retryable || attempt >= c.MaxRetry {
			return nil, err
		}
		delay := c.BaseDelay << attempt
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
