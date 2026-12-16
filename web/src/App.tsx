import React, { useEffect, useRef, useState } from 'react';
import { useStore } from './store';
import { api, onEvent } from './bridge';
import { uiAlert, uiConfirm, uiPickDir, uiPrompt } from './dialogs';
import { SelfCheckCard } from './SelfCheckCard';
import { ClarificationCard } from './ClarificationCard';
import { ObjectionCard } from './ObjectionCard';
import { ApprovalDialog } from './ApprovalDialog';
import { RunStrip, RouteTag, ObservationCard, SubAgentBoard, PhaseStrip, stateLabel } from './components';
import type { EventEnvelope, WorkspaceInfo } from './protocol';

export function App() {
  const s = useStore();
  const [input, setInput] = useState('');
  const [page, setPage] = useState<'chat' | 'skills' | 'mcp' | 'watch' | 'settings'>('chat');
  const feedRef = useRef<HTMLDivElement>(null);
  // 输入框高度（可拖拽句柄调整）；默认抬高一点，别像个细条
  const [inputH, setInputH] = useState<number>(() => {
    const v = Number(localStorage.getItem('polo.inputH') || '');
    return v >= 40 && v <= 520 ? v : 96;
  });
  const dragRef = useRef<{ y: number; h: number } | null>(null);

  // 拖拽句柄：往上拖变高，往下拖变矮
  const startDrag = (e: React.PointerEvent) => {
    dragRef.current = { y: e.clientY, h: inputH };
    (e.target as HTMLElement).setPointerCapture?.(e.pointerId);
    e.preventDefault();
  };
  const onDrag = (e: React.PointerEvent) => {
    const d = dragRef.current;
    if (!d) return;
    const next = Math.min(520, Math.max(40, d.h - (e.clientY - d.y)));
    setInputH(next);
  };
  const endDrag = (e: React.PointerEvent) => {
    if (!dragRef.current) return;
    dragRef.current = null;
    (e.target as HTMLElement).releasePointerCapture?.(e.pointerId);
    try {
      localStorage.setItem('polo.inputH', String(inputH));
    } catch {
      /* 忽略 */
    }
  };

  // 启动时把最近工作区列表读回来（弹窗里给快捷建议）
  useEffect(() => {
    try {
      const raw = localStorage.getItem('polo.recentWorkspaces');
      if (raw) {
        const list = JSON.parse(raw);
        if (Array.isArray(list)) {
          useStore.setState({ recentWorkspaces: list.filter((x) => typeof x === 'string') });
        }
      }
    } catch {
      /* ignore */
    }
  }, []);

  // 事件订阅 + 启动时主动拉一次状态（OnStartup 的 workspace.opened 会早于订阅，丢）
  useEffect(() => {
    const off = onEvent((ev: EventEnvelope) => useStore.getState().applyEvent(ev));
    (async () => {
      try {
        const st = await api.getStatus();
        if (st?.providerNote) useStore.getState().setProviderNote(st.providerNote);
        if (st?.theme === 'terminal' || st?.theme === 'retro') useStore.getState().setTheme(st.theme);
        if (st?.workspace) {
          useStore.getState().setWorkspace(st.workspace);
          useStore.getState().rememberWorkspace(st.workspace.root);
          if (st.sessionId) useStore.getState().setSession(st.sessionId);
          const skills = await api.skillList();
          useStore.getState().setSkills(skills ?? []);
          const w = await api.watchers();
          useStore.getState().setWatchers(w ?? []);
        }
      } catch {
        /* 桥接还没就绪：忽略，等用户手动选工作区 */
      }
    })();
    return off;
  }, []);

  useEffect(() => {
    if (feedRef.current) feedRef.current.scrollTop = feedRef.current.scrollHeight;
  }, [s.feed.length]);

  // 主题挂在 <html> 上：CSS 里的 [data-theme='terminal'] body / ::-webkit-scrollbar 才能命中
  useEffect(() => {
    document.documentElement.setAttribute('data-theme', s.theme);
  }, [s.theme]);

  const send = async () => {
    const text = input.trim();
    if (!text) return;
    setInput('');
    useStore.setState({ busy: true });
    try {
      if (!useStore.getState().sessionId) {
        const id = await api.createSession();
        useStore.getState().setSession(id);
      }
      await api.sendMessage(useStore.getState().sessionId, text);
    } catch (e: any) {
      useStore.getState().pushFeed({ kind: 'error', id: 'err-' + Date.now(), message: String(e?.message ?? e) });
    } finally {
      useStore.setState({ busy: false });
    }
  };

  return (
    <div className="rv-app" data-theme={s.theme}>
      <TopBar page={page} setPage={setPage} />
      {s.workspace && (
        <RunStrip
          runs={s.runs}
          onOpen={(id) => useStore.getState().setDrawerRun(id)}
          onCancel={(id) => api.cancelRun(id).catch(() => {})}
        />
      )}
      <div className="rv-main">
        <LeftPanel setPage={setPage} />
        <div className="rv-center">
          {page === 'chat' ? (
            <>
              <div className="rv-feed" ref={feedRef}>
                {s.feed.length === 0 && (
                  <div className="rv-empty">
                    选一个工作区，然后开始对话。Polo 动手前会先问自己（self_check），拿不准会反问你，看到硬伤会反驳你。
                  </div>
                )}
                {s.feed.map((f) => renderFeedItem(f))}
              </div>
              <div className="rv-composer">
                <div
                  className="rv-resize-handle"
                  role="separator"
                  aria-orientation="horizontal"
                  aria-label="拖动调整输入框高度"
                  title="拖动调整输入框高度"
                  onPointerDown={startDrag}
                  onPointerMove={onDrag}
                  onPointerUp={endDrag}
                  onPointerCancel={endDrag}
                >
                  <span className="rv-resize-grip" />
                </div>
                <textarea
                  className="rv-input"
                  style={{ height: inputH }}
                  value={input}
                  placeholder="说点什么…（Enter 发送，Shift+Enter 换行）"
                  onChange={(e) => setInput(e.target.value)}
                  onKeyDown={(e) => {
                    if (e.key === 'Enter' && !e.shiftKey) {
                      e.preventDefault();
                      send();
                    }
                  }}
                />
                <button className="rv-btn rv-btn-thick" onClick={send} disabled={s.busy}>
                  发送
                </button>
              </div>
            </>
          ) : (
            <PageView page={page} />
          )}
        </div>
        <RightPanel />
      </div>
    </div>
  );
}

