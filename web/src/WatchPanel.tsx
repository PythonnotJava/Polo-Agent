import { useEffect, useState } from 'react';
import { api } from './bridge';
import { useStore } from './store';
import { uiAlert, uiConfirm, uiPrompt } from './dialogs';

// 监听页三块：加监听 / 监听列表（可删）/ 观察记录（可单删、可清空）。
// 观察记录必须能删 —— 监听一开着就会不停产出，不删会越堆越多。
// 监听是工作区级的（一套 watcher），观察也跟着工作区级共用：切会话看到的是同一份。
export function WatchPanel() {
  const s = useStore();
  const [busy, setBusy] = useState('');
  const [kind, setKind] = useState<'file' | 'schedule' | 'mcp'>('file');

  const reload = async () => {
    try {
      const [w, o] = await Promise.all([api.watchers(), api.observations(200)]);
      useStore.getState().setWatchers(w ?? []);
      useStore.getState().setObservations(o ?? []);
    } catch {
      /* 桥接没就绪 */
    }
  };

  useEffect(() => {
    void reload();
  }, []);

  const add = async () => {
    let payload: any = null;
    if (kind === 'file') {
      const pat = await uiPrompt({
        title: '盯哪些文件',
        message: '相对工作区的路径或 glob，支持 **（例：**/*.ts）',
        defaultValue: '**/*',
        placeholder: '**/*.ts',
      });
      if (!pat || !pat.trim()) return;
      payload = { type: 'file', path: pat.trim(), events: ['write', 'create'], sink: 'notify' };
    } else if (kind === 'schedule') {
      const n = await uiPrompt({
        title: '每隔多久',
        message: '分钟（例：5）',
        defaultValue: '5',
      });
      if (!n) return;
      payload = { type: 'schedule', everyMs: Math.max(1, Number(n) || 1) * 60000, sink: 'notify' };
    } else {
      const srv = await uiPrompt({ title: 'MCP 服务名', message: '要盯哪个 MCP 服务的通知', defaultValue: '' });
      if (!srv) return;
      payload = { type: 'mcp', server: srv.trim(), kind: 'all', sink: 'notify' };
    }
    setBusy('add');
    try {
      await api.watchSave(JSON.stringify(payload));
      await reload();
    } catch (e: any) {
      await uiAlert({ title: '没加上', message: String(e?.message ?? e) });
    } finally {
      setBusy('');
    }
  };

  const removeWatcher = async (id: string) => {
    const yes = await uiConfirm({ title: '删除监听', message: `删掉监听 ${id}？`, danger: true, okText: '删除' });
    if (!yes) return;
    setBusy(id);
    try {
      await api.watchRemove(id);
      await reload();
    } catch (e: any) {
      await uiAlert({ title: '删不掉', message: String(e?.message ?? e) });
    } finally {
      setBusy('');
    }
  };

  const removeObs = async (id: string) => {
    setBusy(id);
    try {
      await api.observationDelete(id);
      useStore.getState().setObservations(useStore.getState().observations.filter((o) => o.id !== id));
    } catch (e: any) {
      await uiAlert({ title: '删不掉', message: String(e?.message ?? e) });
    } finally {
      setBusy('');
    }
  };

  const clearObs = async () => {
    const yes = await uiConfirm({
      title: '清空观察记录',
      message: `清掉本工作区的全部 ${s.observations.length} 条观察？所有会话共用这一份，不影响监听本身。`,
      danger: true,
      okText: '清空',
    });
    if (!yes) return;
    setBusy('clear');
    try {
      await api.observationsClear();
      useStore.getState().setObservations([]);
    } catch (e: any) {
      await uiAlert({ title: '清空失败', message: String(e?.message ?? e) });
    } finally {
      setBusy('');
    }
  };

  return (
    <div className="rv-feed">
      <div className="rv-label">监听</div>

      <div className="rv-card rv-corner-frame">
        <div className="rv-label">加一条监听</div>
        <div className="rv-row" style={{ marginTop: 6 }}>
          <button className="rv-btn" onClick={() => setKind('file')}>
            文件{kind === 'file' ? ' ●' : ''}
          </button>
          <button className="rv-btn" onClick={() => setKind('schedule')}>
            定时{kind === 'schedule' ? ' ●' : ''}
          </button>
          <button className="rv-btn" onClick={() => setKind('mcp')}>
            MCP{kind === 'mcp' ? ' ●' : ''}
          </button>
          <button className="rv-btn rv-btn-ok" disabled={busy === 'add'} onClick={add}>
            {busy === 'add' ? '添加中…' : '＋ 添加'}
          </button>
        </div>
        <div className="rv-small rv-dim" style={{ marginTop: 6 }}>
          文件 = 改了某个路径就提醒；定时 = 每隔 N 分钟提醒一次；MCP = 服务端推通知时提醒。
          观察默认 sink=notify，会进对话轨，下一轮对话就能看到。
        </div>
      </div>

      <div className="rv-label">监听列表（{s.watchers.length}）</div>
      <div className="rv-scroll-list">
        {s.watchers.map((w) => (
          <div key={w.id} className="rv-card rv-row">
            <span className="rv-tag">{w.id}</span>
            <span className="rv-tag rv-tag-soft">{w.type}</span>
            <span className="rv-grow rv-truncate rv-mono">{w.path || w.server || w.rrule || (w.everyMs ? w.everyMs / 60000 + ' 分钟' : '')}</span>
            <span className="rv-small rv-dim">{w.sink}</span>
            <button className="rv-btn rv-btn-danger" disabled={busy === w.id} onClick={() => removeWatcher(w.id)}>
              移除
            </button>
          </div>
        ))}
        {s.watchers.length === 0 && <div className="rv-empty">（还没有监听）</div>}
      </div>

      <div className="rv-row" style={{ marginTop: 10 }}>
        <span className="rv-label rv-grow">观察记录（{s.observations.length}，工作区共享）</span>
        <button className="rv-btn rv-btn-danger" disabled={!s.observations.length || busy === 'clear'} onClick={clearObs}>
          清空
        </button>
      </div>
      <div className="rv-scroll-list">
        {s.observations.map((o) => (
          <div key={o.id} className="rv-card rv-row">
            <span className="rv-tag rv-tag-soft">{o.watcherId}</span>
            <span className="rv-grow rv-truncate">{o.summary}</span>
            <span className="rv-small rv-dim">{o.events} 次</span>
            <button className="rv-btn rv-btn-danger" disabled={busy === o.id} onClick={() => removeObs(o.id)}>
              删除
            </button>
          </div>
        ))}
        {s.observations.length === 0 && <div className="rv-empty">（还没有观察）</div>}
      </div>
      <div className="rv-small rv-dim">观察是整个工作区共用的，切会话也看得到同一份；不会互相干扰。</div>
    </div>
  );
}
