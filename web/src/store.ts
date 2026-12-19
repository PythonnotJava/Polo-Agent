// Zustand store：把事件流折成 UI 状态。业务判断都在 Go，这里只做渲染与命令转发。

import { create } from 'zustand';
import type {
  ApprovalRequest,
  ClarificationCard,
  EventEnvelope,
  ObjectionCard,
  ObservationCard,
  RunInfo,
  SelfCheck,
  WatcherConfig,
  WorkspaceInfo,
} from './protocol';

export interface ObservationRow {
  id: string; watcherId: string; type: string; summary: string;
  events: number; paths?: string[]; sink?: string; at?: string; createdAt?: string;
}

export type FeedItem =
  | { kind: 'msg'; id: string; role: 'user' | 'assistant'; content: string; lane?: string; runId?: string; tag?: string }
  | { kind: 'selfcheck'; id: string; sc: SelfCheck; runId?: string }
  | { kind: 'clarification'; id: string; card: ClarificationCard; answer?: string }
  | { kind: 'objection'; id: string; card: ObjectionCard; choice?: 'accept' | 'override' }
  | { kind: 'approval'; id: string; req: ApprovalRequest; decision?: string }
  | { kind: 'observation'; id: string; obs: ObservationCard }
  | { kind: 'route'; id: string; disposition: string; runId?: string; reason?: string; by?: string }
  | { kind: 'run_done'; id: string; runId: string; content: string }
  | { kind: 'retry'; id: string; attempt: number; message: string }
  | { kind: 'error'; id: string; message: string };

interface State {
  workspace: WorkspaceInfo | null;
  providerNote: string;
  theme: 'retro' | 'terminal';
  /** 最近用过的工作区路径（弹窗里给快捷建议） */
  recentWorkspaces: string[];
  sessionId: string;
  sessions: { id: string; title: string }[];
  feed: FeedItem[];
  runs: Record<string, RunInfo>;
  subAgents: Record<string, any[]>;
  loadedSkills: string[];
  activatedMCP: string[];
  lastSelfCheck: SelfCheck | null;
  watchers: WatcherConfig[];
  observations: ObservationRow[];
  prefs: any;
  settings: any;
  lastSeq: number;
  drawerRunId: string | null;
  rightCollapsed: boolean;
  busy: boolean;
  /** 正在等模型回话（thinking.started 之后、thinking.done 之前） */
  thinking: boolean;
  /** 这一轮 LLM 调用已耗时（毫秒，由 UI 每秒自增；真值以 thinking.done 为准） */
  thinkingMs: number;
  /** 上一轮思考耗时（毫秒），用于「思考 N 秒」的落定展示 */
  lastThinkMs: number;
  setWorkspace: (w: WorkspaceInfo | null) => void;
  setProviderNote: (n: string) => void;
  setTheme: (t: 'retro' | 'terminal') => void;
  rememberWorkspace: (dir: string) => void;
  setSession: (id: string) => void;
  setWatchers: (w: WatcherConfig[]) => void;
  setObservations: (o: ObservationRow[]) => void;
  setPrefs: (p: any) => void;
  setSettings: (s: any) => void;
  setDrawerRun: (id: string | null) => void;
  toggleRight: () => void;
  setBusy: (b: boolean) => void;
  startThinking: () => void;
  tickThinking: () => void;
  stopThinking: (ms: number) => void;
  pushFeed: (item: FeedItem) => void;
  applyEvent: (ev: EventEnvelope) => void;
  answerClarificationLocal: (id: string, answer: string) => void;
  resolveObjectionLocal: (id: string, choice: 'accept' | 'override') => void;
  resolveApprovalLocal: (id: string, decision: string) => void;
  reset: () => void;
}

let feedSeq = 0;
const nextId = (p: string) => `${p}-${++feedSeq}`;

