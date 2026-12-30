package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"polo-agent/internal/llm"
	"polo-agent/internal/protocol"
	"polo-agent/internal/tools"
)

type cacheTestRuntime struct {
	Runtime
	usage []llm.Usage
}

func (*cacheTestRuntime) SessionID() string                                     { return "test" }
func (*cacheTestRuntime) WorkspaceRoot() string                                 { return "" }
func (*cacheTestRuntime) SafePoint(context.Context, string) ([]InboxItem, bool) { return nil, false }
func (*cacheTestRuntime) SyncTranscript(string, []Message)                      {}
func (*cacheTestRuntime) ToolAccess(string, map[string]any) tools.Access        { return tools.Access{} }
func (*cacheTestRuntime) ToolDefs(string) []llm.ToolDef {
	return []llm.ToolDef{{Name: "run_list", Parameters: json.RawMessage(`{"type":"object"}`)}}
}
func (*cacheTestRuntime) ExecuteTool(context.Context, string, tools.Call) tools.Result {
	return tools.Result{Content: "ok"}
}
func (r *cacheTestRuntime) Emit(_ protocol.Lane, _ string, typ protocol.EventType, payload any) {
	if typ == protocol.EvBudgetUpdated {
		if usage, ok := payload.(map[string]any)["usage"].(llm.Usage); ok {
			r.usage = append(r.usage, usage)
		}
	}
}

func TestChatSnapshotKeepsProviderPrefixAcrossToolAndNextTurn(t *testing.T) {
	type request struct {
		Messages []map[string]any `json:"messages"`
		Tools    []map[string]any `json:"tools"`
	}
	requests := make(chan request, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		requests <- req
		if len(req.Messages) == 2 {
			fmt.Fprintln(w, `{"choices":[{"message":{"role":"assistant","reasoning_content":"opaque-context","tool_calls":[{"id":"t","type":"function","function":{"name":"run_list","arguments":"{}"}}]}}],"usage":{"prompt_tokens":100,"prompt_cache_hit_tokens":20}}`)
			return
		}
		fmt.Fprintln(w, `{"choices":[{"message":{"role":"assistant","content":"done"}}],"usage":{"prompt_tokens":200,"prompt_cache_hit_tokens":180}}`)
	}))
	defer server.Close()
	rt := &cacheTestRuntime{}
	client := llm.NewClient(&llm.OpenAIProvider{BaseURL: server.URL}, llm.NewScheduler(1, 1))
	var history []Message
	for _, status := range []string{"running-1s", "completed"} {
		e := NewEngine(AgentSpec{Role: protocol.RoleChat, Model: "deepseek-v4", SystemPrompt: BuildChatPrompt(PromptEnv{})}, rt, client)
		e.RunID = "chat:test"
		e.Transcript = append(history, Message{Role: "user", Content: "status?", RunSnapshot: status})
		budget := ChatBudget()
		if result := e.Run(context.Background(), &budget, nil); result.Outcome != "done" {
			t.Fatalf("chat outcome: %+v", result)
		}
		history = e.Transcript
	}
	if len(requests) != 3 || len(rt.usage) != 3 {
		t.Fatalf("requests %d, usage events %d", len(requests), len(rt.usage))
	}
	first, next, last := <-requests, <-requests, <-requests
	if len(first.Messages) != 2 || len(next.Messages) != 4 || len(last.Messages) != 6 ||
		!reflect.DeepEqual(first.Messages, next.Messages[:2]) || !reflect.DeepEqual(next.Messages, last.Messages[:4]) ||
		!reflect.DeepEqual(first.Tools, last.Tools) {
		t.Fatal("new snapshots or tool calls changed an earlier request prefix")
	}
	if next.Messages[2]["reasoning_content"] != "opaque-context" || next.Messages[3]["tool_call_id"] != "t" {
		t.Fatal("lost tool continuation")
	}
	if !strings.Contains(last.Messages[5]["content"].(string), "completed") || history[0].Content != "status?" {
		t.Fatal("new snapshot missing or original user content changed")
	}
	wire, _ := json.Marshal(history)
	if strings.Contains(string(wire), "opaque-context") || strings.Contains(string(wire), "running-1s") {
		t.Fatal("provider-only context persisted")
	}
	if rt.usage[0].CacheHitTokens != 20 || rt.usage[1].CacheHitTokens != 180 || rt.usage[2].CacheMissTokens != 20 {
		t.Fatalf("per-response usage: %+v", rt.usage)
	}
}
