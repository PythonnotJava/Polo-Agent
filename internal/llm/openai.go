package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"polo-agent/internal/httpclient"
)

// OpenAIProvider 适配 OpenAI 兼容的 Chat Completions（流式 + 工具调用）。
type OpenAIProvider struct {
	BaseURL string // 如 https://api.openai.com/v1
	APIKey  string
	Model   string
	HTTP    *http.Client
}

// Name 实现 Provider。
func (p *OpenAIProvider) Name() string { return "openai" }

func (p *OpenAIProvider) client() *http.Client {
	if p.HTTP != nil {
		return p.HTTP
	}
	return &http.Client{Timeout: 5 * time.Minute}
}

func (p *OpenAIProvider) url() string {
	u := strings.TrimRight(p.BaseURL, "/")
	if u == "" {
		u = "https://api.openai.com/v1"
	}
	if !strings.HasSuffix(u, "/chat/completions") {
		u += "/chat/completions"
	}
	return u
}

type oaRequest struct {
	StreamOptions *oaStreamOptions `json:"stream_options,omitempty"`
	Model         string           `json:"model"`
	Messages      []oaMessage      `json:"messages"`
	Tools         []oaTool         `json:"tools,omitempty"`
	MaxTokens     int              `json:"max_tokens,omitempty"`
	Temperature   float64          `json:"temperature,omitempty"`
	Stream        bool             `json:"stream"`
}

type oaStreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type oaMessage struct {
	ReasoningContent string       `json:"reasoning_content,omitempty"`
	Role             string       `json:"role"`
	Content          string       `json:"content,omitempty"`
	ToolCalls        []oaToolCall `json:"tool_calls,omitempty"`
	ToolCallID       string       `json:"tool_call_id,omitempty"`
}

type oaToolCall struct {
	ID       string     `json:"id"`
	Type     string     `json:"type"`
	Function oaFunction `json:"function"`
}

type oaFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type oaTool struct {
	Type     string         `json:"type"`
	Function oaToolFunction `json:"function"`
}

type oaToolFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

func (p *OpenAIProvider) build(req Request) oaRequest {
	out := oaRequest{Model: req.Model, MaxTokens: req.MaxTokens, Temperature: req.Temperature}
	if out.Model == "" {
		out.Model = p.Model
	}
	if req.System != "" {
		out.Messages = append(out.Messages, oaMessage{Role: "system", Content: req.System})
	}
	for _, m := range req.Messages {
		switch m.Role {
		case RoleTool:
			out.Messages = append(out.Messages, oaMessage{Role: "tool", Content: m.Content, ToolCallID: m.ToolCallID})
		case RoleAssistant:
			om := oaMessage{Role: "assistant", Content: m.Content}
			if c := m.Continuation; c != nil && len(req.Tools) > 0 && c.endpoint == p.url() &&
				c.model == out.Model && c.session == req.SessionID && c.run == req.RunID {
				om.ReasoningContent = c.reasoning
			}
			for _, tc := range m.ToolCalls {
				om.ToolCalls = append(om.ToolCalls, oaToolCall{
					ID: tc.ID, Type: "function",
					Function: oaFunction{Name: tc.Name, Arguments: string(tc.Args)},
				})
			}
			out.Messages = append(out.Messages, om)
		default:
			out.Messages = append(out.Messages, oaMessage{Role: string(m.Role), Content: m.Content})
		}
	}
	for _, t := range req.Tools {
		out.Tools = append(out.Tools, oaTool{Type: "function", Function: oaToolFunction{
			Name: t.Name, Description: t.Description, Parameters: t.Parameters,
		}})
	}
	return out
}

