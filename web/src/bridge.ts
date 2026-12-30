// 与 Go 的桥接：优先 Wails 绑定（window.go.main.App），退化到 HTTP（测试 / vite dev）。

import type { EventEnvelope, RunInfo, WorkspaceInfo, WatcherConfig } from './protocol';

type AnyFn = (...args: any[]) => Promise<any>;

export type Recovery = { runId: string; token?: string; goal: string; reason: string };

interface GoBridge {
  OpenWorkspace?(dir: string): Promise<WorkspaceInfo>;
  SendMessage?(sessionId: string, text: string): Promise<void>;
  CreateSession?(): Promise<string>;
  ListSessions?(): Promise<any[]>;
  SwitchSession?(sessionId: string): Promise<void>;
  RenameSession?(sessionId: string, title: string): Promise<void>;
  DeleteSession?(sessionId: string): Promise<void>;
  CancelRun?(runId: string): Promise<void>;
  PauseRun?(runId: string): Promise<void>;
  ResumeRun?(runId: string): Promise<void>;
  Recoveries?(sessionId: string): Promise<Recovery[]>;
  ResolveChatRecovery?(sessionId: string, token: string, resume: boolean): Promise<void>;
  RouteOverride?(sessionId: string, disp: string, runId: string, content: string): Promise<void>;
  ApprovalRespond?(id: string, decision: string): Promise<void>;
  ClarificationAnswer?(id: string, optionId: string, text: string): Promise<void>;
  ObjectionReply?(id: string, text: string): Promise<void>;
  ObjectionResolve?(id: string, choice: string): Promise<void>;
  WatchSave?(json: string): Promise<void>;
  WatchRemove?(id: string): Promise<void>;
  Watchers?(): Promise<WatcherConfig[]>;
  Observations?(limit: number): Promise<any[]>;
  ObservationDelete?(id: string): Promise<void>;
  ObservationsClear?(): Promise<number>;
  PrefSet?(key: string, value: any): Promise<void>;
  PrefGet?(): Promise<any>;
  PrefEntries?(): Promise<any[]>;
  PrefDelete?(key: string): Promise<void>;
  PrefClear?(): Promise<void>;
  SettingsGet?(): Promise<any>;
  SettingsSet?(patch: string): Promise<void>;
  History?(sessionId: string): Promise<any>;
  Replay?(sessionId: string, afterSeq: number): Promise<EventEnvelope[]>;
  Runs?(sessionId: string): Promise<RunInfo[]>;
  Leases?(): Promise<Record<string, string>>;
  GetStatus?(): Promise<any>;
  ListDirs?(path: string): Promise<any>;
  ListImages?(path: string): Promise<any>;
  MakeAvatar?(path: string): Promise<string>;
  HomeDir?(): Promise<string>;
  ModelsGet?(): Promise<any>;
  ModelSave?(cardJSON: string): Promise<string>;
  ModelSetMain?(id: string): Promise<void>;
  ModelSetChat?(id: string): Promise<void>;
  ModelRemove?(id: string): Promise<void>;
  ModelTest?(id: string): Promise<string>;
  ModelFetchModels?(protocol: string, baseUrl: string, apiKey: string): Promise<any[]>;
}

declare global {
  interface Window {
    // Wails 绑定的路径是 window.go.<包名>.<结构体名>。
    // App 在 internal/app 包里 → 命名空间是 "app"（不是 "main"）。
    // 这里不写死，动态扫一遍，避免包名变化时整个桥接失效。
    go?: Record<string, { App?: GoBridge } | undefined>;
    runtime?: any;
  }
}

function bridge(): GoBridge | null {
  const g = window?.go;
  if (!g) return null;
  if (g.main?.App) return g.main.App; // 兼容 App 在 main 包里的情况
  for (const k of Object.keys(g)) {
    const ns = g[k];
    if (ns && (ns as any).App) return (ns as any).App as GoBridge;
  }
  return null;
}

export function hasGoBridge(): boolean {
  return bridge() !== null;
}

