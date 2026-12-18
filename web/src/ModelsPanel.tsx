import { useEffect, useRef, useState } from 'react';
import { api } from './bridge';
import { uiAlert, uiConfirm } from './dialogs';

// 一张模型卡（对应 settings.ModelCard，外加 UI 视图字段）
interface Card {
  id: string;
  name: string;
  provider: string;
  protocol: string;
  baseUrl: string;
  apiKeyEnv?: string;
  model: string;
  avatar?: string;
  contextWindow: number;
  maxOutputTokens: number;
  // 视图字段（后端算的）
  keySet?: boolean;
  keySource?: string;
  avatarChar?: string;
  isMain?: boolean;
  isChat?: boolean;
  family?: string;
}

interface ProtocolInfo {
  id: string;
  label: string;
  family: string;
  defaultBaseUrl: string;
  hint: string;
}

// 空白草稿
function emptyDraft(): Card {
  return {
    id: '',
    name: '',
    provider: '',
    protocol: 'openai-completions',
    baseUrl: 'https://api.openai.com/v1',
    model: '',
    contextWindow: 128000,
    maxOutputTokens: 8192,
  };
}

// 头像：有上传就用图片，否则用名字首字符
function Avatar({ card, size = 34 }: { card: Card; size?: number }) {
  if (card.avatar) {
    return (
      <img
        className="rv-model-avatar"
        style={{ width: size, height: size }}
        src={card.avatar}
        alt={card.name}
      />
    );
  }
  return (
    <span className="rv-model-avatar rv-model-avatar-char" style={{ width: size, height: size }}>
      {card.avatarChar || (card.name || '?').slice(0, 1).toUpperCase()}
    </span>
  );
}

