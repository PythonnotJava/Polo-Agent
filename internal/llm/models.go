package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"polo-agent/internal/httpclient"
)

// ModelListItem 是「拉模型列表」返回的一条。
type ModelListItem struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	// OwnedBy / Provider 是服务端给的归属（可能空）
	OwnedBy string `json:"ownedBy,omitempty"`
}

// ListModels 去服务端拉可用模型列表（按协议走不同的端点）。
//   - openai-completions / openai-responses : GET {base}/models（Authorization: Bearer）
//   - anthropic-messages                    : GET {base}/v1/models（x-api-key）
//   - google-generative-ai                  : GET {base}/v1beta/models?key=...
//   - fake                                  : 返回内置的假模型名
//
// baseURL 留空时用该协议的默认地址。ctx 取消 / 超时都返回可读错误。
func ListModels(ctx context.Context, protocol, baseURL, apiKey string) ([]ModelListItem, error) {
	proto := NormalizeProto(protocol)
	if proto == "fake" {
		return []ModelListItem{
			{ID: "fake-model", Name: "Fake 模型（不联网）"},
			{ID: "fake-long-context", Name: "Fake 长上下文（1M）"},
		}, nil
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
	}
	client := &http.Client{Timeout: 30 * time.Second}
	switch proto {
	case "openai-completions", "openai-responses":
		return listOpenAIModels(ctx, client, baseURL, apiKey)
	case "anthropic-messages":
		return listAnthropicModels(ctx, client, baseURL, apiKey)
	case "google-generative-ai":
		return listGeminiModels(ctx, client, baseURL, apiKey)
	}
	return nil, fmt.Errorf("不支持拉取模型列表的协议: %s", protocol)
}

// apiBase 把 baseURL 归一成 "…/v1" 这种 API 根（去掉尾部斜杠与已带的子路径）。
func apiBase(base, def string, keepSuffix string) string {
	b := strings.TrimRight(strings.TrimSpace(base), "/")
	if b == "" {
		b = strings.TrimRight(def, "/")
	}
	if keepSuffix != "" {
		// 用户可能把整个请求地址填进来了，砍掉它
		if i := strings.Index(b, keepSuffix); i > 0 {
			b = b[:i]
		}
	}
	return b
}

func listOpenAIModels(ctx context.Context, c *http.Client, base, key string) ([]ModelListItem, error) {
	root := apiBase(base, "https://api.openai.com/v1", "/chat/completions")
	root = strings.TrimSuffix(root, "/responses")
	u := root + "/models"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	raw, err := doJSON(c, req)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Data []struct {
			ID      string `json:"id"`
			OwnedBy string `json:"owned_by"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("解析模型列表失败: %w", err)
	}
	out := make([]ModelListItem, 0, len(parsed.Data))
	for _, d := range parsed.Data {
		if d.ID == "" {
			continue
		}
		out = append(out, ModelListItem{ID: d.ID, OwnedBy: d.OwnedBy})
	}
	sortModels(out)
	return out, nil
}

func listAnthropicModels(ctx context.Context, c *http.Client, base, key string) ([]ModelListItem, error) {
	root := apiBase(base, "https://api.anthropic.com", "/v1/messages")
	if !strings.HasSuffix(root, "/v1") {
		root += "/v1"
	}
	u := root + "/models"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	if key != "" {
		req.Header.Set("x-api-key", key)
	}
	req.Header.Set("anthropic-version", "2023-06-01")
	raw, err := doJSON(c, req)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Data []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("解析模型列表失败: %w", err)
	}
	out := make([]ModelListItem, 0, len(parsed.Data))
	for _, d := range parsed.Data {
		if d.ID == "" {
			continue
		}
		out = append(out, ModelListItem{ID: d.ID, Name: d.DisplayName})
	}
	sortModels(out)
	return out, nil
}

func listGeminiModels(ctx context.Context, c *http.Client, base, key string) ([]ModelListItem, error) {
	root := apiBase(base, "https://generativelanguage.googleapis.com", ":generateContent")
	root = strings.TrimSuffix(root, "/models")
	if !strings.Contains(root, "/v1") {
		root += "/v1beta"
	}
	u := root + "/models"
	if key != "" {
		u += "?key=" + key
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	raw, err := doJSON(c, req)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Models []struct {
			Name        string `json:"name"` // models/gemini-2.5-pro
			DisplayName string `json:"displayName"`
		} `json:"models"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("解析模型列表失败: %w", err)
	}
	out := make([]ModelListItem, 0, len(parsed.Models))
	for _, m := range parsed.Models {
		id := strings.TrimPrefix(m.Name, "models/")
		if id == "" {
			continue
		}
		out = append(out, ModelListItem{ID: id, Name: m.DisplayName})
	}
	sortModels(out)
	return out, nil
}

func doJSON(c *http.Client, req *http.Request) ([]byte, error) {
	resp, err := httpclient.Do(c, req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		body := string(raw)
		if len(body) > 400 {
			body = body[:400]
		}
		return nil, &HTTPError{Status: resp.StatusCode, Body: body}
	}
	return raw, nil
}

// sortModels 按 id 排序（无脑稳定，方便列表扫读）。
func sortModels(ms []ModelListItem) {
	sort.Slice(ms, func(i, j int) bool { return ms[i].ID < ms[j].ID })
}
