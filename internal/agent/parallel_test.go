package agent

import (
	"context"
	"strings"
	"testing"

	"polo-agent/internal/protocol"
	"polo-agent/internal/tools"
)

type queueRuntime struct {
	Runtime
}

func (rt queueRuntime) ToolAccess(name string, args map[string]any) tools.Access {
	if name == "fs_read" {
		return tools.WorkspaceRead()
	}
	return tools.Access{}
}
func (rt queueRuntime) ExecuteTool(ctx context.Context, id string, c tools.Call) tools.Result {
	return tools.OKResult(c.ID)
}

func TestParallelAgentBudget(t *testing.T) {
	e := NewEngine(AgentSpec{Role: protocol.RoleMain}, queueRuntime{}, nil)
	b := Budget{MaxToolCalls: 2}
	results, oc := e.executeToolCalls(t.Context(), []ToolCall{
		{ID: "first", Name: "fs_read"},
		{ID: "second", Name: "fs_read"},
		{ID: "third", Name: "fs_read"},
	}, &b)
	if oc != "budget" || !strings.Contains(results[0], "first") || !strings.Contains(results[1], "second") ||
		!strings.Contains(results[2], "BUDGET_EXCEEDED") || b.ToolCalls != 2 {
		t.Fatalf("unexpected budget: %s %+v %v", oc, b, results)
	}
}

func TestParallelAgentGuards(t *testing.T) {
	for _, name := range []string{"parallel", "run_parallel"} {
		e := NewEngine(AgentSpec{Role: protocol.RoleMain, RequiresSelfCheck: true}, queueRuntime{}, nil)
		calls := []ToolCall{{Name: name, Args: "{\"jobs\":[{},{}]}"}}
		results, oc := e.executeToolCalls(t.Context(), calls, &Budget{MaxToolCalls: 10})
		if oc != "continue" || results[0] != SelfCheckRequiredJSON {
			t.Fatalf("missed gate: %s %s", oc, results[0])
		}
		e.selfChecked = true
		results, oc = e.executeToolCalls(t.Context(), calls, &Budget{MaxToolCalls: 1})
		if oc != "budget" || !strings.Contains(results[0], "BUDGET_EXCEEDED") {
			t.Fatalf("missed budget: %s %s", oc, results[0])
		}
	}
}
