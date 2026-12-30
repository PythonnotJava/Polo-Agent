package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"polo-agent/internal/httpclient"
)

// GeminiProvider 适配 Google Gemini 的 generateContent。
//
// 与 OpenAI 的差别：
//   - system prompt 走 systemInstruction.parts[].text
//   - 消息是 contents[].parts[]；role 只有 user / model（没有 tool）
//   - 工具声明是 tools[].functionDeclarations[]（parameters 用大写的「JSONSchema」子集）
//   - 工具调用是 parts[] 里的 {functionCall:{name,args}}；同一轮所有 functionCall 是并行的
//   - 工具结果用 role=user 的 parts[] {functionResponse:{name,response:{...}}} 回填
type GeminiProvider struct {
	BaseURL string // 默认 https://generativelanguage.googleapis.com
	APIKey  string
	Model   string
	HTTP    *http.Client
}

// Name 实现 Provider。
func (p *GeminiProvider) Name() string { return "google-generative-ai" }

func (p *GeminiProvider) client() *http.Client {
	if p.HTTP != nil {
		return p.HTTP
	}
	return &http.Client{Timeout: 5 * time.Minute}
}

// url 拼出 .../v1beta/models/{model}:generateContent?key=...
func (p *GeminiProvider) url() string {
	base := strings.TrimRight(p.BaseURL, "/")
	if base == "" {
		base = "https://generativelanguage.googleapis.com"
	}
	if !strings.Contains(base, "/v1beta") && !strings.Contains(base, "/v1/") {
		base += "/v1beta"
	}
	u := fmt.Sprintf("%s/models/%s:generateContent", base, p.Model)
	if p.APIKey != "" {
		u += "?key=" + url.QueryEscape(p.APIKey)
	}
	return u
}

type gemPart struct {
	Text             string         `json:"text,omitempty"`
	FunctionCall     *gemFuncCall   `json:"functionCall,omitempty"`
	FunctionResponse *gemFuncResult `json:"functionResponse,omitempty"`
}

type gemFuncCall struct {
	Name string         `json:"name"`
	Args map[string]any `json:"args"`
}

type gemFuncResult struct {
	Name     string         `json:"name"`
	Response map[string]any `json:"response"`
}

type gemContent struct {
	Role  string    `json:"role,omitempty"` // user | model
	Parts []gemPart `json:"parts"`
}

type gemRequest struct {
	Contents          []gemContent `json:"contents"`
	SystemInstruction *gemContent  `json:"systemInstruction,omitempty"`
	Tools             []any        `json:"tools,omitempty"`
	GenerationConfig  *gemGenCfg   `json:"generationConfig,omitempty"`
}

type gemGenCfg struct {
	MaxOutputTokens int     `json:"maxOutputTokens,omitempty"`
	Temperature     float64 `json:"temperature,omitempty"`
}

func (p *GeminiProvider) build(req Request) gemRequest {
	out := gemRequest{}
	if req.System != "" {
		out.SystemInstruction = &gemContent{Parts: []gemPart{{Text: req.System}}}
	}
	for _, m := range req.Messages {
		switch m.Role {
		case RoleSystem:
			if out.SystemInstruction == nil {
				out.SystemInstruction = &gemContent{Parts: []gemPart{{Text: m.Content}}}
			} else {
				out.SystemInstruction.Parts = append(out.SystemInstruction.Parts, gemPart{Text: m.Content})
			}
		case RoleTool:
			// 工具结果回填：role=user + functionResponse
			out.Contents = append(out.Contents, gemContent{
				Role: "user",
				Parts: []gemPart{{
					FunctionResponse: &gemFuncResult{
						Name: m.Name,
						Response: map[string]any{
							"content": m.Content,
						},
					},
				}},
			})
		case RoleAssistant:
			parts := []gemPart{}
			if strings.TrimSpace(m.Content) != "" {
				parts = append(parts, gemPart{Text: m.Content})
			}
			for _, tc := range m.ToolCalls {
				args := map[string]any{}
				if len(tc.Args) > 0 {
					_ = json.Unmarshal(tc.Args, &args)
				}
				parts = append(parts, gemPart{FunctionCall: &gemFuncCall{Name: tc.Name, Args: args}})
			}
			if len(parts) == 0 {
				parts = append(parts, gemPart{Text: ""})
			}
			out.Contents = append(out.Contents, gemContent{Role: "model", Parts: parts})
		default:
			out.Contents = append(out.Contents, gemContent{
				Role: "user", Parts: []gemPart{{Text: m.Content}},
			})
		}
	}
	if len(req.Tools) > 0 {
		decls := make([]any, 0, len(req.Tools))
		for _, t := range req.Tools {
			// Gemini 的 functionDeclarations 用 parameters 而不是 input_schema
			schema := json.RawMessage(t.Parameters)
			decls = append(decls, map[string]any{
				"name":        t.Name,
				"description": t.Description,
				"parameters":  schema,
			})
		}
		out.Tools = []any{map[string]any{"functionDeclarations": decls}}
	}
	if req.MaxTokens > 0 || req.Temperature > 0 {
		out.GenerationConfig = &gemGenCfg{
			MaxOutputTokens: req.MaxTokens, Temperature: req.Temperature,
		}
	}
	return out
}

