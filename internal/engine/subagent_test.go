package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"polo-agent/internal/agent"
	"polo-agent/internal/llm"
	"polo-agent/internal/protocol"
	"polo-agent/internal/tools"
)

// 子 Agent 就是「同一个 agent.Engine 内核 + 更窄的 AgentSpec」——
// 这些测试专门验它作为「同类不同实例」的边界与独立性。

// 1) 子 Agent 只拿到窄 spec：RoleSub / 无 self_check 门禁 / 不许问用户 / 不许再 spawn。
func TestSubAgentSpecIsNarrower(t *testing.T) {
	e, _ := newTestEngine(t, map[string]string{"a.md": "AAA\n"})
	// 子 Agent 的白名单是引擎侧第二道闸（subToolAllowed）
	if !subToolAllowed("fs_read", e) || subToolAllowed("fs_write", e) {
		t.Fatal("subToolAllowed 白名单不对")
	}
	rt := &runtimeImpl{e: e, role: protocol.RoleSub, runID: "sub-1"}
	if got := rt.parallelWhyNot("fs_read"); got != "" {
		t.Fatalf("子 Agent 应允许 fs_read: %s", got)
	}
	if got := rt.parallelWhyNot("shell_exec"); got == "" {
		t.Fatal("子 Agent 不该允许 shell_exec")
	}
	if got := rt.parallelWhyNot("spawn_subagents"); got == "" {
		t.Fatal("子 Agent 不该允许 spawn_subagents")
	}
	// 主 Agent 现在能并行写，但子 Agent 仍然只读 —— 这是一条独立的闸
	if got := rt.parallelWhyNot("fs_write"); got == "" {
		t.Fatal("子 Agent 的 run_parallel 不该允许 fs_write")
	}
}

// 2) 子 Agent 的 Runtime 角色是 sub → 内层工具调用被第二道闸挡住。
func TestSubAgentReadOnlyEnforced(t *testing.T) {
	e, _ := newTestEngine(t, map[string]string{"a.md": "AAA\n"})
	rt := &runtimeImpl{e: e, role: protocol.RoleSub, runID: "sub-2"}

	// fs_read 允许
	res := rt.ExecuteTool(context.Background(), "sub-2", toolsCall("fs_read", map[string]any{"path": "a.md"}))
	if !res.OK {
		t.Fatalf("子 Agent fs_read 应成功: %s", res.Content)
	}
	// fs_write 被拒（READONLY_MODE）
	res2 := rt.ExecuteTool(context.Background(), "sub-2", toolsCall("fs_write", map[string]any{"path": "b.md", "content": "x"}))
	if res2.OK || !strings.Contains(res2.Content, "READONLY_MODE") {
		t.Fatalf("子 Agent 写文件应被拒: %s", res2.Content)
	}
	// shell_exec 被拒
	res3 := rt.ExecuteTool(context.Background(), "sub-2", toolsCall("shell_exec", map[string]any{"command": "echo hi"}))
	if res3.OK {
		t.Fatalf("子 Agent 跑 shell 应被拒: %s", res3.Content)
	}
}

// 3) 子 Agent 用的是同一个内核：它的 Run 也能跑完、返回 SubResult 结构。
func TestSubAgentRunsAndReturnsResult(t *testing.T) {
	e, _ := newTestEngine(t, map[string]string{"a.md": "证据内容 AAA\n"})
	fake := llm.NewFake()
	fake.Push(llm.Tool("fs_read", map[string]any{"path": "a.md"}))
	fake.Push(llm.Text(`{"summary":"读到了证据","evidence":[{"path":"a.md","line":1,"quote":"AAA"}]}`)...)
	e.llm.Provider = fake

	res := e.spawnSubAgents(context.Background(), "sub-3", []agent.SubTask{
		{Task: "读 a.md 并给出证据", Deliverable: "结论 + 证据", Acceptance: "有 path/line/quote"},
	})
	if len(res) != 1 {
		t.Fatalf("应返回 1 个结果，实际 %d", len(res))
	}
	if !res[0].OK {
		t.Fatalf("子 Agent 应成功: %+v", res[0])
	}
	if res[0].Turns == 0 {
		t.Fatal("turns 不该是 0")
	}
	t.Logf("子 Agent: turns=%d dur=%dms summary=%q evidence=%d", res[0].Turns, res[0].DurationMs, res[0].Summary, len(res[0].Evidence))
}

