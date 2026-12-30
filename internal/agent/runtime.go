package agent

import (
	"context"

	"polo-agent/internal/llm"
	"polo-agent/internal/protocol"
	"polo-agent/internal/tools"
)

// ApprovalOutcome 是一次审批的结果。
type ApprovalOutcome struct {
	Decision string // approve | reject | always
	ID       string
}

// ClarifyAnswer 是用户对反问卡的回答。
type ClarifyAnswer struct {
	OptionID string
	Text     string
}

// ObjectionDecision 将用户方案与显式授权分开。
type ObjectionDecision struct {
	Choice string // accept | override | custom | warn
	Text   string
}

// SubTask 是派生子 Agent 的载荷（§8，自包含）。
type SubTask struct {
	Task        string `json:"task"`
	Context     string `json:"context"`
	Constraints string `json:"constraints"`
	Deliverable string `json:"deliverable"`
	Acceptance  string `json:"acceptance"`
}

// SubEvidence 是一条证据。
type SubEvidence struct {
	Path  string `json:"path"`
	Line  int    `json:"line"`
	Quote string `json:"quote"`
}

// SubResult 是子 Agent 的返回。
type SubResult struct {
	Task       string        `json:"task"`
	OK         bool          `json:"ok"`
	Summary    string        `json:"summary"`
	Evidence   []SubEvidence `json:"evidence"`
	Flags      []SubFlag     `json:"flags,omitempty"`
	Turns      int           `json:"turns"`
	DurationMs int64         `json:"durationMs"`
	Error      string        `json:"error,omitempty"`
}

// SubFlag 是子 Agent 遇到歧义/硬伤时返回的标记（它不能弹卡片）。
type SubFlag struct {
	Type    string `json:"type"` // clarification | objection
	Message string `json:"message"`
}

// Runtime 是内核调用外界的接口（由 engine 实现）。
// 内核不直接碰 store / eventbus / leases，全走这里。
type Runtime interface {
	SessionID() string
	WorkspaceRoot() string

	// Emit 推事件（lane/runId 由内核给）。
	Emit(lane protocol.Lane, runID string, typ protocol.EventType, payload any)

	// RequestApproval 请求审批；阻塞到用户回应或 ctx 取消。
	RequestApproval(ctx context.Context, runID, callID, tool string, args map[string]any, spec tools.Spec, isMCP bool, mcpReadOnly bool) (ApprovalOutcome, error)

	// AskUser 弹反问卡；blocking=true 时阻塞。返回用户选择。
	AskUser(ctx context.Context, runID string, c Clarification) (ClarifyAnswer, error)

	// RaiseObjection 弹反驳卡；stance=block 时阻塞。
	RaiseObjection(ctx context.Context, runID string, o Objection) (ObjectionDecision, error)

	// LeaseWrite 申请 path lease（写路径互斥，§5.7）。
	LeaseWrite(runID, relPath string) (release func(), owner string, ok bool)

	// LockShell 申请工作区级 shell 互斥锁。
	LockShell(runID string) (release func(), owner string, ok bool)

	// SkillBody 读 skill 正文（命中后才会调）。
	SkillBody(name string) (body string, chars int, err error)

	// SkillIndexNames 返回索引里合法 skill 的名字（自问 candidates 校验用）。
	SkillIndexNames() []string

	// ActivateMCP 连接并返回工具定义（注入下一轮）。
	ActivateMCP(ctx context.Context, name string) (defs []llm.ToolDef, err error)

	// MCPToolDefs 返回已激活的 MCP 工具定义。
	MCPToolDefs() []llm.ToolDef

	// SpawnSubAgents 派生子 Agent（engine 负责并发上限/超时/取消级联）。
	SpawnSubAgents(ctx context.Context, runID string, tasks []SubTask) []SubResult

	// RecordSelfCheck 落一条自问记录（并推事件）。
	RecordSelfCheck(runID string, sc SelfCheck) error

	// PrefsAskNever / PrefsObjectionNever 判断偏好是否降级。
	PrefsAskNever() bool
	PrefsObjectionNever() bool

	// ObjectionSeen 判断同一 (runId, actionHash) 是否已反驳过（§4.3）。
	ObjectionSeen(runID, actionHash string) bool

	// MarkObjection 记录一次反驳（去重用）。
	MarkObjection(runID, actionHash, stance string) string

	// ConsumeApprovalGrant 检查「仍然我的」是否已对该 actionHash 授权（不再弹审批）。
	ConsumeApprovalGrant(runID, actionHash string) bool

	// SyncTranscript 把内核的 transcript 同步回 Run（UI/测试可实时看到）。
	SyncTranscript(runID string, ms []Message)

	// SafePoint 在安全点取 inbox 里的待消费消息（steer / observation），
	// 并返回是否发生了 interject（需要重新规划）。
	SafePoint(ctx context.Context, runID string) ([]InboxItem, bool)

	// ToolDefs 返回当前轮可用的工具定义（含已激活 MCP 工具）。
	ToolDefs(runID string) []llm.ToolDef

	// ExecuteTool 执行一个工具（engine 负责租约/审批/门禁之外的实际调用与落库）。
	ExecuteTool(ctx context.Context, runID string, call tools.Call) tools.Result

	// PathExists 判断工作区相对路径是否已存在（fs_write 覆盖判定）。
	PathExists(rel string) bool

	// ToolAccess 返回调度所需的资源范围，不授予执行权限。
	ToolAccess(name string, args map[string]any) tools.Access

	// RunParallel 运行显式提交的一批工具调用。
	// 返回 (结果文本, outcome)；outcome 语义同 runOne 的第二个返回值。
	RunParallel(ctx context.Context, runID, callID string, args map[string]any) (string, string)
}