type gemRespPart struct {
	Text         string       `json:"text"`
	FunctionCall *gemFuncCall `json:"functionCall"`
}

type gemCandidate struct {
	Content      gemContent `json:"content"`
	FinishReason string     `json:"finishReason"`
}

type gemResponse struct {
	Candidates []gemCandidate `json:"candidates"`
	Usage      struct {
		CachedTokens         *int `json:"cachedContentTokenCount"`
		PromptTokenCount     int  `json:"promptTokenCount"`
		CandidatesTokenCount int  `json:"candidatesTokenCount"`
		TotalTokenCount      int  `json:"totalTokenCount"`
	} `json:"usageMetadata"`
	Error *struct {
		Message string `json:"message"`
		Code    int    `json:"code"`
		Status  string `json:"status"`
	} `json:"error"`
}

// parseGemini 把返回拆成统一的 Response。
func parseGemini(raw []byte) (*Response, error) {
	var parsed gemResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("llm.gemini: 解析响应失败: %w", err)
	}
	if parsed.Error != nil && parsed.Error.Message != "" {
		return nil, fmt.Errorf("llm.gemini: %s", parsed.Error.Message)
	}
	out := &Response{Usage: Usage{
		PromptTokens:     parsed.Usage.PromptTokenCount,
		CompletionTokens: parsed.Usage.CandidatesTokenCount,
		TotalTokens:      parsed.Usage.TotalTokenCount,
	}}
	out.Usage.recordCache(parsed.Usage.CachedTokens)
	for _, c := range parsed.Candidates {
		if c.FinishReason != "" {
			out.FinishReason = c.FinishReason
		}
		for _, part := range c.Content.Parts {
			if part.Text != "" {
				out.Content += part.Text
			}
			if part.FunctionCall != nil {
				args, _ := json.Marshal(part.FunctionCall.Args)
				if len(args) == 0 {
					args = []byte("{}")
				}
				out.ToolCalls = append(out.ToolCalls, ToolCall{
					// Gemini 不给调用 id —— 用名字+序号造一个稳定 id
					ID:   fmt.Sprintf("gem_%d_%s", len(out.ToolCalls), part.FunctionCall.Name),
					Name: part.FunctionCall.Name, Args: args,
				})
			}
		}
	}
	if len(out.ToolCalls) > 0 && out.FinishReason == "" {
		out.FinishReason = "tool_calls"
	}
	return out, nil
}

// Complete 实现 Provider。
func (p *GeminiProvider) Complete(ctx context.Context, req Request) (*Response, error) {
	body := p.build(req)
	b, _ := json.Marshal(body)
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.url(), strings.NewReader(string(b)))
	if err != nil {
		return nil, err
	}
	hreq.Header.Set("Content-Type", "application/json")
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
			return nil, &ErrMaxTokensRejected{Limit: req.MaxTokens, Msg: string(raw)}
		}
		return nil, &HTTPError{Status: resp.StatusCode, Body: string(raw), RetryAfter: resp.Header.Get("Retry-After")}
	}
	return parseGemini(raw)
}

// Stream 实现 Provider：Gemini 的 SSE 是 :streamGenerateContent?alt=sse。
func (p *GeminiProvider) Stream(ctx context.Context, req Request) (<-chan StreamChunk, error) {
	u := strings.Replace(p.url(), ":generateContent", ":streamGenerateContent", 1)
	if strings.Contains(u, "?") {
		u += "&alt=sse"
	} else {
		u += "?alt=sse"
	}
	body := p.build(req)
	b, _ := json.Marshal(body)
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(string(b)))
	if err != nil {
		return nil, err
	}
	hreq.Header.Set("Content-Type", "application/json")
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
		var all strings.Builder
		var last *Response
		dec := json.NewDecoder(resp.Body)
		for dec.More() {
			var chunk gemResponse
			if err := dec.Decode(&chunk); err != nil {
				break
			}
			for _, c := range chunk.Candidates {
				for _, part := range c.Content.Parts {
					if part.Text != "" {
						all.WriteString(part.Text)
						select {
						case ch <- StreamChunk{DeltaText: part.Text}:
						case <-ctx.Done():
							return
						}
					}
				}
			}
			if chunk.Usage.TotalTokenCount > 0 || len(chunk.Candidates) > 0 {
				if raw, err := json.Marshal(chunk); err == nil {
					if fin, err := parseGemini(raw); err == nil {
						last = fin
					}
				}
			}
		}
		if last == nil {
			last = &Response{FinishReason: "stop"}
		}
		last.Content = all.String()
		ch <- StreamChunk{Final: last}
	}()
	return ch, nil
}
