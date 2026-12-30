package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPoloHTTPIdentity(t *testing.T) {
	var count atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		if got := r.UserAgent(); got != "Polo-Agent" {
			t.Errorf("%s %s: User-Agent %q", r.Method, r.URL.Path, got)
		}
		http.Error(w, "test endpoint", http.StatusBadRequest)
	}))
	defer server.Close()
	ctx := context.Background()
	for _, p := range []Provider{
		&OpenAIProvider{BaseURL: server.URL},
		&ResponsesProvider{BaseURL: server.URL},
		&AnthropicProvider{BaseURL: server.URL},
		&GeminiProvider{BaseURL: server.URL, Model: "sample"},
	} {
		_, _ = p.Complete(ctx, Request{})
		_, _ = p.Stream(ctx, Request{})
	}
	for _, protocol := range []string{"openai-completions", "openai-responses", "anthropic-messages", "google-generative-ai"} {
		_, _ = ListModels(ctx, protocol, server.URL, "")
	}
	if count.Load() != 12 {
		t.Fatalf("expected 12 local requests, got %d", count.Load())
	}
}

func TestProviderCacheCounters(t *testing.T) {
	for _, tc := range []struct {
		raw               string
		prompt, hit, miss int
	}{
		{`{"prompt_tokens":120,"prompt_cache_hit_tokens":90,"prompt_cache_miss_tokens":30,"prompt_tokens_details":{"cached_tokens":90}}`, 120, 90, 30},
		{`{"prompt_cache_hit_tokens":24,"prompt_cache_miss_tokens":8}`, 32, 24, 8},
		{`{"prompt_tokens":100,"prompt_tokens_details":{"cached_tokens":0}}`, 100, 0, 100},
		{`{"prompt_tokens":100,"prompt_tokens_details":{"cached_tokens":75}}`, 100, 75, 25},
		{`{"prompt_tokens":100,"prompt_cache_miss_tokens":20}`, 100, 80, 20},
		{`{"prompt_tokens":100}`, 100, 0, 0},
		{`{"prompt_tokens":100,"prompt_cache_hit_tokens":101}`, 100, 0, 0},
	} {
		var raw oaUsage
		if err := json.Unmarshal([]byte(tc.raw), &raw); err != nil {
			t.Fatal(err)
		}
		got := raw.usage()
		if got.PromptTokens != tc.prompt || got.CacheHitTokens != tc.hit || got.CacheMissTokens != tc.miss {
			t.Errorf("%s: unexpected %+v", tc.raw, got)
		}
	}
}

func TestDeepSeekContinuation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req oaRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if req.Stream {
			if req.StreamOptions == nil || !req.StreamOptions.IncludeUsage {
				t.Error("stream usage not requested")
			}
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"reasoning_content":"test-"}},{"delta":{"reasoning_content":"context","content":"done"},"finish_reason":"stop"}]}`)
			fmt.Fprintln(w, `data: {"choices":[],"usage":{"prompt_tokens":100,"completion_tokens":40,"prompt_cache_hit_tokens":80,"prompt_cache_miss_tokens":20}}`)
			fmt.Fprintln(w, "data: [DONE]")
			return
		}
		fmt.Fprintln(w, `{"choices":[{"message":{"role":"assistant","reasoning_content":"test-context","tool_calls":[{"id":"one","type":"function","function":{"name":"list","arguments":"{}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":100,"completion_tokens":40,"prompt_cache_hit_tokens":80,"prompt_cache_miss_tokens":20}}`)
	}))
	defer srv.Close()
	p := &OpenAIProvider{BaseURL: srv.URL, Model: "ds4.1"}
	for _, stream := range []bool{false, true} {
		req := Request{SessionID: "A", RunID: "one", Tools: []ToolDef{{Name: "list", Parameters: json.RawMessage(`{}`)}}}
		var out *Response
		if stream {
			ch, err := p.Stream(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			for chunk := range ch {
				if chunk.Final != nil {
					out = chunk.Final
				}
			}
		} else {
			var err error
			out, err = p.Complete(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
		}
		if out == nil || out.Usage.TotalTokens != 140 || out.Usage.CacheHitTokens != 80 || out.Usage.CacheMissTokens != 20 {
			t.Fatalf("stream=%v, unexpected response %+v", stream, out)
		}
		req.Messages = []Message{{Role: RoleAssistant, Content: out.Content, ToolCalls: out.ToolCalls, Continuation: out.Continuation}}
		if got := p.build(req).Messages[0].ReasoningContent; got != "test-context" {
			t.Fatalf("continuation %q not carried for stream=%v", got, stream)
		}
		encoded, _ := json.Marshal(req)
		if strings.Contains(string(encoded), "test-context") {
			t.Fatal("provider state leaked into serialized transcript")
		}
		if got := (&OpenAIProvider{BaseURL: srv.URL + "/other", Model: p.Model}).build(req).Messages[0].ReasoningContent; got != "" {
			t.Fatal("continuation crossed endpoint")
		}
		for _, change := range []func(*Request){
			func(r *Request) { r.Model = "another" },
			func(r *Request) { r.SessionID = "B" },
			func(r *Request) { r.RunID = "two" },
			func(r *Request) { r.Tools = nil },
		} {
			other := req
			change(&other)
			if got := p.build(other).Messages[0].ReasoningContent; got != "" {
				t.Error("continuation crossed request scope")
			}
		}
	}
}

func TestOtherProtocolCacheCounters(t *testing.T) {
	responses, err := parseResponses([]byte(`{"usage":{"input_tokens":100,"output_tokens":10,"input_tokens_details":{"cached_tokens":70}}}`))
	if err != nil {
		t.Fatal(err)
	}
	gemini, err := parseGemini([]byte(`{"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":10,"cachedContentTokenCount":70,"totalTokenCount":110}}`))
	if err != nil {
		t.Fatal(err)
	}
	var anthropic anUsage
	if err := json.Unmarshal([]byte(`{"input_tokens":10,"output_tokens":10,"cache_read_input_tokens":70,"cache_creation_input_tokens":20}`), &anthropic); err != nil {
		t.Fatal(err)
	}
	expected := Usage{PromptTokens: 100, CompletionTokens: 10, TotalTokens: 110, CacheHitTokens: 70, CacheMissTokens: 30}
	for _, u := range []Usage{responses.Usage, gemini.Usage, anthropic.usage()} {
		if u != expected {
			t.Fatalf("usage = %+v, want %+v", u, expected)
		}
	}
}