export function ModelsPanel({ onSaved }: { onSaved: () => void }) {
  const [models, setModels] = useState<any>(null);
  const [draft, setDraft] = useState<Card | null>(null);
  const [apiKey, setApiKey] = useState('');
  const [modelsList, setModelsList] = useState<{ id: string; name?: string }[]>([]);
  const [fetching, setFetching] = useState(false);
  const [fetchErr, setFetchErr] = useState('');
  const [testing, setTesting] = useState('');
  const [testMsg, setTestMsg] = useState<Record<string, string>>({});
  const [saving, setSaving] = useState(false);
  const fileRef = useRef<HTMLInputElement>(null);

  const reload = async () => {
    try {
      setModels(await api.modelsGet());
    } catch {
      /* 桥接还没就绪 */
    }
  };

  useEffect(() => {
    void reload();
  }, []);

  const protocols: ProtocolInfo[] = models?.protocols ?? [];
  const cards: Card[] = models?.cards ?? [];

  const pickProtocol = (id: string) => {
    if (!draft) return;
    const pi = protocols.find((p) => p.id === id);
    setDraft({
      ...draft,
      protocol: id,
      // 换协议时把地址一起换掉（用户改过的就不动了，简单起见只在为空时填）
      baseUrl: pi?.defaultBaseUrl ?? draft.baseUrl,
    });
    setModelsList([]);
    setFetchErr('');
  };

  // 拉模型列表
  const fetchModels = async () => {
    if (!draft) return;
    setFetching(true);
    setFetchErr('');
    try {
      const list = await api.modelFetchModels(draft.protocol, draft.baseUrl, apiKey);
      setModelsList(list ?? []);
      if ((list ?? []).length === 0) setFetchErr('服务端返回了 0 个模型');
    } catch (e: any) {
      setFetchErr('拉取失败：' + (e?.message ?? e));
      setModelsList([]);
    } finally {
      setFetching(false);
    }
  };

  // 头像上传 → data URL
  const pickAvatar = (file: File) => {
    if (!draft) return;
    if (file.size > 200 * 1024) {
      void uiAlert({ title: '头像太大', message: '请选 200KB 以内的图片' });
      return;
    }
    const fr = new FileReader();
    fr.onload = () => setDraft({ ...draft, avatar: String(fr.result || '') });
    fr.readAsDataURL(file);
  };

  const save = async () => {
    if (!draft) return;
    if (!draft.model.trim()) {
      await uiAlert({ title: '还差一点', message: '请填模型名（model）' });
      return;
    }
    setSaving(true);
    try {
      const payload: any = { ...draft, apiKey };
      await api.modelSave(JSON.stringify(payload));
      setDraft(null);
      setApiKey('');
      setModelsList([]);
      await reload();
      onSaved?.();
    } catch (e: any) {
      await uiAlert({ title: '保存失败', message: String(e?.message ?? e) });
    } finally {
      setSaving(false);
    }
  };

  const edit = (c: Card) => {
    setDraft({ ...c, avatar: c.avatar || '' });
    setApiKey(''); // 明文 key 不回显，留空表示不改
    setModelsList([]);
    setFetchErr('');
  };

  return (
    <div className="rv-card rv-corner-frame">
      <div className="rv-row">
        <span className="rv-label">模型卡片</span>
        <span className="rv-grow" />
        <button className="rv-btn" onClick={() => void reload()}>
          刷新
        </button>
        <button
          className="rv-btn rv-btn-ok"
          onClick={() => {
            setDraft(emptyDraft());
            setApiKey('');
            setModelsList([]);
            setFetchErr('');
          }}
        >
          + 添加模型卡
        </button>
      </div>

      {/* 已配置的卡片列表 */}
      {(cards.length === 0 && !draft) && (
        <div className="rv-empty">（还没有模型卡，点右上角「+ 添加模型卡」）</div>
      )}

      {cards.map((c) => (
        <div key={c.id} className="rv-item rv-model-card" style={{ cursor: 'default' }}>
          <div className="rv-row">
            <Avatar card={c} />
            <div className="rv-grow" style={{ minWidth: 0 }}>
              <div className="rv-row">
                <span className="rv-model-name">{c.name}</span>
                {c.provider && <span className="rv-tag rv-tag-soft">{c.provider}</span>}
                {c.isMain && <span className="rv-tag rv-tag-ok">主模型</span>}
                {c.isChat && <span className="rv-tag rv-tag-ok">对话轨</span>}
              </div>
              <div className="rv-mono rv-small rv-dim rv-truncate">
                {c.model} · {c.protocol} · ctx {c.contextWindow || '—'} / out {c.maxOutputTokens || '—'}
              </div>
            </div>
            <div className="rv-row" style={{ alignItems: 'center' }}>
              {c.keySet ? (
                <span className="rv-tag rv-tag-ok" title={c.keySource}>
                  KEY{c.keySource && c.keySource !== '已填写' ? '（env）' : ''}
                </span>
              ) : c.protocol === 'fake' ? (
                <span className="rv-tag rv-tag-soft">无需 KEY</span>
              ) : (
                <span className="rv-tag rv-tag-warn">缺 KEY</span>
              )}
            </div>
          </div>

          <div className="rv-row" style={{ marginTop: 6 }}>
            <button className="rv-btn" onClick={() => edit(c)}>
              编辑
            </button>
            <button className="rv-btn" disabled={c.isMain} onClick={() => void api.modelSetMain(c.id).then(reload)}>
              设为主模型
            </button>
            <button className="rv-btn" disabled={c.isChat} onClick={() => void api.modelSetChat(c.id).then(reload)}>
              设为对话轨
            </button>
            <button
              className="rv-btn rv-btn-ok"
              disabled={testing === c.id}
              onClick={async () => {
                setTesting(c.id);
                setTestMsg((m) => ({ ...m, [c.id]: '测试中…' }));
                try {
                  const r = await api.modelTest(c.id);
                  setTestMsg((m) => ({ ...m, [c.id]: r }));
                } catch (e: any) {
                  setTestMsg((m) => ({ ...m, [c.id]: '失败：' + (e?.message ?? e) }));
                } finally {
                  setTesting('');
                }
              }}
            >
              {testing === c.id ? '测试中…' : '测试连通'}
            </button>
            <span className="rv-grow" />
            <button
              className="rv-btn rv-btn-danger"
              onClick={async () => {
                const yes = await uiConfirm({
                  title: '删除模型卡',
                  message: `删除模型卡 ${c.name}？`,
                  danger: true,
                  okText: '删除',
                });
                if (!yes) return;
                await api.modelRemove(c.id).then(reload);
              }}
            >
              删除
            </button>
          </div>
          {testMsg[c.id] && <div className="rv-small" style={{ marginTop: 4 }}>{testMsg[c.id]}</div>}
        </div>
      ))}

      {/* 卡片编辑器 */}
      {draft && (
        <div className="rv-model-editor">
          <hr className="rv-divider" />
          <div className="rv-row">
            <span className="rv-label">{draft.id ? '编辑模型卡' : '新建模型卡'}</span>
            <span className="rv-grow" />
            <button className="rv-btn" onClick={() => setDraft(null)}>
              取消
            </button>
          </div>

          <div className="rv-model-form">
            {/* 头像：点一下即可上传 */}
            <div className="rv-model-avatar-cell">
              <input
                ref={fileRef}
                type="file"
                accept="image/*"
                style={{ display: 'none' }}
                onChange={(e) => {
                  const f = e.target.files?.[0];
                  if (f) pickAvatar(f);
                  e.target.value = '';
                }}
              />
              <button
                className="rv-model-avatar-btn"
                title="点击设置模型头像（不设则用名字首字符）"
                onClick={() => fileRef.current?.click()}
              >
                <Avatar card={draft} size={48} />
              </button>
              <div className="rv-small rv-dim" style={{ textAlign: 'center', marginTop: 4 }}>
                点头像上传
              </div>
              {draft.avatar && (
                <button
                  className="rv-btn"
                  style={{ marginTop: 4, fontSize: 11 }}
                  onClick={() => setDraft({ ...draft, avatar: '' })}
                >
                  清除头像
                </button>
              )}
            </div>

            <div className="rv-model-fields">
              <label className="rv-field">
                <span className="rv-field-label">模型名字</span>
                <input
                  className="rv-input rv-field-input"
                  value={draft.name}
                  placeholder="比如 我的 DeepSeek"
                  onChange={(e) => setDraft({ ...draft, name: e.target.value })}
                />
              </label>

              <label className="rv-field">
                <span className="rv-field-label">模型供应商</span>
                <input
                  className="rv-input rv-field-input"
                  value={draft.provider}
                  placeholder="比如 OpenAI / Anthropic / DeepSeek"
                  onChange={(e) => setDraft({ ...draft, provider: e.target.value })}
                />
              </label>

              <label className="rv-field">
                <span className="rv-field-label">协议</span>
                <select
                  className="rv-input rv-field-input"
                  value={draft.protocol}
                  onChange={(e) => pickProtocol(e.target.value)}
                >
                  {protocols.map((p) => (
                    <option key={p.id} value={p.id}>
                      {p.label}
                    </option>
                  ))}
                </select>
                {protocols.find((p) => p.id === draft.protocol)?.hint && (
                  <span className="rv-small rv-dim">
                    {protocols.find((p) => p.id === draft.protocol)!.hint}
                  </span>
                )}
              </label>

              <label className="rv-field">
                <span className="rv-field-label">API 地址（Base URL）</span>
                <input
                  className="rv-input rv-field-input"
                  value={draft.baseUrl}
                  placeholder="https://api.openai.com/v1"
                  onChange={(e) => setDraft({ ...draft, baseUrl: e.target.value })}
                />
              </label>

              <label className="rv-field">
                <span className="rv-field-label">API Key</span>
                <input
                  className="rv-input rv-field-input"
                  type="password"
                  value={apiKey}
                  placeholder={draft.id ? '留空 = 不改原来填的' : 'sk-...'}
                  onChange={(e) => setApiKey(e.target.value)}
                />
              </label>

              {/* 模型：拉列表 + 选 */}
              <div className="rv-field">
                <span className="rv-field-label">模型</span>
                <div className="rv-row">
                  <input
                    className="rv-input rv-field-input"
                    value={draft.model}
                    placeholder="点右边「拉取列表」或直接填"
                    onChange={(e) => setDraft({ ...draft, model: e.target.value })}
                  />
                  <button className="rv-btn" disabled={fetching} onClick={() => void fetchModels()}>
                    {fetching ? '拉取中…' : '拉取列表'}
                  </button>
                </div>
                {fetchErr && <span className="rv-small rv-dirpick-err">{fetchErr}</span>}
                {modelsList.length > 0 && (
                  <select
                    className="rv-input rv-field-input"
                    style={{ marginTop: 4 }}
                    value={draft.model}
                    onChange={(e) => setDraft({ ...draft, model: e.target.value })}
                  >
                    <option value="">— 从拉到的 {modelsList.length} 个模型里选 —</option>
                    {modelsList.map((m) => (
                      <option key={m.id} value={m.id}>
                        {m.id}
                        {m.name ? ` — ${m.name}` : ''}
                      </option>
                    ))}
                  </select>
                )}
              </div>

              <div className="rv-row" style={{ gap: 8 }}>
                <label className="rv-field rv-grow">
                  <span className="rv-field-label">上下文大小</span>
                  <input
                    className="rv-input rv-field-input"
                    type="number"
                    value={draft.contextWindow}
                    onChange={(e) => setDraft({ ...draft, contextWindow: Number(e.target.value) || 0 })}
                  />
                </label>
                <label className="rv-field rv-grow">
                  <span className="rv-field-label">最大输出</span>
                  <input
                    className="rv-input rv-field-input"
                    type="number"
                    value={draft.maxOutputTokens}
                    onChange={(e) => setDraft({ ...draft, maxOutputTokens: Number(e.target.value) || 0 })}
                  />
                </label>
              </div>
            </div>
          </div>

          <div className="rv-row" style={{ marginTop: 10 }}>
            <span className="rv-grow" />
            <button className="rv-btn" onClick={() => setDraft(null)}>
              取消
            </button>
            <button className="rv-btn rv-btn-ok" disabled={saving} onClick={() => void save()}>
              {saving ? '保存中…' : '保存模型卡'}
            </button>
          </div>
        </div>
      )}
    </div>
  );
}

export default ModelsPanel;