function renderFeedItem(f: any): React.ReactNode {
  switch (f.kind) {
    case 'msg':
      return (
        <div key={f.id} className={'rv-msg ' + (f.role === 'user' ? 'rv-msg-user' : 'rv-msg-assistant')}>
          <div className="rv-row rv-msg-role">
            <span className="rv-label">{f.role === 'user' ? '你' : 'POLO'}</span>
            {f.tag && <span className="rv-tag rv-tag-soft">{f.tag}</span>}
          </div>
          <div className="rv-msg-body">{f.content}</div>
        </div>
      );
    case 'selfcheck':
      return <SelfCheckCard key={f.id} sc={f.sc} />;
    case 'clarification':
      return (
        <ClarificationCard
          key={f.id}
          card={f.card}
          answer={f.answer}
          onAnswer={async (optionId) => {
            useStore.getState().answerClarificationLocal(f.id, optionId);
            await api.clarificationAnswer(f.card.clarificationId, optionId, '');
          }}
        />
      );
    case 'objection':
      return (
        <ObjectionCard
          key={f.id}
          card={f.card}
          choice={f.choice}
          onResolve={async (choice) => {
            useStore.getState().resolveObjectionLocal(f.id, choice);
            await api.objectionResolve(f.card.objectionId, choice);
          }}
        />
      );
    case 'approval':
      return (
        <ApprovalDialog
          key={f.id}
          req={f.req}
          decision={f.decision}
          onRespond={async (decision) => {
            useStore.getState().resolveApprovalLocal(f.id, decision);
            await api.approvalRespond(f.req.approvalId, decision);
          }}
        />
      );
    case 'observation':
      return <ObservationCard key={f.id} obs={f.obs} />;
    case 'route':
      return (
        <div key={f.id}>
          <RouteTag disposition={f.disposition} runId={f.runId} reason={f.reason} />
        </div>
      );
    case 'run_done':
      return (
        <div key={f.id} className="rv-card rv-card-ok rv-corner-frame">
          <div className="rv-card-head">
            <span className="rv-tag rv-tag-ok">任务完成</span>
            <span className="rv-tag rv-tag-soft rv-mono">{f.runId.split('-')[0]}</span>
          </div>
          <div className="rv-msg-body">{f.content}</div>
        </div>
      );
    case 'error':
      return (
        <div key={f.id} className="rv-card rv-card-danger">
          <span className="rv-tag rv-tag-danger">错误</span> {f.message}
        </div>
      );
    default:
      return null;
  }
}

