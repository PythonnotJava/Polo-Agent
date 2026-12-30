import React, { useEffect, useRef, useState } from 'react';
import { useStore, type SessionItem } from './store';
import { api, onEvent } from './bridge';
import { RecoveryCards, observeRecovery } from './RecoveryCards';
import { uiAlert, uiConfirm, uiPickDir, uiPrompt } from './dialogs';
import { ModelsPanel } from './ModelsPanel';
import { WatchPanel } from './WatchPanel';
import { PrefsPanel } from './PrefsPanel';
import { SelfCheckCard } from './SelfCheckCard';
import { ClarificationCard } from './ClarificationCard';
import { ObjectionCard } from './ObjectionCard';
import { ApprovalDialog } from './ApprovalDialog';
import { RunStrip, RouteTag, ObservationCard, SubAgentBoard, PhaseStrip, stateLabel } from './components';
import type { EventEnvelope, WorkspaceInfo } from './protocol';

/** 重拉左侧会话列表。 */
async function reloadSessions() {
  try {
    const list = await api.listSessions();
    useStore.getState().setSessions(
      (list ?? []).map((x: any) => ({
        id: x.id ?? x.ID,
        title: x.title ?? x.Title ?? '新会话',
        updatedAt: x.updatedAt ?? x.UpdatedAt,
        createdAt: x.createdAt ?? x.CreatedAt,
      })),
    );
  } catch {
    /* 桥接没就绪：忽略 */
  }
}

/** 把某个会话的历史铺进 feed（重开 / 切会话时）。 */
async function loadHistory(sessionId: string) {
  if (!sessionId) return;
  try {
    const h = await api.history(sessionId);
    if (useStore.getState().sessionId !== sessionId) return;
    useStore.getState().applyHistory(h);
    // Run 的运行条也要跟着换（runs 里是快照，不是事件流）
    try {
      const runs = await api.runs(sessionId);
      if (useStore.getState().sessionId === sessionId) useStore.getState().setRuns(runs);
    } catch {
      /* 忽略 */
    }
  } catch {
    /* 没有历史就是这个会话还空着 */
  }
}

