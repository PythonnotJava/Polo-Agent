package protocol

// 命令名（UI → Go）。commands.go 是唯一列表，tsgen 会把它生成到 protocol.ts。
const (
	CmdWorkspaceOpen  = "workspace.open"
	CmdSessionCreate  = "session.create"
	CmdSessionList    = "session.list"
	CmdMessageSend    = "message.send"
	CmdRunCancel      = "run.cancel"
	CmdRunPause       = "run.pause"
	CmdRunResume      = "run.resume"
	CmdRouteOverride  = "route.override"
	CmdApprovalReply  = "approval.respond"
	CmdClarifyAnswer  = "clarification.answer"
	CmdObjectionRes   = "objection.resolve"
	CmdSkillImport    = "skill.import"
	CmdSkillRemove    = "skill.remove"
	CmdSkillRefresh   = "skill.refresh"
	CmdMCPSave        = "mcp.save"
	CmdMCPRemove      = "mcp.remove"
	CmdMCPTest        = "mcp.test"
	CmdWatchSave      = "watch.save"
	CmdWatchRemove    = "watch.remove"
	CmdPrefSet        = "pref.set"
	CmdSettingsGet    = "settings.get"
	CmdSettingsSet    = "settings.set"
)

// CommandNames 返回全部命令名，供校验与生成使用。
func CommandNames() []string {
	return []string{
		CmdWorkspaceOpen, CmdSessionCreate, CmdSessionList, CmdMessageSend,
		CmdRunCancel, CmdRunPause, CmdRunResume, CmdRouteOverride,
		CmdApprovalReply, CmdClarifyAnswer, CmdObjectionRes,
		CmdSkillImport, CmdSkillRemove, CmdSkillRefresh,
		CmdMCPSave, CmdMCPRemove, CmdMCPTest,
		CmdWatchSave, CmdWatchRemove, CmdPrefSet,
		CmdSettingsGet, CmdSettingsSet,
	}
}

// EventTypes 返回全部事件类型。
func EventTypes() []EventType {
	return []EventType{
		EvWorkspaceOpened, EvSessionCreated, EvSessionUpdated,
		EvMessageDelta, EvMessageCompleted, EvThoughtDelta,
		EvThinkingStarted, EvThinkingDone, EvModelRecovery,
		EvRouteDecided, EvRouteOverridden,
		EvRunCreated, EvRunState, EvRunSteered,
		EvSelfCheckRecorded, EvPhaseChanged,
		EvToolCall, EvToolResult, EvApprovalRequested, EvApprovalResolved,
		EvClarificationAsked, EvClarificationDone, EvObjectionRaised, EvObjectionResolved,
		EvSubAgentSpawned, EvSubAgentUpdated, EvSubAgentFinished,
		EvObservationRaised, EvWatcherFired,
		EvBudgetUpdated, EvTurnFinished, EvLeaseAcquired, EvLeaseReleased, EvError,
	}
}
