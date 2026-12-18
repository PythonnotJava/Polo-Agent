import { useEffect, useState } from 'react';
import { api } from './bridge';
import { uiAlert, uiConfirm, uiPrompt } from './dialogs';

// 一条偏好条目（对应 internal/prefs 的 PrefEntry）
interface PrefEntry {
  key: string;
  kind: 'policy' | 'default' | 'note';
  label: string;
  value: string;
}

const POLICY_LABEL: Record<string, string> = {
  ask_policy: '反问策略',
  objection_policy: '反驳策略',
};

const POLICY_HINT: Record<string, string> = {
  'ask_policy=never': 'never 时不再弹阻塞反问，直接带默认假设干活',
  'ask_policy=default': 'default 时会弹阻塞反问',
  'objection_policy=never': 'never 时反驳只提醒，不弹阻断卡',
  'objection_policy=default': 'default 时会弹阻断反驳卡',
};

export function PrefsPanel() {
  const [entries, setEntries] = useState<PrefEntry[]>([]);
  const [busy, setBusy] = useState('');

  const reload = async () => {
    try {
      const list = await api.prefEntries();
      setEntries(list ?? []);
    } catch {
      /* 桥接还没就绪 */
    }
  };

  useEffect(() => {
    void reload();
  }, []);

  // 加一条备注（用户侧的「主动写偏好」入口）
  const addNote = async () => {
    const text = await uiPrompt({
      title: '记一条偏好',
      message: '写成一句话，一条一事（例：回答统一用简体中文）',
      placeholder: '比如 回答统一用简体中文',
    });
    if (!text || !text.trim()) return;
    setBusy('add');
    try {
      await api.prefSet('note', text.trim());
      await reload();
    } catch (e: any) {
      await uiAlert({ title: '没记上', message: String(e?.message ?? e) });
    } finally {
      setBusy('');
    }
  };

  // 删一条
  const del = async (e: PrefEntry) => {
    const yes = await uiConfirm({
      title: '删除偏好条目',
      message:
        e.kind === 'policy'
          ? `把「${POLICY_LABEL[e.key] ?? e.key}」恢复默认？`
          : `删掉这条偏好：${e.value ? e.value.slice(0, 60) : e.key}？`,
      danger: true,
      okText: '删除',
    });
    if (!yes) return;
    setBusy(e.key);
    try {
      await api.prefDelete(e.key);
      await reload();
    } catch (err: any) {
      await uiAlert({ title: '删不掉', message: String(err?.message ?? err) });
    } finally {
      setBusy('');
    }
  };

  // 清空（真的清空：defaults + notes + policy 全恢复默认）
  const clearAll = async () => {
    const yes = await uiConfirm({
      title: '清空偏好记忆',
      message: '所有偏好条目都会恢复默认（defaults、备注、两个策略）。确定？',
      danger: true,
      okText: '清空',
    });
    if (!yes) return;
    setBusy('clear');
    try {
      await api.prefClear();
      await reload();
    } catch (err: any) {
      await uiAlert({ title: '清空失败', message: String(err?.message ?? err) });
    } finally {
      setBusy('');
    }
  };

  return (
    <div className="rv-card rv-corner-frame">
      <div className="rv-row">
        <span className="rv-label">偏好记忆</span>
        <span className="rv-tag rv-tag-soft">{entries.length} 条</span>
        <span className="rv-grow" />
        <button className="rv-btn" onClick={() => void reload()}>
          刷新
        </button>
        <button className="rv-btn rv-btn-ok" disabled={busy === 'add'} onClick={() => void addNote()}>
          + 记一条
        </button>
      </div>

      <div className="rv-small rv-dim" style={{ marginTop: 4 }}>
        存在 <code>.agent/preferences.json</code>。Agent 也会自己往这里写（它判断你提的要求以后还用得上时）。
      </div>

      {entries.length === 0 && <div className="rv-empty">（还没有偏好条目）</div>}

      {entries.map((e) => (
        <div key={e.key} className="rv-item" style={{ cursor: 'default' }}>
          <div className="rv-row">
            <span className={e.kind === 'policy' ? 'rv-tag rv-tag-ok' : 'rv-tag rv-tag-soft'}>
              {e.kind === 'policy' ? POLICY_LABEL[e.key] ?? e.key : e.kind === 'note' ? '备注' : '默认值'}
            </span>
            <span className="rv-grow rv-truncate" title={e.value}>
              {e.kind === 'policy' ? (
                <>
                  <span className="rv-mono">{e.value}</span>
                  <span className="rv-small rv-dim">
                    {'  '}
                    {POLICY_HINT[e.key + '=' + e.value] ?? ''}
                  </span>
                </>
              ) : (
                e.value
              )}
            </span>
            <div className="rv-row" style={{ alignItems: 'center' }}>
              <button className="rv-btn rv-btn-success" disabled={busy === e.key} onClick={() => void del(e)}>
                删除
              </button>
            </div>
          </div>
        </div>
      ))}

      {entries.length > 0 && (
        <div className="rv-row" style={{ marginTop: 8 }}>
          <span className="rv-grow" />
          <button className="rv-btn rv-btn-danger" disabled={busy === 'clear'} onClick={() => void clearAll()}>
            清空全部
          </button>
        </div>
      )}
    </div>
  );
}

export default PrefsPanel;
