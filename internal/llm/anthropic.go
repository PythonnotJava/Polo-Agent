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
)

// AnthropicProvider 适配 Anthropic Messages API（流式 + 工具调用）。
type AnthropicProvider struct {
	BaseURL string // 默认 https://api.anthropic.com
	APIKey  string
	Model   string
	HTTP    *http.Client
}

// Name 实现 Provider。
func (p *AnthropicProvider) Name() string { return "anthropic" }

func (p *AnthropicProvider) client() *http.Client {
	if p.HTTP != nil {
		return p.HTTP
	}
	return &http.Client{Timeout: 5 * time.Minute}
}

func (p *AnthropicProvider) url() string {
	u := strings.TrimRight(p.BaseURL, "/")
	if u == "" {
		u = "https://api.anthropic.com"
	}
	if !strings.HasSuffix(u, "/v1/messages") {
		u += "/v1/messages"
	}
	return u
}

type anRequest struct {
	Model       string      `json:"model"`
	System      string      `json:"system,omitempty"`
	Messages    []anMessage `json:"messages"`
	Tools       []anTool    `json:"tools,omitempty"`
	MaxTokens   int         `json:"max_tokens"`
	Temperature float64     `json:"temperature,omitempty"`
	Stream      bool        `json:"stream"`
}

type anMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

type anBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   string          `json:"content,omitempty"`
}

type anTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

func (p *AnthropicProvider) build(req Request) anRequest {
	out := anRequest{Model: req.Model, System: req.System, MaxTokens: req.MaxTokens, Temperature: req.Temperature}
	if out.Model == "" {
		out.Model = p.Model
	}
	if out.MaxTokens == 0 {
		out.MaxTokens = 4096
	}
	for _, m := range req.Messages {
		switch m.Role {
		case RoleAssistant:
			blocks := []anBlock{}
			if strings.TrimSpace(m.Content) != "" {
				blocks = append(blocks, anBlock{Type: "text", Text: m.Content})
			}
			for _, tc := range m.ToolCalls {
				in := tc.Args
				if len(in) == 0 {
					in = json.RawMessage("{}")
				}
				blocks = append(blocks, anBlock{Type: "tool_use", ID: tc.ID, Name: tc.Name, Input: in})
			}
			if len(blocks) == 0 {
				blocks = append(blocks, anBlock{Type: "text", Text: ""})
			}
			out.Messages = append(out.Messages, anMessage{Role: "assistant", Content: blocks})
		case RoleTool:
			// Anthropic 把工具结果放进 user 消息的 tool_result block。
			// 合并到上一条 user 消息里（如果它的 Content 是 []anBlock）。
			blk := anBlock{Type: "tool_result", ToolUseID: m.ToolCallID, Content: m.Content}
			if n := len(out.Messages); n > 0 && out.Messages[n-1].Role == "user" {
				if prev, ok := out.Messages[n-1].Content.([]anBlock); ok {
					out.Messages[n-1].Content = append(prev, blk)
					continue
				}
			}
			out.Messages = append(out.Messages, anMessage{Role: "user", Content: []anBlock{blk}})
		default:
			out.Messages = append(out.Messages, anMessage{Role: "user", Content: m.Content})
		}
	}
	for _, t := range req.Tools {
		out.Tools = append(out.Tools, anTool{Name: t.Name, Description: t.Description, InputSchema: t.Parameters})
	}
	return out
}

// Complete 实现 Provider（非流式）。
func (p *AnthropicProvider) Complete(ctx context.Context, req Request) (*Response, error) {
	body := p.build(req)
	body.Stream = false
	b, _ := json.Marshal(body)
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.url(), bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	p.headers(hreq)
	resp, err := p.client().Do(hreq)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ErrContextCanceled
		}
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		if IsMaxTokensRejected(fmt.Errorf("%s", string(raw))) {
			return nil, &ErrMaxTokensRejected{Limit: body.MaxTokens, Msg: string(raw)}
		}
		return nil, &HTTPError{Status: resp.StatusCode, Body: string(raw)}
	}
	var parsed struct {
		Content []anBlock `json:"content"`
		StopReason string `json:"stop_reason"`
		Usage struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("llm.anthropic: 解析响应失败: %w", err)
	}
	out := &Response{FinishReason: parsed.StopReason}
	out.Usage = Usage{PromptTokens: parsed.Usage.InputTokens, CompletionTokens: parsed.Usage.OutputTokens,
		TotalTokens: parsed.Usage.InputTokens + parsed.Usage.OutputTokens}
	var sb strings.Builder
	for _, blk := range parsed.Content {
		switch blk.Type {
		case "text":
			sb.WriteString(blk.Text)
		case "tool_use":
			out.ToolCalls = append(out.ToolCalls, ToolCall{ID: blk.ID, Name: blk.Name, Args: blk.Input})
		}
	}
	out.Content = sb.String()
	return out, nil
}

