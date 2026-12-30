// Package llm 定义 provider 抽象与优先级信号量。
// 三个适配：openai.go / anthropic.go / fake.go（脚本化，用于确定性测试，不联网）。
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Role 是消息角色。
type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// Message 是 LLM 请求/响应里的消息。
type Message struct {
	Continuation *Continuation `json:"-"`
	Role         Role          `json:"role"`
	Content      string        `json:"content"`
	// ToolCalls 是 assistant 发出的工具调用（非空时 Content 可为空）。
	ToolCalls []ToolCall `json:"toolCalls,omitempty"`
	// ToolCallID 是 Role=tool 时对应的调用 id。
	ToolCallID string `json:"toolCallId,omitempty"`
	// Name 是 Role=tool 时的工具名（部分协议需要）。
	Name string `json:"name,omitempty"`
}

// ToolCall 是一次工具调用（id + 名称 + 原始 JSON 参数）。
type ToolCall struct {
	ID   string          `json:"id"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

// ToolDef 是给模型看的工具定义。
type ToolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// Request 是一次补全请求。
type Request struct {
	Model       string    `json:"model"`
	System      string    `json:"system,omitempty"`
	Messages    []Message `json:"messages"`
	Tools       []ToolDef `json:"tools,omitempty"`
	MaxTokens   int       `json:"maxTokens,omitempty"`
	Temperature float64   `json:"temperature,omitempty"`
	// Purpose 用于优先级与日志（"chat" / "run" / "sub"）。
	Purpose string `json:"purpose,omitempty"`
	// RunID 与 SessionID 只用于日志与优先级归类。
	RunID     string `json:"runId,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
}

// Response 是一次补全的（非流式）结果。
type Response struct {
	Continuation *Continuation `json:"-"`
	Content      string
	ToolCalls    []ToolCall
	FinishReason string
	Usage        Usage
}

// Usage 是 token 用量。
type Usage struct {
	CacheHitTokens   int `json:"cacheHitTokens,omitempty"`
	CacheMissTokens  int `json:"cacheMissTokens,omitempty"`
	PromptTokens     int `json:"promptTokens"`
	CompletionTokens int `json:"completionTokens"`
	TotalTokens      int `json:"totalTokens"`
}

// StreamChunk 是流式增量。
type StreamChunk struct {
	DeltaText  string
	DeltaThink string
	ToolCall   *ToolCall // 一个完整的工具调用（在流结束时给出）
	Final      *Response // 结束时给出完整结果
}

// Provider 是模型适配器。
type Provider interface {
	// Name 用于日志与错误信息。
	Name() string
	// Complete 做一次非流式补全（简化实现；流式通过 Stream 提供）。
	Complete(ctx context.Context, req Request) (*Response, error)
	// Stream 做一次流式补全；实现必须最终在 Final 给出完整 Response。
	Stream(ctx context.Context, req Request) (<-chan StreamChunk, error)
}

// ErrContextCanceled 是 ctx 取消的统一错误。
var ErrContextCanceled = errors.New("llm: 请求被取消")

// ErrMaxTokensRejected 表示 max_tokens 被服务端拒绝（应降档重试）。
type ErrMaxTokensRejected struct {
	Limit int
	Msg   string
}

func (e *ErrMaxTokensRejected) Error() string {
	return fmt.Sprintf("llm: max_tokens=%d 被拒绝: %s", e.Limit, e.Msg)
}

// IsMaxTokensRejected 判断错误是否为 max_tokens 被拒（需要降档重试）。
func IsMaxTokensRejected(err error) bool {
	var e *ErrMaxTokensRejected
	if errors.As(err, &e) {
		return true
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "max_tokens") && (strings.Contains(s, "too large") ||
		strings.Contains(s, "exceed") || strings.Contains(s, "maximum") || strings.Contains(s, "invalid"))
}

// HTTPError 是一次 HTTP 调用失败（含状态码与体，便于重试判断）。
type HTTPError struct {
	Status     int
	Body       string
	RetryAfter string
}

func (e *HTTPError) Error() string {
	b := e.Body
	if len(b) > 500 {
		b = b[:500]
	}
	return fmt.Sprintf("llm: HTTP %d: %s", e.Status, b)
}

// Retryable 判断是否值得退避重试。
func (e *HTTPError) Retryable() bool {
	return e.Status == 429 || e.Status == 408 || e.Status == 502 || e.Status == 503 || e.Status == 504
}
