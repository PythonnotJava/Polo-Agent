// tsgen 从 internal/protocol 生成 web/src/protocol.ts（单一事实源）。
// 运行：go generate ./internal/protocol
package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"polo-agent/internal/protocol"
)

func main() {
	out := filepath.Join("..", "..", "web", "src", "protocol.ts")
	var b bytes.Buffer
	b.WriteString(`// 本文件由 go generate ./internal/protocol 自动生成 —— 不要手改。
// 单一事实源在 internal/protocol（Go）。CI 会断言两者不漂移。

export type Lane = 'chat' | 'task' | 'watch';

export type EventType =
`)
	for _, ev := range protocol.EventTypes() {
		b.WriteString(fmt.Sprintf("  | '%s'\n", ev))
	}
	b.WriteString(`;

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
`)
	for _, c := range protocol.CommandNames() {
		ident := toIdent(c)
		b.WriteString(fmt.Sprintf("  %s: '%s',\n", ident, c))
	}
	b.WriteString("} as const;\n\nexport type CommandName = (typeof COMMANDS)[keyof typeof COMMANDS];\n")

	// 事件类型常量（便于 UI 里 by-type 比较）
	b.WriteString("\nexport const EVENTS = {\n")
	for _, ev := range protocol.EventTypes() {
		b.WriteString(fmt.Sprintf("  %s: '%s',\n", toEventIdent(string(ev)), ev))
	}
	b.WriteString("} as const;\n")

	// 内联的 JSON 类型（与 Go 侧 struct 对齐，手写但由测试兜底）
	b.WriteString(`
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
`)
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "tsgen:", err)
		os.Exit(1)
	}
	if err := os.WriteFile(out, b.Bytes(), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "tsgen:", err)
		os.Exit(1)
	}
	fmt.Println("tsgen: 已生成", out)
}

// toIdent 把 "workspace.open" 转成 "workspaceOpen"。
func toIdent(s string) string {
	parts := strings.FieldsFunc(s, func(r rune) bool { return r == '.' || r == '-' || r == '_' })
	for i := 1; i < len(parts); i++ {
		parts[i] = strings.ToUpper(parts[i][:1]) + parts[i][1:]
	}
	return strings.Join(parts, "")
}

// toEventIdent 把 "selfcheck.recorded" 转成 "SELFCHECK_RECORDED"。
func toEventIdent(s string) string {
	s = strings.ReplaceAll(s, ".", "_")
	s = strings.ReplaceAll(s, "-", "_")
	return strings.ToUpper(s)
}