function TopBar({ page, setPage }: { page: string; setPage: (p: any) => void }) {
  const ws = useStore((s) => s.workspace);
  const note = useStore((s) => s.providerNote);
  return (
    <div className="rv-topbar">
      <img src="./logo.png" alt="Polo" className="rv-seal-logo" />
      <span className="rv-seal">POLO AGENT</span>
      <span className="rv-label">{ws ? ws.root : '未打开工作区'}</span>
      {note && (
        <span className="rv-tag rv-tag-soft" title="当前使用的模型 / provider 状态">
          {note}
        </span>
      )}
      <span className="rv-grow" />
      {['chat', 'skills', 'mcp', 'watch', 'settings'].map((p) => (
        <button key={p} className="rv-btn" style={{ opacity: page === p ? 1 : 0.6 }} onClick={() => setPage(p)}>
          {({ chat: '对话', skills: '技能', mcp: 'MCP', watch: '监听', settings: '设置' } as any)[p]}
        </button>
      ))}
    </div>
  );
}

function LeftPanel({ setPage }: { setPage: (p: any) => void }) {
  const s = useStore();
  // 点选式目录选择器（应用内自绘，跟随主题；能点进去、跳盘、敲路径）
  const open = async () => {
    const dir = await uiPickDir({
      title: '选择工作区',
      message: '点进去选一个目录，或直接在地址栏敲路径后回车。',
      defaultValue: s.workspace?.root ?? '',
      okText: '选择此目录',
    });
    if (!dir) return;
    await doOpen(dir);
  };

  const doOpen = async (dir: string) => {
    try {
      const info = await api.openWorkspace(dir);
      useStore.getState().setWorkspace(info as WorkspaceInfo);
      useStore.getState().rememberWorkspace(info.root);
      const id = await api.createSession();
      useStore.getState().setSession(id);
      useStore.getState().reset();
      const skills = await api.skillList();
      useStore.getState().setSkills(skills);
    } catch (e: any) {
      await uiAlert({ title: '打开失败', message: String(e?.message ?? e) });
    }
  };

  // 手输路径（极简备用入口）
  const openByTyping = async () => {
    const dir = await uiPrompt({
      title: '手动输入工作区路径',
      message: '工作区目录的绝对路径（例如 C:\\work\\my-project）',
      placeholder: 'C:\\work\\my-project',
      okText: '打开',
      suggestions: useStore.getState().recentWorkspaces,
    });
    if (!dir) return;
    await doOpen(dir);
  };
  return (
    <div className="rv-left">
      <div className="rv-label">工作区</div>
      <div className="rv-row" style={{ margin: '6px 0 12px' }}>
        <button className="rv-btn" onClick={open} title="用系统文件夹选择框选一个目录">
          {s.workspace ? '切换工作区' : '选择工作区'}
        </button>
        <button className="rv-btn" onClick={openByTyping} title="手动输入目录路径">
          手输
        </button>
      </div>
      <hr className="rv-divider" />
      <div className="rv-label">会话</div>
      <div className="rv-scroll-list" style={{ marginTop: 6 }}>
        {s.sessions.length === 0 && <div className="rv-empty">（暂无会话）</div>}
      </div>
      <hr className="rv-divider" />
      <div className="rv-label">技能 ({s.skills.length})</div>
      <div className="rv-scroll-list" style={{ marginTop: 6 }}>
        {s.skills.map((k) => (
          <div key={k.name} className="rv-item" onClick={() => setPage('skills')}>
            <div className="rv-truncate">{k.name}</div>
            <div className="rv-small rv-dim rv-truncate">{k.description}</div>
          </div>
        ))}
      </div>
      <hr className="rv-divider" />
      <div className="rv-label">MCP ({s.activatedMCP.length})</div>
      <hr className="rv-divider" />
      <div className="rv-label">监听 ({s.watchers.length})</div>
    </div>
  );
}

