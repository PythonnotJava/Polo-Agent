package engine

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"time"

	"polo-agent/internal/agent"
	"polo-agent/internal/llm"
	"polo-agent/internal/mcp"
	"polo-agent/internal/protocol"
	"polo-agent/internal/skill"
	"polo-agent/internal/watch"
)

// ---- App 层用的小 API ----

// RunsOf 返回某会话的 Run 快照（UI 运行条）。
func (e *Engine) RunsOf(sessionID string) []map[string]any {
	sc := e.sessionOf(sessionID)
	if sc == nil {
		rows, err := e.st.ListRuns(sessionID)
		if err != nil {
			return nil
		}
		out := []map[string]any{}
		for _, r := range rows {
			out = append(out, map[string]any{
				"runId": r.ID, "goal": r.Goal, "state": r.State, "phase": r.Phase,
			})
		}
		return out
	}
	sc.mu.Lock()
	list := make([]*RunCtx, 0, len(sc.runs))
	for _, rc := range sc.runs {
		list = append(list, rc)
	}
	sc.mu.Unlock()
	out := []map[string]any{}
	for _, rc := range list {
		rc.mu.Lock()
		out = append(out, map[string]any{
			"runId": rc.Run.ID, "goal": rc.Run.Goal, "state": string(rc.Run.State),
			"phase": string(rc.Run.Phase), "turns": rc.Run.Budget.Turns,
			"elapsedMs": timeSinceMs(rc.Run.CreatedAt), "waiting": rc.waiting,
			"subAgents": len(rc.subs),
		})
		rc.mu.Unlock()
	}
	return out
}

// MCPManager2 返回具体的 mcp.Manager（App 层用）。
func (e *Engine) MCPManager2() *mcp.Manager { return e.mcp }

// Prefs2 返回具体偏好对象（App 层用）。
func (e *Engine) Prefs2() any {
	p := e.prefs.Get()
	return map[string]any{
		"ask_policy": p.AskPolicy, "objection_policy": p.ObjectionPolicy,
		"defaults": p.Defaults, "notes": p.Notes,
	}
}

// ClearPrefs 清空偏好（设置页用）。
func (e *Engine) ClearPrefs() error {
	if err := e.prefs.Clear(); err != nil {
		return err
	}
	return nil
}

// llmProvider 是 provider 的类型别名（避免 import 抖动）。
type llmProvider = llm.Provider

// SetProvider 在运行时替换 provider（重建 client）。
func (e *Engine) SetProvider(p llm.Provider) {
	e.llm.Provider = p
}

func timeSinceMs(t time.Time) int64 { return time.Since(t).Milliseconds() }

// ---- skill / mcp / watch 的文件层操作（App 用）----

// ImportSkillDir 导入一个目录。
func ImportSkillDir(skillDir, src, onConflict string) (*skill.ImportResult, error) {
	if onConflict == "" {
		return nil, fmt.Errorf("同名时请选择 overwrite / skip / rename（不静默覆盖）")
	}
	return skill.ImportDir(skillDir, src, "workspace", onConflict)
}

// ImportSkillZip 从 zip 导入。
func ImportSkillZip(skillDir, zipPath, onConflict string) (*skill.ImportResult, error) {
	if onConflict == "" {
		return nil, fmt.Errorf("同名时请选择 overwrite / skip / rename（不静默覆盖）")
	}
	return skill.ImportZip(skillDir, zipPath, onConflict)
}

// RemoveSkill 只删 .agent/.skill/<name>。
func RemoveSkill(skillDir, name string) error {
	if strings.ContainsAny(name, `/\`) || name == ".." || name == "" {
		return fmt.Errorf("非法 skill 名: %q", name)
	}
	dir := filepath.Join(skillDir, name)
	if _, err := os.Stat(dir); err != nil {
		return fmt.Errorf("没有这个 skill: %s", name)
	}
	return os.RemoveAll(dir)
}

// SaveMCP 写一个 mcp 配置（校验后落盘）。
func SaveMCP(mcpDir, cfgJSON string) error {
	var c mcp.Config
	if err := json.Unmarshal([]byte(cfgJSON), &c); err != nil {
		return fmt.Errorf("配置不是合法 JSON: %w", err)
	}
	if err := mcp.Validate(c); err != nil {
		return err
	}
	if c.Name == "" {
		return fmt.Errorf("缺少 name")
	}
	if strings.ContainsAny(c.Name, `/\`) || c.Name == ".." {
		return fmt.Errorf("name 不合法: %q", c.Name)
	}
	if err := os.MkdirAll(mcpDir, 0o755); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	return os.WriteFile(filepath.Join(mcpDir, c.Name+".json"), b, 0o644)
}

// RemoveMCP 删除一个 mcp 配置。
func RemoveMCP(mcpDir, name string) error {
	if strings.ContainsAny(name, `/\`) || name == ".." {
		return fmt.Errorf("name 不合法")
	}
	p := filepath.Join(mcpDir, name+".json")
	if _, err := os.Stat(p); err != nil {
		return fmt.Errorf("没有这个 MCP 配置: %s", name)
	}
	return os.Remove(p)
}

// SaveWatcher 从 JSON 写一个 watcher（UI 用）。
func SaveWatcher(e *Engine, watchJSON string) error {
	var w watch.Watcher
	if err := json.Unmarshal([]byte(watchJSON), &w); err != nil {
		return fmt.Errorf("不是合法 JSON: %w", err)
	}
	if w.Enabled == false {
		w.Enabled = true
	}
	return e.AddWatcher(w)
}

var _ = agent.SubTask{}
var _ = protocol.LaneTask

// HasActiveRuns 判断会话里是否还有 running / queued / awaiting_user 的 Run。
func (e *Engine) HasActiveRuns(sessionID string) bool {
	sc := e.sessionOf(sessionID)
	if sc == nil {
		return false
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	for _, rc := range sc.runs {
		rc.mu.Lock()
		st := rc.Run.State
		rc.mu.Unlock()
		if st == protocol.RunRunning || st == protocol.RunQueued || st == protocol.RunAwaitingUser || st == protocol.RunPaused {
			return true
		}
	}
	return false
}

// eventsOfType 返回某类事件（规则兜底判断模型是否已经给过路由决定）。
func (e *Engine) eventsOfType(typ protocol.EventType) []protocol.EventEnvelope {
	evs := e.bus.Replay(e.SessionID(), 0)
	out := []protocol.EventEnvelope{}
	for _, ev := range evs {
		if ev.Type == typ {
			out = append(out, ev)
		}
	}
	return out
}

// Observations 返回当前会话的观察记录（监听轨落库的那些）。
func (e *Engine) Observations(sessionID string, limit int) []map[string]any {
	rows, err := e.st.ListObservations(sessionID, limit)
	if err != nil {
		return []map[string]any{}
	}
	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		var paths []string
		_ = json.Unmarshal([]byte(r.PathsJSON), &paths)
		out = append(out, map[string]any{
			"id": r.ID, "watcherId": r.WatcherID, "type": r.Type,
			"summary": r.Summary, "events": r.Events, "paths": paths,
			"sink": r.Sink, "at": r.At, "createdAt": r.CreatedAt,
		})
	}
	return out
}

// DeleteObservation 删一条观察记录。
func (e *Engine) DeleteObservation(id string) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("observation id 为空")
	}
	return e.st.DeleteObservation(id)
}

// ClearObservations 清空当前会话的观察记录，返回删了几条。
func (e *Engine) ClearObservations(sessionID string) (int, error) {
	n, err := e.st.ClearObservations(sessionID)
	return int(n), err
}
