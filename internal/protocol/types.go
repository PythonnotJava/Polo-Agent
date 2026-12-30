// Package protocol 定义事件与命令的 JSON 类型，是 Go 与 TS 之间的单一事实源。
// 修改本包后请运行：go generate ./internal/protocol
package protocol

import "encoding/json"

//go:generate go run ./tsgen

// Lane 是消息/事件所属的轨道。
type Lane string

const (
	LaneChat  Lane = "chat"  // L0 对话轨：常驻、随时可答
	LaneTask  Lane = "task"  // L1 任务轨：0..N 个 Run
	LaneWatch Lane = "watch" // L2 监听轨：Go watcher，不耗 LLM
)

// EventType 是事件信封的 type 字段取值。
type EventType string

const (
	EvWorkspaceOpened EventType = "workspace.opened"
	EvSessionCreated  EventType = "session.created"
	EvSessionUpdated  EventType = "session.updated"

	EvMessageDelta     EventType = "message.delta"
	EvMessageCompleted EventType = "message.completed"
	EvThoughtDelta     EventType = "thought.delta"
	EvThinkingStarted  EventType = "thinking.started"
	EvThinkingDone     EventType = "thinking.done"
	EvModelRecovery    EventType = "model.recovery"

	EvRouteDecided    EventType = "route.decided"
	EvRouteOverridden EventType = "route.overridden"

	EvRunCreated EventType = "run.created"
	EvRunState   EventType = "run.state"
	EvRunSteered EventType = "run.steered"

	EvSelfCheckRecorded EventType = "selfcheck.recorded"
	EvPhaseChanged      EventType = "phase.changed"

	EvToolCall           EventType = "tool.call"
	EvToolResult         EventType = "tool.result"
	EvApprovalRequested  EventType = "approval.requested"
	EvApprovalResolved   EventType = "approval.resolved"
	EvClarificationAsked EventType = "clarification.requested"
	EvClarificationDone  EventType = "clarification.answered"
	EvObjectionRaised    EventType = "objection.raised"
	EvObjectionResolved  EventType = "objection.resolved"

	EvSubAgentSpawned   EventType = "subagent.spawned"
	EvSubAgentUpdated   EventType = "subagent.updated"
	EvSubAgentFinished  EventType = "subagent.finished"
	EvObservationRaised EventType = "observation.raised"
	EvWatcherFired      EventType = "watcher.fired"

	EvBudgetUpdated EventType = "budget.updated"
	EvTurnFinished  EventType = "turn.finished"
	EvLeaseAcquired EventType = "lease.acquired"
	EvLeaseReleased EventType = "lease.released"
	EvError         EventType = "error"
)

// RunState 是 Run 的生命周期状态。
type RunState string

const (
	RunQueued       RunState = "queued"
	RunRunning      RunState = "running"
	RunPaused       RunState = "paused"
	RunAwaitingUser RunState = "awaiting_user"
	RunDone         RunState = "done"
	RunCancelled    RunState = "cancelled"
	RunError        RunState = "error"
	RunInterrupted  RunState = "interrupted"
)

// Phase 是 Run 内部的状态机阶段。
type Phase string

const (
	PhaseIdle       Phase = "IDLE"
	PhaseSelfCheck  Phase = "SELF_CHECK"
	PhaseClarifying Phase = "CLARIFYING"
	PhaseObjecting  Phase = "OBJECTING"
	PhaseActing     Phase = "ACTING"
	PhaseDone       Phase = "DONE"
	PhaseError      Phase = "ERROR"
)

// Disposition 是对话轨对一条用户消息的路由处置。
type Disposition string

const (
	DispAnswerNow Disposition = "answer_now"
	DispChat      Disposition = "chat"
	DispSteer     Disposition = "steer"
	DispInterject Disposition = "interject"
	DispNewRun    Disposition = "new_run"
	DispQueue     Disposition = "queue"
	DispClarify   Disposition = "clarify"
)

// ToolClass 区分能力工具与控制工具（只有能力工具受 self_check 门禁约束）。
type ToolClass string

const (
	ClassCapability ToolClass = "capability"
	ClassControl    ToolClass = "control"
)

// Role 是 AgentSpec 的角色（同一内核的三种实例）。
type Role string

const (
	RoleMain Role = "main"
	RoleSub  Role = "sub"
	RoleChat Role = "chat"
)

// EventEnvelope 是 Go → UI 的事件信封。
type EventEnvelope struct {
	Seq       int64           `json:"seq"`
	TS        string          `json:"ts"`
	SessionID string          `json:"sessionId"`
	Lane      Lane            `json:"lane"`
	RunID     string          `json:"runId,omitempty"`
	Type      EventType       `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}