function RightPanel() {
  const s = useStore();
  if (s.rightCollapsed) {
    return (
      <div className="rv-right rv-right-collapsed">
        <button className="rv-btn" onClick={() => useStore.getState().toggleRight()} title="展开"></button>
      </div>
    );
  }
  const sc = s.lastSelfCheck;
  return (
    <div className="rv-right">
      <div className="rv-row">
        <span className="rv-label">本次自问</span>
        <span className="rv-grow" />
        <button className="rv-btn" style={{ padding: '2px 6px' }} onClick={() => useStore.getState().toggleRight()}>›</button>
      </div>
      {sc ? <SelfCheckCard sc={sc} /> : <div className="rv-empty">还没有自问记录</div>}
      <hr className="rv-divider" />
      <div className="rv-label">已加载技能</div>
      <div className="rv-scroll-list" style={{ marginTop: 6 }}>
        {s.loadedSkills.length === 0 ? <div className="rv-empty">（无）</div> : s.loadedSkills.map((k) => <span key={k} className="rv-tag rv-tag-ok">{k}</span>)}
      </div>
      <hr className="rv-divider" />
      <div className="rv-label">已激活 MCP</div>
      <div className="rv-scroll-list" style={{ marginTop: 6 }}>
        {s.activatedMCP.length === 0 ? <div className="rv-empty">（无）</div> : s.activatedMCP.map((k) => <span key={k} className="rv-tag">{k}</span>)}
      </div>
      <hr className="rv-divider" />
      <div className="rv-label">任务列表</div>
      <div className="rv-scroll-list" style={{ marginTop: 6 }}>
        {Object.values(s.runs).length === 0 ? (
          <div className="rv-empty">（无）</div>
        ) : (
          Object.values(s.runs).map((r: any) => (
            <div key={r.runId} className="rv-item" onClick={() => useStore.getState().setDrawerRun(r.runId)}>
              <div className="rv-row">
                <span className="rv-truncate rv-grow">{r.goal || r.runId}</span>
                <span className="rv-tag rv-tag-soft">{stateLabel(r.state)}</span>
              </div>
            </div>
          ))
        )}
      </div>
      <hr className="rv-divider" />
      <div className="rv-label">子 Agent</div>
      <div style={{ marginTop: 6 }}>
        {Object.entries(s.subAgents).length === 0 ? (
          <div className="rv-empty">（无）</div>
        ) : (
          Object.entries(s.subAgents).map(([rid, list]) => <SubAgentBoard key={rid} list={list} />)
        )}
      </div>
      <hr className="rv-divider" />
      <div className="rv-label">上下文用量</div>
      <div className="rv-small rv-dim" style={{ marginTop: 6 }}>{s.lastSeq} 条事件</div>
    </div>
  );
}

function PageView({ page }: { page: string }) {
  if (page === 'skills') return <SkillsPage />;
  if (page === 'mcp') return <MCPPage />;
  if (page === 'watch') return <WatchPage />;
  if (page === 'settings') return <SettingsPage />;
  return null;
}

