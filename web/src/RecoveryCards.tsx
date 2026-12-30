import { useEffect, useState } from 'react';
import { create } from 'zustand';
import { api, type Recovery } from './bridge';
import type { EventEnvelope } from './protocol';
import './recovery.css';

type Retry = { sessionId: string; runId: string; attempt: number; maxRetry: number; retryAt: number };
type RecoveryState = { waiting: Record<string, Retry>; revision: number };
const useRecovery = create<RecoveryState>(() => ({ waiting: {}, revision: 0 }));

// Track all sessions even while the user is looking at settings or a different task.
export function observeRecovery(ev: EventEnvelope) {
  const p = ev.payload as Partial<Retry> & { changed?: boolean; state?: string };
  const runId = ev.runId || p?.runId;
  if (ev.type === 'workspace.opened') {
    useRecovery.setState(s => ({ waiting: {}, revision: s.revision + 1 }));
  } else if (ev.type === 'model.recovery' && runId && p?.attempt && p.retryAt && p.maxRetry) {
    const item: Retry = { sessionId: ev.sessionId, runId, attempt: p.attempt, retryAt: p.retryAt, maxRetry: p.maxRetry };
    useRecovery.setState(s => ({ waiting: { ...s.waiting, [runId]: item } }));
  } else if (ev.type === 'thinking.done' && runId && useRecovery.getState().waiting[runId]) {
    const waiting = { ...useRecovery.getState().waiting };
    delete waiting[runId];
    useRecovery.setState({ waiting });
  } else if ((ev.type === 'model.recovery' && p?.changed) ||
      (ev.type === 'run.state' && ['interrupted', 'queued', 'cancelled'].includes(p?.state ?? ''))) {
    useRecovery.setState(s => ({ revision: s.revision + 1 }));
  }
}

function RetryNotice({ item }: { item: Retry }) {
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, []);
  const seconds = Math.ceil((item.retryAt - now) / 1000);
  return (
    <div className="rv-retry">
      {item.runId.startsWith('chat:') ? '对话' : item.runId} · 连接中断 · 第 {item.attempt}/{item.maxRetry} 次重试
      {seconds > 0 ? '，' + seconds + ' 秒后重连' : '，正在重连…'}
    </div>
  );
}

function RecoveryCard({ item, sessionId }: { item: Recovery; sessionId: string }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  async function resolve(resume: boolean) {
    if (busy) return;
    setBusy(true);
    setError('');
    try {
      if (item.token) await api.resolveChatRecovery(sessionId, item.token, resume);
      else if (resume) await api.resumeRun(item.runId);
      else await api.cancelRun(item.runId);
    } catch (err) {
      setError(String(err));
    } finally {
      useRecovery.setState(s => ({ revision: s.revision + 1 }));
      setBusy(false);
    }
  }

  return (
    <div className="rv-recovery-card">
      <div className="rv-recovery-detail">
        <strong>{item.reason}</strong>
        <div title={item.goal}>{item.token ? '对话' : '任务'} · {item.goal}</div>
        {error && <span role="alert">{error}</span>}
      </div>
      <div className="rv-recovery-actions">
        <button className="rv-btn rv-btn-ok" disabled={busy} onClick={() => resolve(true)}>继续</button>
        <button className="rv-btn" disabled={busy} onClick={() => resolve(false)}>{item.token ? '跳过' : '取消任务'}</button>
      </div>
    </div>
  );
}

export function RecoveryCards({ sessionId }: { sessionId: string }) {
  const { waiting, revision } = useRecovery();
  const [cards, setCards] = useState<Recovery[]>([]);
  useEffect(() => {
    if (!sessionId) return;
    let active = true;
    api.recoveries(sessionId).then(items => {
      if (active) setCards(items ?? []);
    }).catch(() => { /* The bridge may still be starting. */ });
    return () => { active = false; };
  }, [sessionId, revision]);
  const retries = Object.values(waiting).filter(item => item.sessionId === sessionId);
  if (!cards.length && !retries.length) return null;
  return (
    <section className="rv-recoveries" aria-label="模型请求恢复">
      {retries.map(item => <RetryNotice key={item.runId} item={item} />)}
      {cards.map(item => <RecoveryCard key={item.token ?? item.runId} item={item} sessionId={sessionId} />)}
    </section>
  );
}