// 4) 两个子 Agent 各自独立：并发跑不串台（各自拿到自己那轮的脚本）。
func TestSubAgentsAreIndependentInstances(t *testing.T) {
	e, _ := newTestEngine(t, map[string]string{"a.md": "AAA\n"})
	fake := llm.NewFake()
	// 每个子 Agent 只跑 1 轮就收尾；用 OnRequest 按 task 内容回不同答案
	fake.OnRequest = func(req llm.Request) (*llm.Response, error) {
		joined := req.System
		for _, m := range req.Messages {
			joined += m.Content
		}
		if strings.Contains(joined, "任务甲") {
			return &llm.Response{Content: `{"summary":"甲完成了"}`, FinishReason: "stop"}, nil
		}
		if strings.Contains(joined, "任务乙") {
			return &llm.Response{Content: `{"summary":"乙完成了"}`, FinishReason: "stop"}, nil
		}
		return &llm.Response{Content: `{"summary":"未知"}`, FinishReason: "stop"}, nil
	}
	e.llm.Provider = fake

	res := e.spawnSubAgents(context.Background(), "sub-4", []agent.SubTask{
		{Task: "任务甲", Deliverable: "d"},
		{Task: "任务乙", Deliverable: "d"},
	})
	if len(res) != 2 {
		t.Fatalf("应 2 个结果，实际 %d", len(res))
	}
	if res[0].Summary != "甲完成了" || res[1].Summary != "乙完成了" {
		t.Fatalf("两个子 Agent 串台了: %q / %q", res[0].Summary, res[1].Summary)
	}
}

// 5) 子 Agent 不能 spawn 再下一层（AllowSpawn=false → SPAWN_DISABLED）。
func TestSubAgentCannotSpawnNested(t *testing.T) {
	e, _ := newTestEngine(t, map[string]string{"a.md": "AAA\n"})
	spec := e.subAgentSpec(agent.SubTask{Task: "t", Deliverable: "d"})
	if spec.Role != protocol.RoleSub {
		t.Fatalf("Role = %v, want sub", spec.Role)
	}
	if spec.AllowSpawn {
		t.Fatal("子 Agent 必须 AllowSpawn=false（深度 ≤1）")
	}
	if spec.AllowAskUser {
		t.Fatal("子 Agent 必须 AllowAskUser=false（不能弹卡片）")
	}
	if spec.RequiresSelfCheck {
		t.Fatal("子 Agent 不该有 self_check 门禁")
	}
	// 真跑一次：不给脚本也能优雅收尾（fake 的 Default 兜底），不会 panic
	rt := &runtimeImpl{e: e, role: protocol.RoleSub, runID: "sub-5"}
	eng := agent.NewEngine(spec, rt, e.llm)
	eng.ToolMeta = e.toolMetaMap()
	eng.Transcript = []agent.Message{{Role: "user", Content: "{}"}}
	if r := eng.Run(context.Background(), &agent.Budget{MaxTurns: 1, MaxToolCalls: 1}, &agent.RunClock{Start: time.Now()}); r.Outcome == "" {
		t.Fatal("Run 应返回一个 outcome")
	}
	b, _ := json.Marshal(spec)
	if !strings.Contains(string(b), `"role":"sub"`) && !strings.Contains(string(b), "sub") {
		t.Fatalf("spec 序列化不对: %s", string(b))
	}
}

// 6) 子 Agent 也遵守预算/超时（不允许无限跑）。
func TestSubAgentHasOwnBudget(t *testing.T) {
	b := agent.SubBudget()
	if b.MaxTurns <= 0 || b.MaxToolCalls <= 0 {
		t.Fatalf("子 Agent 应有自己的预算: %+v", b)
	}
	t.Logf("SubBudget: turns=%d tools=%d tokens=%d", b.MaxTurns, b.MaxToolCalls, b.MaxTokens)
}

// toolsCall 是测试里拼一个 tools.Call 的小工具。
func toolsCall(name string, args map[string]any) tools.Call {
	return tools.Call{ID: "call-" + name, Name: name, Args: args}
}
