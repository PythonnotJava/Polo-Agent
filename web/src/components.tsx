import { useState } from 'react';
import type { ObservationCard as ObsCard, Phase } from './protocol';

// 工具调用卡片（可展开）
export function ToolCallCard({ name, args, result, durMs }: { name: string; args?: unknown; result?: string; durMs?: number }) {
  const [open, setOpen] = useState(false);
  return (
    <div className="rv-tool">
      <div className="rv-tool-head" onClick={() => setOpen(!open)} role="button" tabIndex={0}
        onKeyDown={(e) => { if (e.key === 'Enter' || e.key === ' ') setOpen(!open); }}>
        <span>{open ? '▾' : '▸'}</span>
        <span>{name}</span>
        {durMs !== undefined && <span className="rv-dim">{durMs}ms</span>}
      </div>
      {open && (
        <div className="rv-tool-body">
          {args !== undefined && <div>{JSON.stringify(args)}</div>}
          {result && <div style={{ marginTop: 6 }}>{result}</div>}
        </div>
      )}
    </div>
  );
}

// 阶段条
export function PhaseStrip({ phase }: { phase?: Phase }) {
  const steps: Phase[] = ['IDLE', 'SELF_CHECK', 'CLARIFYING', 'OBJECTING', 'ACTING', 'DONE'];
  return (
    <div className="rv-phase">
      {steps.map((s) => (
        <span key={s} className={'rv-phase-step' + (phase === s ? ' rv-phase-step-on' : '')}>
          {s}
        </span>
      ))}
    </div>
  );
}

// 运行条（顶栏下）
export function RunStrip({ runs, onOpen, onCancel }: { runs: Record<string, any>; onOpen: (id: string) => void; onCancel: (id: string) => void }) {
  const list = Object.values(runs).filter((r: any) => ['running', 'queued', 'awaiting_user', 'paused'].includes(r.state));
  if (list.length === 0) return null;
  return (
    <div className="rv-runstrip">
      <span className="rv-label">运行</span>
      {list.map((r: any) => (
        <span key={r.runId} className="rv-chip" onClick={() => onOpen(r.runId)}>
          <span className={'rv-dot ' + (r.state === 'awaiting_user' ? 'rv-dot-wait' : '')} />
          <span>{r.runId.split('-')[0]}</span>
          <span className="rv-truncate" style={{ maxWidth: 200 }}>{r.goal}</span>
          <span className="rv-dim">{stateLabel(r.state)}</span>
          {r.toolProgress && (
            <span className="rv-dim" title={r.toolProgress.latest} aria-live="polite">
              工具 {r.toolProgress.active} 执行中 · {r.toolProgress.completed} 已结束
              {r.toolProgress.failed > 0 && ' · ' + r.toolProgress.failed + ' 失败'}
            </span>
          )}
          <button
            className="rv-btn"
            style={{ padding: '0 4px', fontSize: 10 }}
            onClick={(e) => { e.stopPropagation(); onCancel(r.runId); }}
            title="取消这个 Run"
          >
            ✕
          </button>
        </span>
      ))}
    </div>
  );
}

export function stateLabel(s: string): string {
  switch (s) {
    case 'running': return '运行中';
    case 'queued': return '排队中';
    case 'awaiting_user': return '等待你回答';
    case 'paused': return '已暂停';
    case 'done': return '已完成';
    case 'cancelled': return '已取消';
    case 'error': return '出错';
    case 'interrupted': return '已中断';
    default: return s;
  }
}

// 路由标签（可点开改判）
export function RouteTag({
  disposition,
  runId,
  reason,
  onOverride,
}: {
  disposition: string;
  runId?: string;
  reason?: string;
  onOverride?: (disp: string) => void;
}) {
  const label: Record<string, string> = {
    answer_now: '→ 直接回答',
    chat: '→ 闲聊',
    steer: '→ 已插入任务',
    interject: '→ 已叫停',
    new_run: '→ 另起任务',
    queue: '→ 已排队',
    clarify: '→ 已向你澄清',
  };
  return (
    <span
      className="rv-route-tag"
      title={reason}
      role="button"
      tabIndex={0}
      onClick={() => onOverride?.(disposition)}
      onKeyDown={(e) => { if (e.key === 'Enter') onOverride?.(disposition); }}
    >
      {label[disposition] ?? disposition}
      {runId ? ` #${runId.split('-')[0]}` : ''}
    </span>
  );
}

// 观察卡
export function ObservationCard({ obs }: { obs: ObsCard }) {
  return (
    <div className="rv-card rv-corner-frame">
      <div className="rv-card-head">
        <span className="rv-tag">观察</span>
        <span className="rv-tag rv-tag-soft rv-mono">{obs.watcherId}</span>
      </div>
      <div style={{ fontSize: 13 }}>{obs.summary}</div>
      {(obs.paths ?? []).length > 0 && (
        <div className="rv-mono rv-small" style={{ marginTop: 6, opacity: 0.8 }}>
          {(obs.paths ?? []).slice(0, 20).join(', ')}
        </div>
      )}
    </div>
  );
}

// 子 Agent 面板
export function SubAgentBoard({ list }: { list: any[] }) {
  if (!list || list.length === 0) return <div className="rv-empty">没有子 Agent</div>;
  return (
    <div className="rv-scroll-list">
      {list.map((s) => (
        <div key={s.subId} className="rv-item">
          <div className="rv-truncate">{s.task || s.subId}</div>
          <div className="rv-row rv-small rv-dim">
            <span>{stateLabel(s.state)}</span>
            <span>· {s.turns} 轮</span>
            <span>· {s.durationMs ? `${Math.round(s.durationMs / 1000)}s` : ''}</span>
          </div>
        </div>
      ))}
    </div>
  );
}
