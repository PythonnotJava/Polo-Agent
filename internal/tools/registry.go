// Package tools 是 Harness 工具层：注册表契约 + 内置工具。
// 工具本身不判断门禁与审批（那是 agent 引擎的职责），但声明 Class / RequiresApproval。
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
)

// Spec 是工具的静态声明。
type Spec struct {
	Name             string          `json:"name"`
	Description      string          `json:"description"`
	Parameters       json.RawMessage `json:"parameters"` // JSON Schema, type=object
	RequiresApproval bool            `json:"requiresApproval"`
	ParallelSafe     bool            `json:"parallelSafe"`
	ReadOnly         bool            `json:"readOnly"`
	Class            string          `json:"class"` // capability | control
}

// Call 是一次工具调用。
type Call struct {
	SessionID string         `json:"-"` // 由运行时填写，不接受模型指定
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Args      map[string]any `json:"args"`
}

// Result 是工具执行结果。Content 一律文本；结构化内容用 JSON 字符串。
type Result struct {
	OK      bool   `json:"ok"`
	Content string `json:"content"`
}

// Tool 是工具实现。
type Tool interface {
	ID() string // 如 "builtin.fs.read"
	Spec() Spec
	Execute(ctx context.Context, call Call) Result
}

// Registry 是工具注册表。
type Registry interface {
	Register(Tool)
	Definitions() []Spec
	Execute(ctx context.Context, call Call) Result
	RequiresApproval(name string) bool
	IsParallelSafe(name string) bool
	SpecOf(name string) (Spec, bool)
}

// MemRegistry 是 Registry 的内存实现。
type MemRegistry struct {
	mu    sync.RWMutex
	tools map[string]Tool
	order []string
	// Filter 若非空，则 Definitions 只返回它允许的工具（子 Agent 白名单用）。
	Filter func(name string) bool
	// UnknownHint 当有未知工具时拼进错误里。
	UnknownHint string
}

// NewRegistry 建一个空注册表。
func NewRegistry() *MemRegistry {
	return &MemRegistry{tools: map[string]Tool{}}
}

// Register 实现 Registry。
func (r *MemRegistry) Register(t Tool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	name := t.Spec().Name
	if _, ok := r.tools[name]; !ok {
		r.order = append(r.order, name)
	}
	r.tools[name] = t
}

// SpecOf 实现 Registry。
func (r *MemRegistry) SpecOf(name string) (Spec, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.tools[name]
	if !ok {
		return Spec{}, false
	}
	return t.Spec(), true
}

// Definitions 实现 Registry（给 LLM 的 tools）。
func (r *MemRegistry) Definitions() []Spec {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Spec, 0, len(r.order))
	for _, n := range r.order {
		if r.Filter != nil && !r.Filter(n) {
			continue
		}
		if t, ok := r.tools[n]; ok {
			out = append(out, t.Spec())
		}
	}
	return out
}

// Names 返回注册的全部工具名（排序）。
func (r *MemRegistry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, len(r.order))
	copy(out, r.order)
	sort.Strings(out)
	return out
}

// Execute 实现 Registry。未知工具 → UNKNOWN_TOOL + 可用列表。
func (r *MemRegistry) Execute(ctx context.Context, call Call) Result {
	r.mu.RLock()
	t, ok := r.tools[call.Name]
	filter := r.Filter
	r.mu.RUnlock()
	if !ok {
		return ErrorResult("UNKNOWN_TOOL", fmt.Sprintf("未知工具 %q", call.Name), "可用工具: "+joinNames(r, filter))
	}
	if filter != nil && !filter(call.Name) {
		return ErrorResult("READONLY_MODE", fmt.Sprintf("子 Agent 不能调用 %s", call.Name), "子 Agent 只允许只读工具")
	}
	// panic 兜底 → TOOL_EXECUTION_FAILED
	defer func() {
		// 注意：这里用命名返回值无法拦 recover，改用包装函数。
	}()
	return r.execSafe(ctx, t, call)
}

func (r *MemRegistry) execSafe(ctx context.Context, t Tool, call Call) (res Result) {
	defer func() {
		if rec := recover(); rec != nil {
			res = ErrorResult("TOOL_EXECUTION_FAILED", fmt.Sprintf("工具 %s panic: %v", call.Name, rec), "这是工具实现的问题，换个方法或报告用户")
		}
	}()
	if call.Args == nil {
		call.Args = map[string]any{}
	}
	return t.Execute(ctx, call)
}

// RequiresApproval 实现 Registry。
func (r *MemRegistry) RequiresApproval(name string) bool {
	if s, ok := r.SpecOf(name); ok {
		return s.RequiresApproval
	}
	return false
}

// IsParallelSafe 实现 Registry。
func (r *MemRegistry) IsParallelSafe(name string) bool {
	if s, ok := r.SpecOf(name); ok {
		return s.ParallelSafe
	}
	return false
}

func joinNames(r *MemRegistry, filter func(string) bool) string {
	names := []string{}
	for _, n := range r.Names() {
		if filter != nil && !filter(n) {
			continue
		}
		names = append(names, n)
	}
	s := ""
	for i, n := range names {
		if i > 0 {
			s += ", "
		}
		s += n
	}
	return s
}

// ---- 错误 JSON（统一格式） ----

// ErrorResult 生成统一错误 JSON：{"error":"CODE","message":"…","hint":"…"}。
func ErrorResult(code, message, hint string) Result {
	m := map[string]string{"error": code, "message": message}
	if hint != "" {
		m["hint"] = hint
	}
	b, _ := json.Marshal(m)
	return Result{OK: false, Content: string(b)}
}

// OKResult 生成成功结果。
func OKResult(content string) Result { return Result{OK: true, Content: content} }

// JSONResult 把任意值序列化成 JSON 作为成功结果。
func JSONResult(v any) Result {
	b, err := json.Marshal(v)
	if err != nil {
		return ErrorResult("TOOL_EXECUTION_FAILED", err.Error(), "")
	}
	return Result{OK: true, Content: string(b)}
}

// ErrorCodeOf 从结果内容里取出错误码（测试断言用）。
func ErrorCodeOf(content string) string {
	var m map[string]any
	if err := json.Unmarshal([]byte(content), &m); err != nil {
		return ""
	}
	if s, ok := m["error"].(string); ok {
		return s
	}
	return ""
}
