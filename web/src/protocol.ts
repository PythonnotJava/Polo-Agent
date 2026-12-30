// 本文件由 go generate ./internal/protocol 自动生成 —— 不要手改。
// 单一事实源在 internal/protocol（Go）。CI 会断言两者不漂移。

export type Lane = 'chat' | 'task' | 'watch';

export type EventType =
  | 'workspace.opened'
  | 'session.created'
  | 'session.updated'
  | 'message.delta'
  | 'message.completed'
  | 'thought.delta'
  | 'thinking.started'
  | 'thinking.done'
  | 'model.recovery'
  | 'route.decided'
  | 'route.overridden'
  | 'run.created'
  | 'run.state'
  | 'run.steered'
  | 'selfcheck.recorded'
  | 'phase.changed'
  | 'tool.call'
  | 'tool.result'
  | 'approval.requested'
  | 'approval.resolved'
  | 'clarification.requested'
  | 'clarification.answered'
  | 'objection.raised'
  | 'objection.resolved'
  | 'subagent.spawned'
  | 'subagent.updated'
  | 'subagent.finished'
  | 'observation.raised'
  | 'watcher.fired'
  | 'budget.updated'
  | 'turn.finished'
  | 'lease.acquired'
  | 'lease.released'
  | 'error'
;

export type RunState =
  | 'queued'
  | 'running'
  | 'paused'
  | 'awaiting_user'
  | 'done'
  | 'cancelled'
  | 'error'
  | 'interrupted';

export type Phase =
  | 'IDLE'
  | 'SELF_CHECK'
  | 'CLARIFYING'
  | 'OBJECTING'
  | 'ACTING'
  | 'DONE'
  | 'ERROR';

export type Disposition =
  | 'answer_now'
  | 'chat'
  | 'steer'
  | 'interject'
  | 'new_run'
  | 'queue'
  | 'clarify';

export type ToolClass = 'capability' | 'control';

export interface EventEnvelope {
  seq: number;
  ts: string;
  sessionId: string;
  lane: Lane;
  runId?: string;
  type: EventType;
  payload: unknown;
}

// 命令名（UI → Go）
export const COMMANDS = {
  workspaceOpen: 'workspace.open',
  sessionCreate: 'session.create',
  sessionList: 'session.list',
  messageSend: 'message.send',
  runCancel: 'run.cancel',
  runPause: 'run.pause',
  runResume: 'run.resume',
  routeOverride: 'route.override',
  approvalRespond: 'approval.respond',
  clarificationAnswer: 'clarification.answer',
  objectionResolve: 'objection.resolve',
  skillImport: 'skill.import',
  skillRemove: 'skill.remove',
  skillRefresh: 'skill.refresh',
  mcpSave: 'mcp.save',
  mcpRemove: 'mcp.remove',
  mcpTest: 'mcp.test',
  watchSave: 'watch.save',
  watchRemove: 'watch.remove',
  prefSet: 'pref.set',
  settingsGet: 'settings.get',
  settingsSet: 'settings.set',
} as const;

export type CommandName = (typeof COMMANDS)[keyof typeof COMMANDS];

export const EVENTS = {
  WORKSPACE_OPENED: 'workspace.opened',
  SESSION_CREATED: 'session.created',
  SESSION_UPDATED: 'session.updated',
  MESSAGE_DELTA: 'message.delta',
  MESSAGE_COMPLETED: 'message.completed',
  THOUGHT_DELTA: 'thought.delta',
  THINKING_STARTED: 'thinking.started',
  THINKING_DONE: 'thinking.done',
  MODEL_RECOVERY: 'model.recovery',
  ROUTE_DECIDED: 'route.decided',
  ROUTE_OVERRIDDEN: 'route.overridden',
  RUN_CREATED: 'run.created',
  RUN_STATE: 'run.state',
  RUN_STEERED: 'run.steered',
  SELFCHECK_RECORDED: 'selfcheck.recorded',
  PHASE_CHANGED: 'phase.changed',
  TOOL_CALL: 'tool.call',
  TOOL_RESULT: 'tool.result',
  APPROVAL_REQUESTED: 'approval.requested',
  APPROVAL_RESOLVED: 'approval.resolved',
  CLARIFICATION_REQUESTED: 'clarification.requested',
  CLARIFICATION_ANSWERED: 'clarification.answered',
  OBJECTION_RAISED: 'objection.raised',
  OBJECTION_RESOLVED: 'objection.resolved',
  SUBAGENT_SPAWNED: 'subagent.spawned',
  SUBAGENT_UPDATED: 'subagent.updated',
  SUBAGENT_FINISHED: 'subagent.finished',
  OBSERVATION_RAISED: 'observation.raised',
  WATCHER_FIRED: 'watcher.fired',
  BUDGET_UPDATED: 'budget.updated',
  TURN_FINISHED: 'turn.finished',
  LEASE_ACQUIRED: 'lease.acquired',
  LEASE_RELEASED: 'lease.released',
  ERROR: 'error',
} as const;

export interface SelfCheckMatch { name: string; why: string }
export interface SelfCheckCand { name: string; verdict: string; why: string }
export interface SelfCheck {
  kind: 'solve' | 'answer' | 'chat';
  skills: SelfCheckMatch[];
  candidates: SelfCheckCand[];
  mcps: SelfCheckMatch[];
  next: 'proceed' | 'ask_user' | 'object';
}

export interface ClarifyOption { id: string; label: string; effect?: string }
export interface ClarificationCard {
  clarificationId: string;
  question: string;
  understanding: string;
  options: ClarifyOption[];
  default?: string;
  blocking?: boolean;
  runId?: string;
  routeClarify?: boolean;
}

export interface ObjectionCard {
  objectionId: string;
  stance: 'block' | 'warn';
  headline?: string;
  goal: string;
  problem: string;
  evidence: string[];
  consequences: string;
  alternative: string[];
  question: string;
  actionHash?: string;
  unverified?: boolean;
  runId?: string;
}

export interface ApprovalRequest {
  approvalId: string;
  callId?: string;
  tool: string;
  args: Record<string, unknown>;
  diff?: string;
  runId?: string;
  irreversible?: boolean;
}

export interface Budget {
  maxTurns: number; maxToolCalls: number; maxTokens: number;
  maxDurationSec: number; noProgressLimit: number;
  turns: number; toolCalls: number; tokens: number; autoExtend?: boolean;
}

export interface RunInfo {
  toolProgress?: { active: number; completed: number; failed: number; latest: string };
  runId: string; goal: string; state: RunState; phase?: Phase;
  turns?: number; elapsedMs?: number; waiting?: string; subAgents?: number;
}

export interface ObservationCard {
  id?: string;
  watcherId: string; type: string; summary: string;
  events: number; paths?: string[]; sink?: string; at?: string;
}

export interface WorkspaceInfo {
  root: string; id: string; agentDir: string; statePath: string;
  interrupted?: number; unknownToolCalls?: number;
}

export interface SkillEntry {
  name: string; description: string; whenToUse?: string; bodyChars: number;
  updatedAt: string; valid: boolean; error?: string; source: string; path: string;
}

export interface WatcherConfig {
  id: string; type: 'file' | 'schedule' | 'mcp'; path?: string;
  events?: string[]; debounceMs?: number; sink: string;
  server?: string; kind?: string; everyMs?: number; rrule?: string; enabled?: boolean;
}

/** 落库的一条观察记录（监听轨产出，可在监听页删掉）。 */
export interface ObservationRow {
  id: string; watcherId: string; type: string; summary: string;
  events: number; paths?: string[]; sink?: string; at?: string; createdAt?: string;
}
