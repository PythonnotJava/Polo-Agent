import { useEffect, useRef, useState } from 'react';
import { useDialog, type DialogRequest } from './dialogs';
import { api } from './bridge';

// 主题化弹窗宿主：挂在 App 旁边（和 RunDrawer 一样的位置）。
// 样式全部走 rv-* 类 → 自动跟随 retro / terminal 两套配色。
//
// kind='dir' 时是一个自绘的目录选择器：
//   · 点目录进去、点「上一级」回来、点盘符跳盘
//   · 也能直接在地址栏敲路径 + 回车
//   · 点「选择此目录」确认当前目录
// 为什么不用系统对话框：WebView2 里 Wails 的 cfd.Show 会在消息循环里崩
// （[WebView2 Error] The parameter is incorrect），而且系统框不认 CSS 变量、不跟主题。
export function DialogHost() {
  const req = useDialog((s) => s.req);
  const close = useDialog((s) => s.close);
  const [value, setValue] = useState('');
  const [dlgInput, setDlgInput] = useState('');
  const inputRef = useRef<HTMLInputElement>(null);

  // 目录选择器状态
  const [cur, setCur] = useState('');
  const [parent, setParent] = useState('');
  const [drives, setDrives] = useState<{ name: string; path: string }[]>([]);
  const [dirs, setDirs] = useState<{ name: string; path: string }[]>([]);
  const [err, setErr] = useState('');
  const [loading, setLoading] = useState(false);

  useEffect(() => {
    if (!req) return;
    setValue(req.defaultValue ?? '');
    if (req.kind === 'prompt') {
      const t = setTimeout(() => {
        inputRef.current?.focus();
        inputRef.current?.select();
      }, 30);
      return () => clearTimeout(t);
    }
    if (req.kind === 'dir') {
      // 有初始值就落在那里，否则落在主目录（再退回盘符列表）
      void goto(req.defaultValue ?? '');
    }
  }, [req]);

  const goto = async (path: string) => {
    setErr('');
    setLoading(true);
    try {
      let target = path;
      if (!target) {
        try {
          target = await api.homeDir();
        } catch {
          target = '';
        }
      }
      const ls = await api.listDirs(target ?? '');
      setCur(ls.path ?? '');
      setParent(ls.parent ?? '');
      setDrives(ls.drives ?? []);
      setDirs(ls.dirs ?? []);
      if (ls.path) setDlgInput(ls.path);
    } catch (e: any) {
      setErr(String(e?.message ?? e));
      // 退回顶层盘符列表，别卡死
      try {
        const top = await api.listDirs('');
        setCur('');
        setParent('');
        setDrives(top.drives ?? []);
        setDirs([]);
      } catch {
        /* ignore */
      }
    } finally {
      setLoading(false);
    }
  };

  if (!req) return null;

  const finish = (v: any) => {
    const r = req;
    close();
    r.resolve(v);
  };

  const ok = () => finish(req.kind === 'prompt' ? value : req.kind === 'dir' ? cur : true);
  const cancel = () => finish(req.kind === 'prompt' ? null : req.kind === 'dir' ? null : false);

  const title =
    req.title ??
    (req.kind === 'prompt'
      ? '输入'
      : req.kind === 'confirm'
        ? '请确认'
        : req.kind === 'dir'
          ? '选择目录'
          : '提示');

  return (
    <div className="rv-modal-mask" onClick={cancel}>
      <div
        className={'rv-modal rv-dialog' + (req.kind === 'dir' ? ' rv-dialog-dir' : '')}
        role="dialog"
        aria-modal="true"
        aria-label={title}
        onClick={(e) => e.stopPropagation()}
        onKeyDown={(e) => {
          if (e.key === 'Escape') {
            e.stopPropagation();
            cancel();
          } else if (e.key === 'Enter' && req.kind !== 'dir') {
            e.stopPropagation();
            ok();
          }
        }}
      >
        <div className="rv-row">
          <span className="rv-label">{title}</span>
          <span className="rv-grow" />
          <button className="rv-btn" onClick={cancel} title="关闭">
            ×
          </button>
        </div>
        <hr className="rv-divider" />
        <div className="rv-dialog-body">{req.message}</div>

        {req.kind === 'prompt' && (
          <>
            <input
              ref={inputRef}
              className="rv-input rv-dialog-input"
              value={value}
              placeholder={req.placeholder ?? ''}
              aria-label={title}
              onChange={(e) => setValue(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter') {
                  e.preventDefault();
                  ok();
                } else if (e.key === 'Escape') {
                  e.preventDefault();
                  cancel();
                }
              }}
            />
            {(req.suggestions ?? []).length > 0 && (
              <div className="rv-dialog-suggest">
                {(req.suggestions ?? []).map((s) => (
                  <button
                    key={s}
                    className="rv-option rv-dialog-suggest-item"
                    onClick={() => setValue(s)}
                    title={s}
                  >
                    {s}
                  </button>
                ))}
              </div>
            )}
          </>
        )}

        {req.kind === 'dir' && (
          <div className="rv-dirpick">
            {/* 地址栏：可敲路径 + 回车跳过去 */}
            <div className="rv-row rv-dirpick-bar">
              <span className="rv-dirpick-prompt">❯</span>
              <input
                className="rv-input rv-dirpick-path"
                value={dlgInput}
                placeholder="输入路径后回车，或从下面点选"
                aria-label="目录路径"
                onChange={(e) => setDlgInput(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === 'Enter') {
                    e.preventDefault();
                    void goto(dlgInput.trim());
                  }
                }}
              />
              <button className="rv-btn" onClick={() => void goto(dlgInput.trim())}>
                跳转
              </button>
              <button
                className="rv-btn"
                disabled={!parent && !cur}
                title="上一级"
                onClick={() => void goto(parent || '')}
              >
                上级
              </button>
            </div>

            {/* 盘符（顶层/根目录时显示） */}
            {drives.length > 0 && (
              <div className="rv-row rv-dirpick-drives">
                {drives.map((d) => (
                  <button
                    key={d.path}
                    className={'rv-btn' + (cur === d.path ? ' rv-btn-ok' : '')}
                    onClick={() => void goto(d.path)}
                  >
                    {d.name}
                  </button>
                ))}
              </div>
            )}

            <div className="rv-scroll-list rv-dirpick-list" role="listbox" aria-label="子目录">
              {loading && <div className="rv-empty">读取中…</div>}
              {!loading && dirs.length === 0 && (
                <div className="rv-empty">{cur ? '（这个目录下没有子目录）' : '（没有可选的盘符）'}</div>
              )}
              {dirs.map((d) => (
                <div
                  key={d.path}
                  className={'rv-item rv-dirpick-item'}
                  role="option"
                  aria-selected={false}
                  title={d.path}
                  onClick={() => void goto(d.path)}
                >
                  <span className="rv-dirpick-icon">▸</span>
                  <span className="rv-truncate">{d.name}</span>
                </div>
              ))}
            </div>

            <div className="rv-dirpick-foot">
              <span className="rv-small rv-dim rv-truncate" title={cur}>
                当前：{cur || '（未选择）'}
              </span>
            </div>
            {err && <div className="rv-small rv-dirpick-err">{err}</div>}
          </div>
        )}

        <div className="rv-row rv-dialog-actions">
          {req.kind !== 'alert' && (
            <button className="rv-btn" onClick={cancel}>
              {req.cancelText ?? '取消'}
            </button>
          )}
          <button
            className={'rv-btn ' + (req.danger ? 'rv-btn-danger' : 'rv-btn-ok')}
            onClick={ok}
            disabled={req.kind === 'dir' && !cur}
            autoFocus={req.kind !== 'prompt' && req.kind !== 'dir'}
          >
            {req.okText ?? (req.kind === 'alert' ? '好' : req.kind === 'dir' ? '选择此目录' : '确定')}
          </button>
        </div>
      </div>
    </div>
  );
}

export default DialogHost;

// 给测试用的：直接读当前请求
export function currentDialog(): DialogRequest | null {
  return useDialog.getState().req;
}
