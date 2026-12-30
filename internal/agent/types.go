// Package agent 是 Agent 内核：一份 Agent 结构体 + 一份 AgentSpec（鸭子模式）。
// 主 Agent、子 Agent、对话轨共用同一份内核，区别只在 AgentSpec。
package agent

import (
	"context"
	"time"

	"polo-agent/internal/llm"
	"polo-agent/internal/protocol"
)

// Budget 是一轮预算（§9.5）。
type Budget struct {
	MaxTurns          int `json:"maxTurns"`
	MaxToolCalls      int `json:"maxToolCalls"`
	MaxTokens         int `json:"maxTokens"`
	MaxDurationSec    int `json:"maxDurationSec"`
	NoProgressLimit   int `json:"noProgressLimit"`
	// 运行时用量
	Turns     int `json:"turns"`
	ToolCalls int `json:"toolCalls"`
	Tokens    int `json:"tokens"`
	// AutoExtend 默认 false：耗尽后等用户点「继续」
	AutoExtend bool `json:"autoExtend"`
}

// DefaultBudget 返回默认每轮预算（§9.5）。
func DefaultBudget() Budget {
	return Budget{
		MaxTurns:        40,
		MaxToolCalls:    200,
		MaxTokens:       200000,
		MaxDurationSec:  600,
		NoProgressLimit: 3,
	}
}

// ChatBudget 是对话轨的小预算（每轮 ≤2 次 LLM 调用、≤8k tokens）。
func ChatBudget() Budget {
	return Budget{
		MaxTurns:        2,
		MaxToolCalls:    8,
		MaxTokens:       8000,
		MaxDurationSec:  60,
		NoProgressLimit: 3,
	}
}

// SubBudget 是子 Agent 的预算（12 轮 / 3 分钟）。
func SubBudget() Budget {
	return Budget{
		MaxTurns:        12,
		MaxToolCalls:    60,
		MaxTokens:       60000,
		MaxDurationSec:  180,
		NoProgressLimit: 3,
	}
}

// Exhausted 判断预算是否耗尽，返回原因（空=没耗尽）。
func (b *Budget) Exhausted(elapsed time.Duration) string {
	if b.MaxTurns > 0 && b.Turns >= b.MaxTurns {
		return "maxTurns"
	}
	if b.MaxToolCalls > 0 && b.ToolCalls >= b.MaxToolCalls {
		return "maxToolCalls"
	}
	if b.MaxTokens > 0 && b.Tokens >= b.MaxTokens {
		return "maxTokens"
	}
	if b.MaxDurationSec > 0 && elapsed >= time.Duration(b.MaxDurationSec)*time.Second {
		return "maxDuration"
	}
	return ""
}

// AgentSpec 是 Agent 的收窄配置（主/子/对话轨的区别只在这里）。
type AgentSpec struct {
	SystemPrompt string
	Tools        []string // 工具白名单（空 = 全部）
	Model        string
	Budget       Budget
	MaxTurns     int
	Timeout      time.Duration
	AllowSpawn   bool // 默认 false（深度 ≤ 1，D8）
	Role         protocol.Role
	// RequiresSelfCheck 决定是否设能力门禁（子 Agent 免检）。
	RequiresSelfCheck bool
	// AllowAskUser 决定能不能弹 ask_user / raise_objection 卡片（子 Agent 不能）。
	AllowAskUser bool
	// ContextWindow 是模型上下文窗口（0 = 不启用压缩）。
	ContextWindow int
	// MaxOutputTokens 是本次请求的 max_tokens（来自模型卡；0 = 用默认 4096）。
	MaxOutputTokens int
}

