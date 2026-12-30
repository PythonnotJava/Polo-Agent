package llm

import (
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

// ResponsesProvider 适配 OpenAI 的 Responses API（POST /responses）。
//
// 与 /chat/completions 的差别：
//   - system prompt 走 instructions 字段，不是 messages 里的一条
//   - 消息内容用 input 数组（每项 {role, content}）
//   - 工具调用是 output 数组里的 {type:"function_call", call_id, name, arguments}（平级，不嵌在 message 里）
//   - 工具结果用 {type:"function_call_output", call_id, output} 回填
//   - 最终文本是 output 里的 {type:"message", content:[{type:"output_text", text}]}
type ResponsesProvider struct {
	BaseURL string
	APIKey  string
	Model   string
	// Effort 是推理努力（low/medium/high，可空）
	Effort string
	HTTP   *http.Client
}

// Name 实现 Provider。
func (p *ResponsesProvider) Name() string { return "openai-responses" }

func (p *ResponsesProvider) client() *http.Client {
	if p.HTTP != nil {
		return p.HTTP
	}
	return &http.Client{Timeout: 5 * time.Minute}
}

func (p *ResponsesProvider) url() string {
	u := strings.TrimRight(p.BaseURL, "/")
	if u == "" {
		u = "https://api.openai.com/v1"
	}
	if strings.HasSuffix(u, "/responses") {
		return u
	}
	if strings.HasSuffix(u, "/v1") {
		return u + "/responses"
	}
	return u + "/v1/responses"
}

type respRequest struct {
	Model        string         `json:"model"`
	Instructions string         `json:"instructions,omitempty"`
	Input        []any          `json:"input"`
	Tools        []any          `json:"tools,omitempty"`
	MaxTokens    int            `json:"max_output_tokens,omitempty"`
	Temperature  float64        `json:"temperature,omitempty"`
	Reasoning    *respReasoning `json:"reasoning,omitempty"`
	Stream       bool           `json:"stream,omitempty"`
}

type respReasoning struct {
	Effort string `json:"effort,omitempty"`
}

// respInputText 是一条消息型输入。
type respInputText struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// respInputCall 是助手侧的旧工具调用（回传给模型）。
type respInputCall struct {
	Type      string `json:"type"` // function_call
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// respInputResult 是工具结果回填。
type respInputResult struct {
	Type   string `json:"type"` // function_call_output
	CallID string `json:"call_id"`
	Output string `json:"output"`
}

func (p *ResponsesProvider) build(req Request) respRequest {
	out := respRequest{
		Model:        req.Model,
		Instructions: req.System,
		MaxTokens:    req.MaxTokens,
		Temperature:  req.Temperature,
	}
	if out.Model == "" {
		out.Model = p.Model
	}
	if p.Effort != "" {
		out.Reasoning = &respReasoning{Effort: p.Effort}
	}
	for _, m := range req.Messages {
		switch m.Role {
		case RoleTool:
			out.Input = append(out.Input, respInputResult{
				Type: "function_call_output", CallID: m.ToolCallID, Output: m.Content,
			})
		case RoleAssistant:
			if strings.TrimSpace(m.Content) != "" {
				out.Input = append(out.Input, respInputText{Role: "assistant", Content: m.Content})
			}
			for _, tc := range m.ToolCalls {
				args := string(tc.Args)
				if args == "" {
					args = "{}"
				}
				out.Input = append(out.Input, respInputCall{
					Type: "function_call", CallID: tc.ID, Name: tc.Name, Arguments: args,
				})
			}
		case RoleSystem:
			// Responses 的 system 走 instructions；这里累加，避免丢
			if out.Instructions == "" {
				out.Instructions = m.Content
			} else {
				out.Instructions += "\n\n" + m.Content
			}
		default:
			out.Input = append(out.Input, respInputText{Role: string(m.Role), Content: m.Content})
		}
	}
	for _, t := range req.Tools {
		out.Tools = append(out.Tools, map[string]any{
			"type":        "function",
			"name":        t.Name,
			"description": t.Description,
			"parameters":  json.RawMessage(t.Parameters),
		})
	}
	return out
}

// respOutputItem 是 output 数组里的一项（三种形态混在一个结构里）。
type respOutputItem struct {
	Type      string `json:"type"` // message | function_call | reasoning
	ID        string `json:"id"`
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	Content   []struct {
		Type string `json:"type"` // output_text
		Text string `json:"text"`
	} `json:"content"`
}

type respUsage struct {
	Details struct {
		Cached *int `json:"cached_tokens"`
	} `json:"input_tokens_details"`
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
	TotalTokens  int `json:"total_tokens"`
}

type respResponse struct {
	ID     string           `json:"id"`
	Model  string           `json:"model"`
	Status string           `json:"status"`
	Output []respOutputItem `json:"output"`
	Usage  respUsage        `json:"usage"`
	Error  *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

// parseResponses 把 /responses 的返回拆成统一的 Response。
func parseResponses(raw []byte) (*Response, error) {
	var parsed respResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("llm.responses: 解析响应失败: %w", err)
	}
	if parsed.Error != nil && parsed.Error.Message != "" {
		return nil, fmt.Errorf("llm.responses: %s", parsed.Error.Message)
	}
	out := &Response{
		FinishReason: parsed.Status,
		Usage: Usage{
			PromptTokens:     parsed.Usage.InputTokens,
			CompletionTokens: parsed.Usage.OutputTokens,
			TotalTokens:      parsed.Usage.TotalTokens,
		},
	}
	out.Usage.recordCache(parsed.Usage.Details.Cached)
	if out.Usage.TotalTokens == 0 {
		out.Usage.TotalTokens = out.Usage.PromptTokens + out.Usage.CompletionTokens
	}
	var sb strings.Builder
	for _, it := range parsed.Output {
		switch it.Type {
		case "message":
			for _, c := range it.Content {
				if c.Text != "" {
					sb.WriteString(c.Text)
				}
			}
		case "function_call":
			id := it.CallID
			if id == "" {
				id = it.ID
			}
			out.ToolCalls = append(out.ToolCalls, ToolCall{
				ID: id, Name: it.Name, Args: json.RawMessage(it.Arguments),
			})
		}
	}
	out.Content = sb.String()
	if len(out.ToolCalls) > 0 && out.FinishReason == "" {
		out.FinishReason = "tool_calls"
	}
	return out, nil
}

// Complete 实现 Provider。
func (p *ResponsesProvider) Complete(ctx context.Context, req Request) (*Response, error) {
	body := p.build(req)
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
	return parseResponses(raw)
}

// Stream 实现 Provider：Responses 的 SSE 是 event: response.output_text.delta 之类；
// 这里做最小可用实现（完整事件由 Final 一起给出），足够 UI 逐字滚动。
func (p *ResponsesProvider) Stream(ctx context.Context, req Request) (<-chan StreamChunk, error) {
	body := p.build(req)
	body.Stream = true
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
		// 先按 SSE 读 delta，最后再拉一次完整响应（简化：直接用流里累积的文本）
		var text strings.Builder
		dec := json.NewDecoder(resp.Body)
		for dec.More() {
			var ev map[string]any
			if err := dec.Decode(&ev); err != nil {
				break
			}
			t, _ := ev["type"].(string)
			if t == "response.output_text.delta" {
				if d, ok := ev["delta"].(string); ok && d != "" {
					text.WriteString(d)
					select {
					case ch <- StreamChunk{DeltaText: d}:
					case <-ctx.Done():
						return
					}
				}
			}
			if t == "response.completed" {
				if r, ok := ev["response"]; ok {
					if raw, err := json.Marshal(r); err == nil {
						if fin, err := parseResponses(raw); err == nil {
							ch <- StreamChunk{Final: fin}
							return
						}
					}
				}
			}
		}
		ch <- StreamChunk{Final: &Response{Content: text.String(), FinishReason: "stop"}}
	}()
	return ch, nil
}
