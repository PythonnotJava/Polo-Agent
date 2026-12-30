package llm

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// RetriesExhausted marks a safe checkpoint before any tool in the failed response ran.
type RetriesExhausted struct {
	Attempts int
	Err      error
}

func (e *RetriesExhausted) Unwrap() error { return e.Err }

func (e *RetriesExhausted) Error() string {
	// A transport error may include a provider URL with a key in its query string.
	reason := "模型连接中断"
	var status *HTTPError
	if errors.As(e.Err, &status) {
		reason = fmt.Sprintf("模型服务暂不可用 (HTTP %d)", status.Status)
	}
	return fmt.Sprintf("%s，重试 %d 次仍未成功", reason, e.Attempts)
}

// A provider can send a syntactically complete envelope containing a cut-off
// JSON arguments string. Reject the whole batch before a sibling can run.
func checkCompleteResponse(resp *Response) error {
	if resp == nil {
		return io.ErrUnexpectedEOF
	}
	for _, call := range resp.ToolCalls {
		if len(call.Args) == 0 || json.Valid(call.Args) {
			continue
		}
		var raw json.RawMessage
		if err := json.Unmarshal(call.Args, &raw); err != nil && truncatedJSON(err) {
			return io.ErrUnexpectedEOF
		}
	}
	return nil
}

func truncatedJSON(err error) bool {
	var syntax *json.SyntaxError
	return errors.As(err, &syntax) && strings.Contains(syntax.Error(), "unexpected end of JSON input")
}

func transient(err error) bool {
	var status *HTTPError
	if errors.As(err, &status) {
		return status.Retryable()
	}
	var tlsErr *tls.CertificateVerificationError
	var issuer x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	if errors.As(err, &tlsErr) || errors.As(err, &issuer) || errors.As(err, &hostname) || errors.As(err, &invalid) {
		return false
	}
	var op *net.OpError
	var dns *net.DNSError
	var network net.Error
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) ||
		errors.Is(err, context.DeadlineExceeded) || errors.As(err, &op) || errors.As(err, &dns) ||
		(errors.As(err, &network) && network.Timeout()) {
		return true
	}
	if truncatedJSON(err) {
		return true
	}
	// net/http can report HTTP/2 disconnects and Windows socket errors as plain text.
	msg := strings.ToLower(err.Error())
	for _, fragment := range []string{"unexpected eof", "connection reset", "connection refused", "connection closed", "connection aborted", "server closed idle connection", "broken pipe", "socket hang up", "stream error:", "network is unreachable", "timed out", "i/o timeout"} {
		if strings.Contains(msg, fragment) {
			return true
		}
	}
	return false
}

func (c *Client) retryDelay(attempt int, err error, now time.Time) time.Duration {
	steps := [...]int{1, 3, 6, 12, 24}
	delay := c.BaseDelay * time.Duration(steps[min(attempt, len(steps)-1)])
	var status *HTTPError
	if errors.As(err, &status) {
		value := strings.TrimSpace(status.RetryAfter)
		if seconds, parseErr := strconv.ParseUint(value, 10, 32); parseErr == nil {
			delay = max(delay, time.Duration(seconds)*time.Second)
		} else if date, parseErr := http.ParseTime(value); parseErr == nil {
			delay = max(delay, date.Sub(now))
		}
	}
	return delay
}