function SkillsPage() {
  const s = useStore();
  return (
    <div className="rv-feed">
      <div className="rv-label">技能管理</div>
      <div className="rv-row">
        <button
          className="rv-btn"
          onClick={async () => {
            const path = await uiPrompt({
              title: '导入 Skill',
              message: 'Skill 的目录，或 .zip 的绝对路径',
              placeholder: 'C:\\work\\skills\\my-skill 或 C:\\work\\my-skill.zip',
              okText: '导入',
            });
            if (!path) return;
            try {
              await api.skillImport(path, 'overwrite');
              const list = await api.skillRefresh();
              useStore.getState().setSkills(list);
            } catch (e: any) {
              await uiAlert({ title: '导入失败', message: String(e?.message ?? e) });
            }
          }}
        >
          导入 Skill
        </button>
        <button
          className="rv-btn"
          onClick={async () => useStore.getState().setSkills(await api.skillRefresh())}
        >
          刷新索引
        </button>
      </div>
      <hr className="rv-divider" />
      <div className="rv-scroll-list">
        {s.skills.map((k) => (
          <div key={k.name} className="rv-card">
            <div className="rv-row">
              <span className="rv-tag">{k.name}</span>
              {!k.valid && <span className="rv-tag rv-tag-danger">解析失败</span>}
              <span className="rv-tag rv-tag-soft">{k.source}</span>
              <span className="rv-grow" />
              <button
                className="rv-btn rv-btn-danger"
                onClick={async () => {
                  if (
                    !(await uiConfirm({
                      title: '删除技能',
                      message: `删除技能 ${k.name}？它会把 .agent/skill/${k.name} 整个目录删掉。`,
                      danger: true,
                      okText: '删除',
                    }))
                  )
                    return;
                  await api.skillRemove(k.name);
                  useStore.getState().setSkills(await api.skillRefresh());
                }}
              >
                删除
              </button>
            </div>
            <div className="rv-small" style={{ marginTop: 6 }}>{k.description}</div>
            {k.error && <div className="rv-small" style={{ color: '#c94c4c' }}>{k.error}</div>}
            <div className="rv-mono rv-small" style={{ opacity: 0.7 }}>{k.bodyChars} 字 · {k.updatedAt}</div>
          </div>
        ))}
      </div>
    </div>
  );
}

function MCPPage() {
  const [cfg, setCfg] = useState('{\n  "name": "weather",\n  "transport": "stdio",\n  "command": "npx",\n  "args": ["-y", "@example/weather-mcp"],\n  "enabled": true,\n  "description": "查天气"\n}');
  return (
    <div className="rv-feed">
      <div className="rv-label">MCP 管理</div>
      <textarea className="rv-input" style={{ minHeight: 180 }} value={cfg} onChange={(e) => setCfg(e.target.value)} />
      <div className="rv-row" style={{ marginTop: 8 }}>
        <button
          className="rv-btn"
          onClick={async () => {
            try {
              await api.mcpSave(cfg);
              await uiAlert({ title: '已保存', message: 'MCP 配置已写入 .agent/mcp/' });
            } catch (e: any) {
              await uiAlert({ title: '保存失败', message: String(e?.message ?? e) });
            }
          }}
        >
          保存配置
        </button>
      </div>
    </div>
  );
}

function WatchPage() {
  const s = useStore();
  return (
    <div className="rv-feed">
      <div className="rv-label">监听管理</div>
      <div className="rv-scroll-list">
        {s.watchers.map((w) => (
          <div key={w.id} className="rv-card rv-row">
            <span className="rv-tag">{w.id}</span>
            <span className="rv-tag rv-tag-soft">{w.type}</span>
            <span className="rv-grow rv-truncate rv-mono">{w.path || w.server || w.rrule || ''}</span>
            <span className="rv-small rv-dim">{w.sink}</span>
            <button className="rv-btn rv-btn-danger" onClick={async () => { await api.watchRemove(w.id); }}>移除</button>
          </div>
        ))}
        {s.watchers.length === 0 && <div className="rv-empty">（还没有监听）</div>}
      </div>
    </div>
  );
}