// Message 是 transcript 里的一条。
type Message struct {
	// Only used to reconstruct the provider request in memory.
	Continuation *llm.Continuation `json:"-"`
	RunSnapshot  string            `json:"-"`

	Role       string     `json:"role"` // system | user | assistant | tool
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"toolCalls,omitempty"`
	ToolCallID string     `json:"toolCallId,omitempty"`
	Name       string     `json:"name,omitempty"`
	// Tag 用于 UI 区分（如 "用户插话" / "[观察]"）
	Tag string `json:"tag,omitempty"`
}

// ToolCall 是内核视角的一次工具调用。
type ToolCall struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Args string `json:"args"` // 原始 JSON
}

// InboxItem 是投递给 Run 的一条消息（steer / observation / system）。
type InboxItem struct {
	Kind    string `json:"kind"` // steer | observation | system
	Content string `json:"content"`
	At      string `json:"at"`
	// Consumed 标记是否已在安全点被消费
	Consumed bool `json:"consumed"`
}

// RunState 是 Run 的状态。
type RunState = protocol.RunState

// Run 是一次任务执行单元。每个 Run 一个 goroutine、自己的 transcript / budget / ctx / inbox。
type Run struct {
	ID         string
	SessionID  string
	Goal       string
	State      RunState
	Phase      protocol.Phase
	Transcript []Message
	Inbox      []InboxItem
	Budget     Budget
	ParentID   string
	Lane       protocol.Lane
	Error      string
	CreatedAt  time.Time
	UpdatedAt  time.Time

	// 运行时（不落库）
	Ctx    context.Context    `json:"-"`
	Cancel context.CancelFunc `json:"-"`
}

// SelfCheck 是自问记录（§4.1 schema）。
type SelfCheck struct {
	Kind       string           `json:"kind"` // solve | answer | chat
	Skills     []SelfCheckMatch `json:"skills"`
	Candidates []SelfCheckCand  `json:"candidates"`
	MCPs       []SelfCheckMatch `json:"mcps"`
	Next       string           `json:"next"` // proceed | ask_user | object
}

// SelfCheckMatch 是命中的能力（name + why）。
type SelfCheckMatch struct {
	Name string `json:"name"`
	Why  string `json:"why"`
}

// SelfCheckCand 是被淘汰的候选（name + verdict + why）。
type SelfCheckCand struct {
	Name    string `json:"name"`
	Verdict string `json:"verdict"` // rejected | ...
	Why     string `json:"why"`
}

// Clarification 是反问卡的载荷（§4.2）。
type Clarification struct {
	ID            string             `json:"id"`
	Question      string             `json:"question"`
	Understanding string             `json:"understanding"`
	Options       []ClarifyOption    `json:"options"`
	Default       string             `json:"default"`
	Blocking      bool               `json:"blocking"`
}

// ClarifyOption 是一个选项（id + label + effect）。
type ClarifyOption struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Effect string `json:"effect"`
}

// Objection 是反驳卡载荷（§4.3）。
type Objection struct {
	ID            string   `json:"id"`
	Stance        string   `json:"stance"` // block | warn
	Headline      string   `json:"headline,omitempty"` // 反驳卡最前面那句高亮开场白
	Goal          string   `json:"goal"`
	Problem       string   `json:"problem"`
	Evidence      []string `json:"evidence"`
	Consequences  string   `json:"consequences"`
	Alternative   []string `json:"alternative"`
	Question      string   `json:"question"`
	Unverified    bool     `json:"unverified,omitempty"`
	ActionHash    string   `json:"actionHash"`
}

// CapabilityTools 是受 self_check 门禁约束的工具（§4.1）。
// 这些名字做前缀匹配：shell_* / mcp__* 也算。
var capabilityTools = map[string]bool{
	"fs_read": true, "fs_write": true, "fs_delete": true,
	"fs_list": true, "fs_search": true, "shell_exec": true,
	"shell_exec_background": true, "skill_read": true,
	"mcp_activate": true, "spawn_subagents": true, "parallel": true, "run_parallel": true,
}

// IsCapabilityTool 判断工具是否是能力工具（受 self_check 门禁）。
func IsCapabilityTool(name string) bool {
	if capabilityTools[name] {
		return true
	}
	if len(name) > 5 && name[:5] == "mcp__" {
		return true
	}
	if len(name) > 6 && name[:6] == "shell_" {
		// shell_job_output / shell_job_kill 是控制类，不算能力
		if name == "shell_job_output" || name == "shell_job_kill" {
			return false
		}
		return true
	}
	return false
}

// SelfCheckRequiredError 是门禁错误 JSON。
const SelfCheckRequiredJSON = `{"error":"SELF_CHECK_REQUIRED","message":"先调用 self_check 记录自问结论"}`

// SelfCheckInvalidJSON 是 candidates 校验失败的错误 JSON。
const SelfCheckInvalidJSON = `{"error":"SELF_CHECK_INVALID","message":"索引非空但 skills 为空时，candidates 至少要有一条被淘汰的候选（含 why）"}`

// ReadOnlyModeJSON 是子 Agent 越权的错误。
func ReadOnlyModeJSON(tool string) string {
	return `{"error":"READONLY_MODE","message":"子 Agent 不能调用 ` + tool + `"}`
}
