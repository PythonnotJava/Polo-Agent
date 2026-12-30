package agent

import (
	"context"
	"time"

	"polo-agent/internal/llm"
	"polo-agent/internal/protocol"
)

// The engine shares one client across sessions. Keep the retry observer local
// to this request and never restart the tool loop to retry a model call.
func (e *Engine) complete(ctx context.Context, req llm.Request, clock *RunClock) (*llm.Response, error) {
	client := *e.Client
	observe := client.OnRetry
	client.OnRetry = func(attempt int, err error, delay time.Duration) {
		if observe != nil {
			observe(attempt, err, delay)
		}
		if _, downgrade := err.(*llm.ErrMaxTokensRejected); downgrade {
			return
		}
		// The chat budget is only 60 seconds. Backoff must not consume it.
		clock.Start = clock.Start.Add(delay)
		e.RT.Emit(laneOf(e.Spec.Role), e.RunID, protocol.EvModelRecovery, map[string]any{
			"attempt": attempt, "maxRetry": client.MaxRetry,
			"retryAt": time.Now().Add(delay).UnixMilli(),
		})
	}
	return client.Complete(ctx, req)
}
