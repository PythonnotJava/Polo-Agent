package llm

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRecoverySchedule(t *testing.T) {
	c := NewClient(nil, nil)
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	var delays []int
	for i := range c.MaxRetry {
		delays = append(delays, int(c.retryDelay(i, io.EOF, now)/time.Second))
	}
	if !slices.Equal(delays, []int{5, 15, 30, 60, 120}) {
		t.Fatal(delays)
	}
	for _, value := range []string{"97", now.Add(97 * time.Second).Format(http.TimeFormat)} {
		if got := c.retryDelay(1, &HTTPError{Status: 429, RetryAfter: value}, now); got != 97*time.Second {
			t.Fatalf("Retry-After %v: %v", value, got)
		}
	}
}

func TestRecoveryOnlyTransient(t *testing.T) {
	for _, err := range []error{
		&HTTPError{Status: 401, Body: "timeout"}, &HTTPError{Status: 403}, &HTTPError{Status: 400},
		&HTTPError{Status: 404}, x509.UnknownAuthorityError{}, errors.New("invalid api key"), context.Canceled,
	} {
		fake := NewFake(FakeTurn{Err: err}, FakeTurn{Content: "should not retry"})
		c := NewClient(fake, nil)
		c.BaseDelay = 0
		_, got := c.Complete(context.Background(), Request{})
		var exhausted *RetriesExhausted
		if got == nil || errors.As(got, &exhausted) || len(fake.AllRequests()) != 1 {
			t.Fatalf("retried permanent error %v: %v", err, got)
		}
	}
	for _, status := range []int{408, 429, 502, 503, 504} {
		if !transient(&HTTPError{Status: status}) {
			t.Fatal(status)
		}
	}
}

func TestRecoveryExhaustion(t *testing.T) {
	fake := NewFake()
	fake.OnRequest = func(req Request) (*Response, error) {
		return nil, fmt.Errorf("https://example.invalid/?key=secret: %w", io.ErrUnexpectedEOF)
	}
	c := NewClient(fake, nil)
	c.BaseDelay = 0
	_, err := c.Complete(context.Background(), Request{})
	var exhausted *RetriesExhausted
	if !errors.As(err, &exhausted) || len(fake.AllRequests()) != 6 || exhausted.Attempts != 5 || strings.Contains(err.Error(), "secret") {
		t.Fatalf("calls=%d, err=%v", len(fake.AllRequests()), err)
	}
}

func TestRecoveryBackoffReleasesSlotAndCancels(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	fake := NewFake(FakeTurn{Err: io.ErrUnexpectedEOF})
	c := NewClient(fake, NewScheduler(1, 1))
	c.OnRetry = func(_ int, _ error, _ time.Duration) {
		release, err := c.Sched.Acquire(ctx, PrioRun)
		if err != nil {
			t.Fatal("backoff held the scheduler slot")
		}
		release()
		cancel()
	}
	_, err := c.Complete(ctx, Request{Purpose: "run"})
	if !errors.Is(err, ErrContextCanceled) || len(fake.AllRequests()) != 1 {
		t.Fatalf("cancelled retry: %v", err)
	}
}

func TestRecoveryRejectsIncompleteResponses(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			// Even valid JSON is unsafe if the body transfer reported an error.
			w.Header().Set("Content-Length", "900")
			fmt.Fprint(w, `{"choices":[{"message":{"content":"partial"}}]}`)
		case 2:
			fmt.Fprint(w, `{"choices":[{"message":{"tool_calls":[{"function":{"name":"bad","arguments":"{"}}]}}]}`)
		case 3:
			fmt.Fprint(w, `{"choices":[{"message":`)
		default:
			fmt.Fprint(w, `{"choices":[{"message":{"content":"done"}}]}`)
		}
	}))
	defer server.Close()
	c := NewClient(&OpenAIProvider{BaseURL: server.URL}, nil)
	c.BaseDelay = 0
	resp, err := c.Complete(context.Background(), Request{})
	if err != nil || resp.Content != "done" || calls.Load() != 4 {
		t.Fatalf("partial responses accepted: %v, %v; calls=%d", resp, err, calls.Load())
	}
}