function SettingsPage() {
  const s = useStore();
  const [models, setModels] = useState<any>(null);
  const [testing, setTesting] = useState<string>('');
  const [testMsg, setTestMsg] = useState<Record<string, string>>({});

  const reload = async () => {
    try {
      const m = await api.modelsGet();
      setModels(m);
    } catch {
      /* 桥接没就绪 */
    }
  };

  useEffect(() => {
    reload();
  }, []);

  const run = async (fn: () => Promise<any>, after?: () => void) => {
    try {
      await fn();
      await reload();
      after?.();
    } catch (e: any) {
      await uiAlert({ title: '操作失败', message: String(e?.message ?? e) });
    }
  };

  return (
    <div className="rv-feed">
      <div className="rv-label">设置</div>

      <div className="rv-card rv-corner-frame">
        <div className="rv-label">主题</div>
        <div className="rv-row" style={{ marginTop: 6 }}>
          <button
            className="rv-btn"
            title="复古（羊皮纸）"
            onClick={() => {
              useStore.getState().setTheme('retro');
              api.settingsSet(JSON.stringify({ theme: 'retro' })).catch(() => {});
            }}
          >
            复古{useStore.getState().theme === 'retro' ? ' ●' : ''}
          </button>
          <button
            className="rv-btn"
            title="终端风（黑底绿字）"
            onClick={() => {
              useStore.getState().setTheme('terminal');
              api.settingsSet(JSON.stringify({ theme: 'terminal' })).catch(() => {});
            }}
          >
            终端{useStore.getState().theme === 'terminal' ? ' ●' : ''}
          </button>
        </div>
        <div className="rv-small rv-dim" style={{ marginTop: 6 }}>
          终端风只改配色和字体，界面结构不变。
        </div>
      </div>

      <div className="rv-card rv-corner-frame">
        <div className="rv-label">审批模式</div>
        <div className="rv-row" style={{ marginTop: 6 }}>
          <button className="rv-btn" onClick={() => api.settingsSet(JSON.stringify({ approvalMode: 'auto' }))}>
            auto（默认）
          </button>
          <button className="rv-btn" onClick={() => api.settingsSet(JSON.stringify({ approvalMode: 'manual' }))}>
            manual（每个写操作都要确认）
          </button>
        </div>
        <div className="rv-small rv-dim" style={{ marginTop: 6 }}>
          当前：{models?.approvalMode ?? s.settings?.approvalMode ?? '—'}
          ｜ auto = 不弹审批框（连删除/覆盖/跑命令也不拦）；manual = 每个写操作都先问你
        </div>
      </div>

      <div className="rv-card rv-corner-frame">
        <div className="rv-row">
          <span className="rv-label">模型卡片</span>
          <span className="rv-grow" />
          <button className="rv-btn" onClick={reload}>刷新</button>
        </div>
        <div className="rv-small rv-dim" style={{ marginTop: 4 }}>
          API key 不落盘，只从环境变量读。改完环境变量要重启 Polo。
        </div>

        <hr className="rv-divider" />
        <div className="rv-label">已配置</div>
        {(models?.cards ?? []).length === 0 && <div className="rv-empty">（还没有模型卡，从下面的内置卡里加一张）</div>}
        {(models?.cards ?? []).map((c: any) => (
          <div key={c.id} className="rv-item" style={{ cursor: 'default' }}>
            <div className="rv-row">
              <span className="rv-tag">{c.name}</span>
              <span className="rv-tag rv-tag-soft rv-mono">{c.model}</span>
              {c.isMain && <span className="rv-tag rv-tag-ok">主模型</span>}
              {c.isChat && <span className="rv-tag rv-tag-ok">对话轨</span>}
              <span className="rv-grow" />
              {c.keySet ? (
                <span className="rv-tag rv-tag-ok">KEY 已设</span>
              ) : c.protocol === 'fake' ? (
                <span className="rv-tag rv-tag-soft">无需 KEY</span>
              ) : (
                <span className="rv-tag rv-tag-warn">缺 {c.apiKeyEnv}</span>
              )}
            </div>
            <div className="rv-mono rv-small rv-dim" style={{ marginTop: 4 }}>
              {c.protocol} · {c.baseUrl || '(本地)'} · ctx {c.contextWindow || '—'} / out {c.maxOutputTokens || '—'}
            </div>
            <div className="rv-row" style={{ marginTop: 6 }}>
              <button className="rv-btn" disabled={c.isMain} onClick={() => run(() => api.modelSetMain(c.id))}>
                设为主模型
              </button>
              <button className="rv-btn" disabled={c.isChat} onClick={() => run(() => api.modelSetChat(c.id))}>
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
                  run(() => api.modelRemove(c.id));
                }}
              >
                删除
              </button>
            </div>
            {testMsg[c.id] && <div className="rv-small" style={{ marginTop: 4 }}>{testMsg[c.id]}</div>}
          </div>
        ))}

        <hr className="rv-divider" />
        <div className="rv-label">内置模型卡（一键添加）</div>
        {(models?.presets ?? []).map((p: any) => (
          <div key={p.id} className="rv-item" style={{ cursor: 'default' }}>
            <div className="rv-row">
              <span className="rv-tag">{p.name}</span>
              <span className="rv-tag rv-tag-soft rv-mono">{p.model}</span>
              <span className="rv-grow" />
              <button
                className="rv-btn"
                disabled={p.installed}
                onClick={() => run(() => api.modelAddPreset(p.id))}
              >
                {p.installed ? '已添加' : '添加'}
              </button>
            </div>
            <div className="rv-mono rv-small rv-dim" style={{ marginTop: 4 }}>
              {p.protocol} · {p.baseUrl} · ctx {p.contextWindow} / out {p.maxOutputTokens} · 需要 {p.apiKeyEnv || '（无）'}
            </div>
            <div className="rv-small" style={{ marginTop: 4 }}>{p.note}</div>
            {p.verified && <div className="rv-small rv-dim">✓ {p.verified}</div>}
          </div>
        ))}
      </div>

      <div className="rv-card rv-corner-frame">
        <div className="rv-label">偏好记忆</div>
        <pre className="rv-mono" style={{ margin: '6px 0 0' }}>{JSON.stringify(s.prefs ?? {}, null, 2)}</pre>
        <button
          className="rv-btn rv-btn-danger"
          style={{ marginTop: 8 }}
          onClick={async () => {
            await api.prefSet('ask_policy', 'default');
            await api.prefSet('objection_policy', 'default');
          }}
        >
          清空偏好
        </button>
      </div>
    </div>
  );
}