func (p *AnthropicProvider) headers(hreq *http.Request) {
	hreq.Header.Set("Content-Type", "application/json")
	if p.APIKey != "" {
		hreq.Header.Set("x-api-key", p.APIKey)
	}
	hreq.Header.Set("anthropic-version", "2023-06-01")
}

// Stream 实现 Provider（SSE）。
func (p *AnthropicProvider) Stream(ctx context.Context, req Request) (<-chan StreamChunk, error) {
	body := p.build(req)
	body.Stream = true
	b, _ := json.Marshal(body)
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.url(), bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	p.headers(hreq)
	hreq.Header.Set("Accept", "text/event-stream")
	resp, err := p.client().Do(hreq)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ErrContextCanceled
		}
		return nil, err
	}
	if resp.StatusCode != 200 {
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return nil, &HTTPError{Status: resp.StatusCode, Body: string(raw)}
	}
	ch := make(chan StreamChunk, 64)
	go func() {
		defer close(ch)
		defer resp.Body.Close()
		acc := &Response{}
		var textBuf strings.Builder
		type blockAcc struct {
			typ  string
			id   string
			name string
			args strings.Builder
		}
		blocks := map[int]*blockAcc{}
		order := []int{}
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			var ev struct {
				Type    string `json:"type"`
				Index   int    `json:"index"`
				Message *struct {
					Usage struct {
						InputTokens  int `json:"input_tokens"`
						OutputTokens int `json:"output_tokens"`
					} `json:"usage"`
				} `json:"message"`
				ContentBlock *anBlock `json:"content_block"`
				Delta        *struct {
					Type        string `json:"type"`
					Text        string `json:"text"`
					PartialJSON string `json:"partial_json"`
					StopReason  string `json:"stop_reason"`
				} `json:"delta"`
				Usage *struct {
					OutputTokens int `json:"output_tokens"`
				} `json:"usage"`
			}
			if err := json.Unmarshal([]byte(payload), &ev); err != nil {
				continue
			}
			switch ev.Type {
			case "message_start":
				if ev.Message != nil {
					acc.Usage.PromptTokens = ev.Message.Usage.InputTokens
				}
			case "content_block_start":
				if ev.ContentBlock != nil {
					ba := &blockAcc{typ: ev.ContentBlock.Type, id: ev.ContentBlock.ID, name: ev.ContentBlock.Name}
					blocks[ev.Index] = ba
					order = append(order, ev.Index)
					if ev.ContentBlock.Type == "text" && ev.ContentBlock.Text != "" {
						textBuf.WriteString(ev.ContentBlock.Text)
						select {
						case ch <- StreamChunk{DeltaText: ev.ContentBlock.Text}:
						case <-ctx.Done():
							return
						}
					}
				}
			case "content_block_delta":
				if ev.Delta != nil {
					if ev.Delta.Type == "text_delta" && ev.Delta.Text != "" {
						textBuf.WriteString(ev.Delta.Text)
						select {
						case ch <- StreamChunk{DeltaText: ev.Delta.Text}:
						case <-ctx.Done():
							return
						}
					}
					if ev.Delta.Type == "input_json_delta" {
						if ba := blocks[ev.Index]; ba != nil {
							ba.args.WriteString(ev.Delta.PartialJSON)
						}
					}
					if ev.Delta.Type == "thinking_delta" {
						select {
						case ch <- StreamChunk{DeltaThink: ev.Delta.Text}:
						case <-ctx.Done():
							return
						}
					}
				}
			case "message_delta":
				if ev.Delta != nil && ev.Delta.StopReason != "" {
					acc.FinishReason = ev.Delta.StopReason
				}
				if ev.Usage != nil {
					acc.Usage.CompletionTokens = ev.Usage.OutputTokens
				}
			}
		}
		acc.Content = textBuf.String()
		acc.Usage.TotalTokens = acc.Usage.PromptTokens + acc.Usage.CompletionTokens
		for _, idx := range order {
			ba := blocks[idx]
			if ba == nil || ba.typ != "tool_use" {
				continue
			}
			args := ba.args.String()
			if args == "" {
				args = "{}"
			}
			acc.ToolCalls = append(acc.ToolCalls, ToolCall{ID: ba.id, Name: ba.name, Args: json.RawMessage(args)})
		}
		select {
		case ch <- StreamChunk{Final: acc}:
		case <-ctx.Done():
		}
	}()
	return ch, nil
}
