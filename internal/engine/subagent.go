package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"polo-agent/internal/agent"
	"polo-agent/internal/protocol"
	"polo-agent/internal/tools"
)

// spawnSubAgents 批量派生子 Agent（§8）。
// 并发 ≤3（subSem）、单任务 3 分钟超时、只读、上下文隔离、取消级联。
func (e *Engine) spawnSubAgents(ctx context.Context, parentRunID string, tasks []agent.SubTask) []agent.SubResult {
	results := make([]agent.SubResult, len(tasks))
	var wg sync.WaitGroup
	for i, t := range tasks {
		wg.Add(1)
		go func(idx int, task agent.SubTask) {
			defer wg.Done()
			results[idx] = e.runSubAgent(ctx, parentRunID, task)
		}(i, t)
	}
	wg.Wait()
	return results
}

// subAgentSpec 造子 Agent 的 AgentSpec：同内核、更窄的权限。
// 抽出来是为了能被测试直接断言（「子 Agent 被收窄了哪些」是契约，不是口头承诺）。
func (e *Engine) subAgentSpec(task agent.SubTask) agent.AgentSpec {
	return agent.AgentSpec{
		Role:              protocol.RoleSub,
		Model:             e.mainModelName(),
		Budget:            agent.SubBudget(),
		MaxTurns:          12,
		Timeout:           180 * time.Second,
		RequiresSelfCheck: false, // 子 Agent 免 self_check 门禁
		AllowAskUser:      false, // 不能弹卡片
		AllowSpawn:        false, // 深度 ≤1
		SystemPrompt:      agent.BuildSubPrompt(task.Task, task.Context, task.Constraints, task.Deliverable, task.Acceptance, e.ws.Root),
	}
}

// runSubAgent 跑一个子 Agent。
func (e *Engine) runSubAgent(ctx context.Context, parentRunID string, task agent.SubTask) agent.SubResult {
	start := time.Now()
	subID := newID("sub")
	res := agent.SubResult{Task: task.Task}

	// 并发闸门（≤3）
	select {
	case e.subSem <- struct{}{}:
		defer func() { <-e.subSem }()
	case <-ctx.Done():
		res.Error = "cancelled"
		return res
	}

	e.emit(protocol.LaneTask, parentRunID, protocol.EvSubAgentSpawned, map[string]any{
		"subId": subID, "task": task.Task, "parentRunId": parentRunID,
	})
	if rc := e.runCtx(parentRunID); rc != nil {
		rc.subMu.Lock()
		rc.subs[subID] = &SubCtx{ID: subID, Task: task.Task, State: "running", Started: start}
		rc.subMu.Unlock()
	}

	// 3 分钟超时（子 Agent 预算）
	sctx, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()

	spec := e.subAgentSpec(task)
	rt := &runtimeImpl{e: e, role: protocol.RoleSub, runID: parentRunID, whitelist: subWhitelist}
	eng := agent.NewEngine(spec, rt, e.llm)
	eng.RunID = parentRunID
	eng.ToolMeta = e.toolMetaMap()
	// 上下文隔离：子 Agent 只收到任务描述，看不到主 transcript
	eng.Transcript = []agent.Message{{Role: "user", Content: taskPrompt(task)}}

	budget := agent.SubBudget()
	errRes := eng.Run(sctx, &budget, &agent.RunClock{Start: start})

	res.Turns = budget.Turns
	res.DurationMs = time.Since(start).Milliseconds()
	res.OK = errRes.Outcome == "done"

	// 解析最后一条 assistant 输出里的 JSON（summary/evidence/flags）
	final := errRes.Message
	if final == "" {
		final = lastAssistant(eng.Transcript)
	}
	parseSubResult(final, &res)

	if errRes.Outcome != "done" && errRes.Outcome != "budget" {
		res.OK = false
		if res.Error == "" {
			res.Error = errRes.Outcome + ": " + errRes.Reason
		}
	}
	// 硬约束：子 Agent 只能返回只读结论；若调用了写工具（被拒），OK 仍为真但 evidence 为空
	e.emit(protocol.LaneTask, parentRunID, protocol.EvSubAgentFinished, map[string]any{
		"subId": subID, "ok": res.OK, "summary": res.Summary,
		"turns": res.Turns, "durationMs": res.DurationMs, "evidence": len(res.Evidence),
		"flags": res.Flags, "error": res.Error,
	})
	if rc := e.runCtx(parentRunID); rc != nil {
		rc.subMu.Lock()
		if s := rc.subs[subID]; s != nil {
			s.State = "done"
			s.Turns = res.Turns
			s.Duration = time.Since(start)
		}
		rc.subMu.Unlock()
	}
	return res
}

// subWhitelist 是子 Agent 的工具白名单（只读）。
var subWhitelist = []string{"fs_read", "fs_list", "fs_search", "self_check", "parallel", "run_parallel", "mcp__"}

func taskPrompt(t agent.SubTask) string {
	b, _ := json.MarshalIndent(map[string]any{
		"task": t.Task, "context": t.Context, "constraints": t.Constraints,
		"deliverable": t.Deliverable, "acceptance": t.Acceptance,
	}, "", "  ")
	return string(b)
}

func lastAssistant(ms []agent.Message) string {
	for i := len(ms) - 1; i >= 0; i-- {
		if ms[i].Role == "assistant" && strings.TrimSpace(ms[i].Content) != "" {
			return ms[i].Content
		}
	}
	return ""
}

// parseSubResult 从子 Agent 的最终文本里抽出 JSON（容忍 ```json 包裹）。
func parseSubResult(text string, out *agent.SubResult) {
	s := strings.TrimSpace(text)
	// 去 ```json ... ```
	if i := strings.Index(s, "```json"); i >= 0 {
		s = s[i+7:]
		if j := strings.Index(s, "```"); j >= 0 {
			s = s[:j]
		}
	} else if i := strings.Index(s, "{"); i >= 0 {
		if j := strings.LastIndex(s, "}"); j > i {
			s = s[i : j+1]
		}
	}
	var parsed struct {
		Summary  string             `json:"summary"`
		Evidence []agent.SubEvidence `json:"evidence"`
		Flags    []agent.SubFlag    `json:"flags"`
	}
	if err := json.Unmarshal([]byte(s), &parsed); err == nil && (parsed.Summary != "" || len(parsed.Evidence) > 0) {
		out.Summary = parsed.Summary
		out.Evidence = parsed.Evidence
		out.Flags = parsed.Flags
		return
	}
	// 不是 JSON：整段当摘要
	out.Summary = text
}

// SubAgents 返回某 Run 的子 Agent 列表（UI 面板用）。
func (e *Engine) SubAgents(runID string) []map[string]any {
	rc := e.runCtx(runID)
	if rc == nil {
		return nil
	}
	rc.subMu.Lock()
	defer rc.subMu.Unlock()
	out := []map[string]any{}
	for _, s := range rc.subs {
		out = append(out, map[string]any{
			"subId": s.ID, "task": s.Task, "state": s.State,
			"turns": s.Turns, "durationMs": s.Duration.Milliseconds(),
		})
	}
	return out
}

var _ = tools.OKResult
var _ = fmt.Sprintf