// Run 抽屉（实时流 + 插话）
export function RunDrawer() {
  const s = useStore();
  if (!s.drawerRunId) return null;
  const run = s.runs[s.drawerRunId];
  const subs = s.subAgents[s.drawerRunId] ?? [];
  return (
    <div className="rv-modal-mask" onClick={() => useStore.getState().setDrawerRun(null)}>
      <div className="rv-modal" onClick={(e) => e.stopPropagation()}>
        <div className="rv-row">
          <span className="rv-label">任务抽屉</span>
          <span className="rv-tag rv-mono">{s.drawerRunId}</span>
          <span className="rv-grow" />
          <button className="rv-btn" onClick={() => useStore.getState().setDrawerRun(null)}>×</button>
        </div>
        <hr className="rv-divider" />
        {run ? (
          <>
            <div style={{ fontSize: 14 }}>{run.goal}</div>
            <div className="rv-row" style={{ marginTop: 8 }}>
              <span className="rv-tag rv-tag-soft">{stateLabel(run.state)}</span>
              <PhaseStrip phase={run.phase} />
            </div>
          </>
        ) : (
          <div className="rv-empty">没有这个 Run 的信息</div>
        )}
        <hr className="rv-divider" />
        <div className="rv-label">子 Agent</div>
        <SubAgentBoard list={subs} />
      </div>
    </div>
  );
}

export default App;