export function App() {
  const s = useStore();
  const [input, setInput] = useState('');
  const [page, setPage] = useState<'chat' | 'watch' | 'settings'>('chat');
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
    const off = onEvent((ev: EventEnvelope) => {
      observeRecovery(ev);
      useStore.getState().applyEvent(ev);
    });
    (async () => {
      try {
        const st = await api.getStatus();
        if (st?.providerNote) useStore.getState().setProviderNote(st.providerNote);
        if (st?.theme === 'terminal' || st?.theme === 'retro') useStore.getState().setTheme(st.theme);
        if (st?.workspace) {
          useStore.getState().setWorkspace(st.workspace);
          useStore.getState().rememberWorkspace(st.workspace.root);
          if (st.sessionId) useStore.getState().setSession(st.sessionId);
          const [w, o] = await Promise.all([api.watchers(), api.observations(200)]);
          useStore.getState().setWatchers(w ?? []);
          useStore.getState().setObservations(o ?? []);
          // 会话列表 + 当前会话的历史（重启后要把上次的对话铺回来）
          await reloadSessions();
          if (st.sessionId) await loadHistory(st.sessionId);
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

  // 思考计时：模型在回来的路上时，每 200ms 把秒数往上推（真值以 thinking.done 的 durationMs 为准）
  useEffect(() => {
    if (!s.thinking) return;
    const t = setInterval(() => useStore.getState().tickThinking(), 200);
    return () => clearInterval(t);
  }, [s.thinking]);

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
        <LeftPanel />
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
              <ThinkingBar />
              <RecoveryCards key={s.sessionId} sessionId={s.sessionId} />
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

async function sendCardFeedback(runId: string | undefined, message: string) {
  const { sessionId, runs } = useStore.getState();
  if (runId && ['running', 'queued', 'awaiting_user', 'paused'].includes(runs[runId]?.state)) {
    await api.routeOverride(sessionId, 'steer', runId, message);
  } else {
    await api.sendMessage(sessionId, message);
  }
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
          onAnswer={async (optionId, text) => {
            if (f.card.blocking) {
              await api.clarificationAnswer(f.card.clarificationId, optionId, text);
            } else {
              const label = f.card.options?.find((o: { id: string }) => o.id === optionId)?.label;
              await sendCardFeedback(f.card.runId, '补充回答「' + f.card.question + '」\n' + (text || label || optionId));
            }
            useStore.getState().answerClarificationLocal(f.id, optionId || text);
          }}
        />
      );
    case 'objection':
      return (
        <ObjectionCard
          key={f.id}
          card={f.card}
          choice={f.choice}
          replyText={f.replyText}
          onResolve={async (choice, text) => {
            if (f.card.stance === 'warn') {
              const answer = text || (choice === 'accept' ? '按建议改，' + f.card.alternative.join(' / ') : '保留我的方案');
              await sendCardFeedback(f.card.runId, '关于「' + f.card.problem + '」的决定\n' + answer);
            } else if (choice === 'custom') {
              await api.objectionReply(f.card.objectionId, text);
            } else {
              await api.objectionResolve(f.card.objectionId, choice);
            }
            useStore.getState().resolveObjectionLocal(f.id, choice as 'accept' | 'override' | 'custom', text);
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
    case 'retry':
      return (
        <div key={f.id} className="rv-card rv-card-warn">
          <div className="rv-card-head">
            <span className="rv-tag rv-tag-warn">自动重试 {f.attempt}/3</span>
            <span className="rv-tag rv-tag-soft rv-mono">没有进展，催它换个办法</span>
          </div>
          <div className="rv-small">{f.message}</div>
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

// 思考加载 + 计时条：模型在想的时候显示「思考中… N 秒」，落定后用上一轮耗时
function ThinkingBar() {
  const thinking = useStore((st) => st.thinking);
  const thinkingMs = useStore((st) => st.thinkingMs);
  const lastThinkMs = useStore((st) => st.lastThinkMs);
  if (!thinking && lastThinkMs <= 0) return null;
  const sec = (ms: number) => (ms / 1000).toFixed(ms < 10000 ? 1 : 0);
  return (
    <div className={"rv-thinking" + (thinking ? " rv-thinking-on" : " rv-thinking-done")}>
      {thinking ? (
        <>
          <span className="rv-thinking-dots" aria-hidden="true">
            <i />
            <i />
            <i />
          </span>
          <span>思考中… {sec(thinkingMs)} 秒</span>
        </>
      ) : (
        <span className="rv-thinking-done-label">已思考 {sec(lastThinkMs)} 秒</span>
      )}
    </div>
  );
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
      {['chat', 'watch', 'settings'].map((p) => (
        <button key={p} className="rv-btn" style={{ opacity: page === p ? 1 : 0.6 }} onClick={() => setPage(p)}>
          {({ chat: '对话', watch: '监听', settings: '设置' } as any)[p]}
        </button>
      ))}
    </div>
  );
}

function LeftPanel() {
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
      // 后端已经按这个工作区自己的 last_session 恢复了当前会话；这里只把它读回来。
      // 以前这里硬 createSession，结果每换一次工作区就多一个空会话、上次的对话看不见了。
      const st = await api.getStatus();
      useStore.getState().setSession(st?.sessionId ?? '');
      useStore.getState().reset();
      await reloadSessions();
      if (st?.sessionId) await loadHistory(st.sessionId);
      // reset 把 watchers / observations 清空了（它们是工作区级的）→ 立刻拉新工作区的那一份
      try {
        const [w, o] = await Promise.all([api.watchers(), api.observations(200)]);
        useStore.getState().setWatchers(w ?? []);
        useStore.getState().setObservations(o ?? []);
      } catch {
        /* 桥接没就绪 */
      }
    } catch (e: any) {
      await uiAlert({ title: '打开失败', message: String(e?.message ?? e) });
    }
  };

  // 新建会话：后端建 → 前端切过去 → 清掉上一屏的 feed
  const newSession = async () => {
    try {
      const id = await api.createSession();
      useStore.setState({ sessionId: id });
      useStore.getState().resetSession();
      useStore.getState().upsertSession(id, '新会话');
    } catch (e: any) {
      await uiAlert({ title: '新建会话失败', message: String(e?.message ?? e) });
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
      <div className="rv-row" style={{ marginBottom: 6 }}>
        <span className="rv-label">会话</span>
        <span className="rv-grow" />
        <button
          className="rv-btn"
          style={{ padding: '2px 8px' }}
          title="新建会话"
          disabled={!s.workspace}
          onClick={() => void newSession()}
        >
          ＋ 新会话
        </button>
      </div>
      <div className="rv-scroll-list">
        {s.sessions.length === 0 && <div className="rv-empty">（暂无会话）</div>}
        {s.sessions.map((se) => (
          <SessionRow key={se.id} se={se} active={se.id === s.sessionId} />
        ))}
      </div>
      <hr className="rv-divider" />
      <div className="rv-label">监听 ({s.watchers.length})</div>
    </div>
  );
}

/** 左侧会话列表的一行：点一下切过去，悬停出「改名 / 删除」。 */
function SessionRow({ se, active }: { se: SessionItem; active: boolean }) {
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState(se.title);

  const commit = async () => {
    const t = draft.trim();
    setEditing(false);
    if (!t || t === se.title) return;
    useStore.getState().upsertSession(se.id, t);
    try {
      await api.renameSession(se.id, t);
    } catch (e: any) {
      useStore.getState().upsertSession(se.id, se.title);
      await uiAlert({ title: '改名失败', message: String(e?.message ?? e) });
    }
  };

  const remove = async () => {
    const ok = await uiConfirm({
      title: '删除会话',
      message: `删掉「${se.title || '新会话'}」？它的消息和任务记录会一起删掉，不能恢复。`,
      danger: true,
      okText: '删除',
    });
    if (!ok) return;
    try {
      await api.deleteSession(se.id);
      useStore.getState().dropSession(se.id);
      if (active) {
        const next = useStore.getState().sessions[0];
        if (next) await switchTo(next.id);
        else useStore.getState().resetSession();
      }
    } catch (e: any) {
      await uiAlert({ title: '删除失败', message: String(e?.message ?? e) });
    }
  };

  return (
    <div
      className={'rv-item rv-session-row' + (active ? ' rv-item-active' : '')}
      title={se.title}
      onClick={() => {
        if (!editing && !active) void switchTo(se.id);
      }}
    >
      {editing ? (
        <input
          className="rv-session-input"
          autoFocus
          value={draft}
          onClick={(e) => e.stopPropagation()}
          onFocus={(e) => e.currentTarget.select()}
          onChange={(e) => setDraft(e.target.value)}
          onBlur={() => void commit()}
          onKeyDown={(e) => {
            if (e.key === 'Enter') void commit();
            if (e.key === 'Escape') {
              setDraft(se.title);
              setEditing(false);
            }
          }}
        />
      ) : (
        <span className="rv-truncate rv-grow">{se.title || '新会话'}</span>
      )}
      {!editing && (
        <span className="rv-session-actions" onClick={(e) => e.stopPropagation()}>
          <button
            className="rv-icon-btn"
            title="重命名"
            onClick={() => {
              setDraft(se.title);
              setEditing(true);
            }}
          >
            改名
          </button>
          <button className="rv-icon-btn" title="删除会话" onClick={() => void remove()}>
            删除
          </button>
        </span>
      )}
    </div>
  );
}

/** 切到某个会话：后端换当前会话 → 清当前屏 → 铺回它的历史。 */
async function switchTo(id: string) {
  try {
    await api.switchSession(id);
  } catch (e: any) {
    await uiAlert({ title: '切换会话失败', message: String(e?.message ?? e) });
    return;
  }
  useStore.getState().setSession(id);
  useStore.getState().resetSession();
  await loadHistory(id);
}

function RightPanel() {
  const s = useStore();
  const { hit, miss } = s.promptCache;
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
      {hit + miss > 0 && (
        <div className="rv-small" style={{ marginTop: 6 }} title="本次打开会话后，按服务端返回的输入 token 数累计，仅统计提供缓存数据的请求">
          缓存命中率 {((100 * hit) / (hit + miss)).toFixed(1)}%
          <div className="rv-dim">命中 {hit.toLocaleString()} / {(hit + miss).toLocaleString()} 输入 token</div>
        </div>
      )}
      <div className="rv-small rv-dim" style={{ marginTop: 6 }}>{s.lastSeq} 条事件</div>
    </div>
  );
}

function PageView({ page }: { page: string }) {
  if (page === 'watch') return <WatchPanel />;
  if (page === 'settings') return <SettingsPage />;
  return null;
}

function SettingsPage() {
  const s = useStore();
  const [models, setModels] = useState<any>(null);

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

      <ModelsPanel onSaved={reload} />
      <PrefsPanel />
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