export const useStore = create<State>((set, get) => ({
  workspace: null,
  providerNote: '',
  theme: 'retro',
  recentWorkspaces: [],
  sessionId: '',
  sessions: [],
  feed: [],
  runs: {},
  subAgents: {},
  loadedSkills: [],
  activatedMCP: [],
  lastSelfCheck: null,
  watchers: [],
  observations: [],
  prefs: null,
  settings: null,
  lastSeq: 0,
  drawerRunId: null,
  rightCollapsed: false,
  busy: false,
  thinking: false,
  thinkingMs: 0,
  lastThinkMs: 0,

  setWorkspace: (w) => set({ workspace: w }),
  setProviderNote: (n) => set({ providerNote: n }),
  setTheme: (t) => set({ theme: t }),
  rememberWorkspace: (dir) =>
    set((s) => {
      const list = [dir, ...s.recentWorkspaces.filter((x) => x !== dir)].slice(0, 8);
      try {
        localStorage.setItem('polo.recentWorkspaces', JSON.stringify(list));
      } catch {
        /* ignore */
      }
      return { recentWorkspaces: list };
    }),
  setSession: (id) => set({ sessionId: id }),
  setWatchers: (w) => set({ watchers: w }),
  setObservations: (o) => set({ observations: o }),
  setPrefs: (p) => set({ prefs: p }),
  setSettings: (s) => set({ settings: s }),
  setDrawerRun: (id) => set({ drawerRunId: id }),
  toggleRight: () => set((s) => ({ rightCollapsed: !s.rightCollapsed })),
  setBusy: (b) => set({ busy: b }),

  startThinking: () => set({ thinking: true, thinkingMs: 0 }),
  tickThinking: () => set((st) => ({ thinkingMs: st.thinkingMs + 200 })),
  stopThinking: (ms) => set({ thinking: false, thinkingMs: 0, lastThinkMs: ms > 0 ? ms : 0 }),

  pushFeed: (item) =>
    set((s) => {
      // 同类卡片按 id 去重（重放时可能重复）
      if (s.feed.some((f) => f.kind === item.kind && f.id === item.id)) return s;
      return { feed: [...s.feed, item] };
    }),

  answerClarificationLocal: (id, answer) =>
    set((s) => ({
      feed: s.feed.map((f) =>
        f.kind === 'clarification' && f.id === id ? { ...f, answer } : f,
      ),
    })),

  resolveObjectionLocal: (id, choice) =>
    set((s) => ({
      feed: s.feed.map((f) => (f.kind === 'objection' && f.id === id ? { ...f, choice } : f)),
    })),

  resolveApprovalLocal: (id, decision) =>
    set((s) => ({
      feed: s.feed.map((f) => (f.kind === 'approval' && f.id === id ? { ...f, decision } : f)),
    })),

  reset: () =>
    set({
      feed: [],
      runs: {},
      subAgents: {},
      loadedSkills: [],
      activatedMCP: [],
      lastSelfCheck: null,
      lastSeq: 0,
      // watchers / observations 是工作区级的：换工作区必须一起清，否则旧工作区的观察会留在界面上
      watchers: [],
      observations: [],
    }),

  applyEvent: (ev) => {
    const s = get();
    if (ev.seq <= s.lastSeq) return; // 幂等：重放不重复处理
    set({ lastSeq: ev.seq });
    const p: any = ev.payload ?? {};

    switch (ev.type) {
      case 'workspace.opened':
        set({ workspace: p as WorkspaceInfo });
        break;
      case 'message.completed': {
        if (p.role === 'user') {
          set({
            feed: [
              ...get().feed,
              { kind: 'msg', id: nextId('u'), role: 'user', content: p.content, lane: p.lane },
            ],
          });
        } else if (p.card === 'run_done') {
          set({
            feed: [
              ...get().feed,
              { kind: 'run_done', id: nextId('rd'), runId: p.runId ?? ev.runId ?? '', content: p.content },
            ],
          });
        } else {
          // 对话轨回复（或 Run 的最终回复）
          set({
            feed: [
              ...get().feed,
              {
                kind: 'msg',
                id: nextId('a'),
                role: 'assistant',
                content: p.content,
                lane: ev.lane,
                runId: ev.runId,
              },
            ],
          });
        }
        break;
      }
      case 'route.decided': {
        set({
          feed: [
            ...get().feed,
            {
              kind: 'route',
              id: nextId('r'),
              disposition: p.disposition,
              runId: p.runId,
              reason: p.reason,
              by: p.by,
            },
          ],
        });
        break;
      }
      case 'run.created': {
        set((st) => ({
          runs: {
            ...st.runs,
            [p.runId]: { runId: p.runId, goal: p.goal, state: p.state ?? 'queued' },
          },
        }));
        break;
      }
      case 'run.state': {
        set((st) => ({
          runs: {
            ...st.runs,
            [p.runId]: {
              ...(st.runs[p.runId] ?? { runId: p.runId, goal: p.goal ?? '' }),
              state: p.state,
              phase: p.phase,
              turns: p.budget?.turns,
            },
          },
        }));
        break;
      }
      case 'selfcheck.recorded': {
        set({
          lastSelfCheck: p as SelfCheck,
          feed: [...get().feed, { kind: 'selfcheck', id: nextId('sc'), sc: p as SelfCheck, runId: ev.runId }],
        });
        break;
      }
      case 'tool.call': {
        if (p.tool === 'skill_read' && p.skill) {
          const cur = get().loadedSkills;
          if (!cur.includes(p.skill)) set({ loadedSkills: [...cur, p.skill] });
        }
        break;
      }
      case 'clarification.requested': {
        if (p.routeClarify) {
          // 对话轨的路由澄清：也展示成一张卡
        }
        set({
          feed: [
            ...get().feed,
            { kind: 'clarification', id: nextId('q'), card: p as ClarificationCard },
          ],
        });
        break;
      }
      case 'objection.raised': {
        set({
          feed: [...get().feed, { kind: 'objection', id: nextId('ob'), card: p as ObjectionCard }],
        });
        break;
      }
      case 'approval.requested': {
        set({
          feed: [...get().feed, { kind: 'approval', id: nextId('ap'), req: p as ApprovalRequest }],
        });
        break;
      }
      case 'observation.raised': {
        set({
          feed: [...get().feed, { kind: 'observation', id: nextId('obs'), obs: p as ObservationCard }],
          observations: [
            {
              id: p.id ?? nextId('obsrow'),
              watcherId: p.watcherId ?? '',
              type: p.type ?? '',
              summary: p.summary ?? '',
              events: p.events ?? 0,
              paths: p.paths ?? [],
              sink: p.sink,
              at: p.at,
            },
            ...get().observations,
          ].slice(0, 200),
        });
        break;
      }
      case 'subagent.spawned':
      case 'subagent.updated':
      case 'subagent.finished': {
        const runId = p.parentRunId ?? ev.runId ?? '';
        set((st) => {
          const list = st.subAgents[runId] ? [...st.subAgents[runId]] : [];
          const idx = list.findIndex((x) => x.subId === p.subId);
          const item = {
            subId: p.subId,
            task: p.task ?? list[idx]?.task ?? '',
            state: ev.type === 'subagent.finished' ? (p.ok ? 'done' : 'failed') : 'running',
            turns: p.turns ?? list[idx]?.turns ?? 0,
            durationMs: p.durationMs ?? 0,
          };
          if (idx >= 0) list[idx] = item;
          else list.push(item);
          return { subAgents: { ...st.subAgents, [runId]: list } };
        });
        break;
      }
      case 'run.steered': {
        // 空转 / 空回复的自动重试：在流里留一条，别让用户以为它悄悄停了
        if (p.kind === 'stall_retry') {
          set({
            feed: [
              ...get().feed,
              {
                kind: 'retry',
                id: nextId('rt'),
                attempt: Number(p.attempt ?? 0),
                message: String(p.content ?? ''),
              },
            ],
          });
        }
        break;
      }
      case 'thinking.started': {
        set({ thinking: true, thinkingMs: 0 });
        break;
      }
      case 'thinking.done': {
        set({ thinking: false, thinkingMs: 0, lastThinkMs: Number(p.durationMs ?? 0) });
        break;
      }
      case 'error': {
        set({ feed: [...get().feed, { kind: 'error', id: nextId('e'), message: p.message ?? '' }] });
        break;
      }
      default:
        break;
    }
  },
}));