async function call<K extends keyof GoBridge>(name: K, ...args: any[]): Promise<any> {
  const b = bridge();
  if (!b || !b[name]) {
    throw new Error(`桥接不存在：${String(name)}（需要在 Wails 壳里运行）`);
  }
  return (b[name] as AnyFn)(...args);
}

export const api = {
  openWorkspace: (dir: string) => call('OpenWorkspace', dir),
  sendMessage: (sessionId: string, text: string) => call('SendMessage', sessionId, text),
  createSession: () => call('CreateSession'),
  listSessions: () => call('ListSessions'),
  switchSession: (sessionId: string) => call('SwitchSession', sessionId),
  renameSession: (sessionId: string, title: string) => call('RenameSession', sessionId, title),
  deleteSession: (sessionId: string) => call('DeleteSession', sessionId),
  cancelRun: (runId: string) => call('CancelRun', runId),
  pauseRun: (runId: string) => call('PauseRun', runId),
  resumeRun: (runId: string) => call('ResumeRun', runId),
  recoveries: (sessionId: string) => call('Recoveries', sessionId) as Promise<Recovery[]>,
  resolveChatRecovery: (sessionId: string, token: string, resume: boolean) =>
    call('ResolveChatRecovery', sessionId, token, resume),
  routeOverride: (sessionId: string, disp: string, runId: string, content: string) =>
    call('RouteOverride', sessionId, disp, runId, content),
  approvalRespond: (id: string, decision: string) => call('ApprovalRespond', id, decision),
  clarificationAnswer: (id: string, optionId: string, text: string) =>
    call('ClarificationAnswer', id, optionId, text),
  objectionReply: (id: string, text: string) => call('ObjectionReply', id, text),
  objectionResolve: (id: string, choice: string) => call('ObjectionResolve', id, choice),
  watchSave: (json: string) => call('WatchSave', json),
  watchRemove: (id: string) => call('WatchRemove', id),
  watchers: () => call('Watchers'),
  observations: (limit = 200) => call('Observations', limit),
  observationDelete: (id: string) => call('ObservationDelete', id),
  observationsClear: () => call('ObservationsClear'),
  prefSet: (key: string, value: any) => call('PrefSet', key, value),
  prefGet: () => call('PrefGet'),
  prefEntries: () => call('PrefEntries'),
  prefDelete: (key: string) => call('PrefDelete', key),
  prefClear: () => call('PrefClear'),
  settingsGet: () => call('SettingsGet'),
  settingsSet: (patch: string) => call('SettingsSet', patch),
  history: (sessionId: string) => call('History', sessionId),
  replay: (sessionId: string, afterSeq: number) => call('Replay', sessionId, afterSeq),
  runs: (sessionId: string) => call('Runs', sessionId),
  leases: () => call('Leases'),
  getStatus: () => call('GetStatus'),
  listDirs: (path: string) => call('ListDirs', path),
  listImages: (path: string) => call('ListImages', path),
  makeAvatar: (path: string) => call('MakeAvatar', path),
  homeDir: () => call('HomeDir'),
  modelsGet: () => call('ModelsGet'),
  modelSave: (cardJSON: string) => call('ModelSave', cardJSON),
  modelSetMain: (id: string) => call('ModelSetMain', id),
  modelSetChat: (id: string) => call('ModelSetChat', id),
  modelRemove: (id: string) => call('ModelRemove', id),
  modelTest: (id: string) => call('ModelTest', id),
  modelFetchModels: (protocol: string, baseUrl: string, apiKey: string) =>
    call('ModelFetchModels', protocol, baseUrl, apiKey),
};

// 订阅事件流（Wails EventsOn）。返回取消订阅函数。
export function onEvent(handler: (ev: EventEnvelope) => void): () => void {
  const rt = window?.runtime;
  if (!rt || !rt.EventsOn) return () => {};
  const off = rt.EventsOn('polo:event', (ev: EventEnvelope) => handler(ev));
  return () => {
    if (typeof off === 'function') off();
  };
}