// Complete 实现 Provider（非流式）。
func (p *OpenAIProvider) Complete(ctx context.Context, req Request) (*Response, error) {
	body := p.build(req)
	body.Stream = false
	b, _ := json.Marshal(body)
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.url(), bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	hreq.Header.Set("Content-Type", "application/json")
	if p.APIKey != "" {
		hreq.Header.Set("Authorization", "Bearer "+p.APIKey)
	}
	resp, err := httpclient.Do(p.client(), hreq)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ErrContextCanceled
		}
		return nil, err
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(resp.Body)
	if readErr != nil && resp.StatusCode == http.StatusOK {
		return nil, fmt.Errorf("llm: 读取响应失败: %w", readErr)
	}
	if resp.StatusCode != 200 {
		if (resp.StatusCode == 400 || resp.StatusCode == 422) && IsMaxTokensRejected(fmt.Errorf("%s", string(raw))) {
			return nil, &ErrMaxTokensRejected{Limit: body.MaxTokens, Msg: string(raw)}
		}
		return nil, &HTTPError{Status: resp.StatusCode, Body: string(raw), RetryAfter: resp.Header.Get("Retry-After")}
	}
	var parsed struct {
		Choices []struct {
			Message      oaMessage `json:"message"`
			FinishReason string    `json:"finish_reason"`
		} `json:"choices"`
		Usage oaUsage `json:"usage"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("llm.openai: 解析响应失败: %w", err)
	}
	out := &Response{}
	out.Usage = parsed.Usage.usage()
	if len(parsed.Choices) > 0 {
		c := parsed.Choices[0]
		out.Content = c.Message.Content
		out.Continuation = p.continuation(req, body.Model, c.Message.ReasoningContent)
		out.FinishReason = c.FinishReason
		for _, tc := range c.Message.ToolCalls {
			out.ToolCalls = append(out.ToolCalls, ToolCall{ID: tc.ID, Name: tc.Function.Name, Args: json.RawMessage(tc.Function.Arguments)})
		}
	}
	return out, nil
}

// Stream 实现 Provider（SSE 流式）。逐行读 "data: {...}"。
func (p *OpenAIProvider) Stream(ctx context.Context, req Request) (<-chan StreamChunk, error) {
	body := p.build(req)
	body.Stream = true
	if p.isDeepSeek(body.Model) {
		body.StreamOptions = &oaStreamOptions{IncludeUsage: true}
	}
	b, _ := json.Marshal(body)
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.url(), bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Accept", "text/event-stream")
	if p.APIKey != "" {
		hreq.Header.Set("Authorization", "Bearer "+p.APIKey)
	}
	resp, err := httpclient.Do(p.client(), hreq)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ErrContextCanceled
		}
		return nil, err
	}
	if resp.StatusCode != 200 {
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return nil, &HTTPError{Status: resp.StatusCode, Body: string(raw), RetryAfter: resp.Header.Get("Retry-After")}
	}
	ch := make(chan StreamChunk, 64)
	go func() {
		defer close(ch)
		defer resp.Body.Close()
		acc := &Response{}
		var textBuf, reasoningBuf strings.Builder
		type tcAcc struct {
			id, name string
			args     strings.Builder
		}
		tcs := map[int]*tcAcc{}
		maxIdx := -1
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" || strings.HasPrefix(line, ":") {
				continue
			}
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if payload == "[DONE]" {
				break
			}
			var ev struct {
				Choices []struct {
					Delta struct {
						Content          string `json:"content"`
						ReasoningContent string `json:"reasoning_content"`
						ToolCalls        []struct {
							Index    int    `json:"index"`
							ID       string `json:"id"`
							Function struct {
								Name      string `json:"name"`
								Arguments string `json:"arguments"`
							} `json:"function"`
						} `json:"tool_calls"`
					} `json:"delta"`
					FinishReason string `json:"finish_reason"`
				} `json:"choices"`
				Usage *oaUsage `json:"usage"`
			}
			if err := json.Unmarshal([]byte(payload), &ev); err != nil {
				continue
			}
			if ev.Usage != nil {
				acc.Usage = ev.Usage.usage()
			}
			for _, c := range ev.Choices {
				if c.Delta.Content != "" {
					textBuf.WriteString(c.Delta.Content)
					select {
					case ch <- StreamChunk{DeltaText: c.Delta.Content}:
					case <-ctx.Done():
						return
					}
				}
				if c.Delta.ReasoningContent != "" {
					reasoningBuf.WriteString(c.Delta.ReasoningContent)
					select {
					case ch <- StreamChunk{DeltaThink: c.Delta.ReasoningContent}:
					case <-ctx.Done():
						return
					}
				}
				for _, t := range c.Delta.ToolCalls {
					a := tcs[t.Index]
					if a == nil {
						a = &tcAcc{}
						tcs[t.Index] = a
					}
					if t.Index > maxIdx {
						maxIdx = t.Index
					}
					if t.ID != "" {
						a.id = t.ID
					}
					if t.Function.Name != "" {
						a.name += t.Function.Name
					}
					a.args.WriteString(t.Function.Arguments)
				}
				if c.FinishReason != "" {
					acc.FinishReason = c.FinishReason
				}
			}
		}
		acc.Content = textBuf.String()
		acc.Continuation = p.continuation(req, body.Model, reasoningBuf.String())
		for i := 0; i <= maxIdx; i++ {
			a := tcs[i]
			if a == nil {
				continue
			}
			id := a.id
			if id == "" {
				id = fmt.Sprintf("call_%d", i)
			}
			acc.ToolCalls = append(acc.ToolCalls, ToolCall{ID: id, Name: a.name, Args: json.RawMessage(a.args.String())})
		}
		select {
		case ch <- StreamChunk{Final: acc}:
		case <-ctx.Done():
		}
	}()
	return ch, nil
}
