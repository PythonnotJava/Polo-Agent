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
//
// kind='file' 是图片选择器（模型头像用）。**千万别改成 <input type=file>**：
// 它唤起的是 WebView2 原生文件对话框，关掉后窗口抢回焦点 → Wails onFocus →
// Chromium.Focus() → MoveFocus 返回 E_INVALIDARG → errorCallback 直接 os.Exit(1)，
// 整个进程无声无息消失（实测过，日志里只剩 "[WebView2 Error] The parameter is incorrect"）。
// 选完拿到的是绝对路径，交给 Go 的 MakeAvatar 裁成 100×100 再回前端。
// 字节数 → 人类可读
function fmtBytes(n: number): string {
  if (!n) return '0B';
  if (n < 1024) return n + 'B';
  if (n < 1024 * 1024) return (n / 1024).toFixed(0) + 'KB';
  return (n / 1024 / 1024).toFixed(1) + 'MB';
}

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

  // 图片选择器（kind='file'）状态：当前目录下的图片文件 + 已选中的那张
  const [files, setFiles] = useState<{ name: string; path: string; size: number }[]>([]);
  const [picked, setPicked] = useState('');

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
    if (req.kind === 'dir' || req.kind === 'file') {
      // 有初始值就落在那里，否则落在主目录（再退回盘符列表）
      setPicked('');
      setFiles([]);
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
      const isFileDlg = req?.kind === 'file';
      const ls = isFileDlg ? await api.listImages(target ?? '') : await api.listDirs(target ?? '');
      setCur(ls.path ?? '');
      setParent(ls.parent ?? '');
      setDrives(ls.drives ?? []);
      setDirs(ls.dirs ?? []);
      setFiles(isFileDlg ? (ls.files ?? []) : []);
      // 换了目录，之前选中的那张就不作数了（免得确认按钮把别的目录里的路径带出去）
      setPicked('');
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

  const ok = () =>
    finish(
      req.kind === 'prompt'
        ? value
        : req.kind === 'dir'
          ? cur
          : req.kind === 'file'
            ? picked
            : true,
    );
  const cancel = () =>
    finish(req.kind === 'prompt' ? null : req.kind === 'dir' || req.kind === 'file' ? null : false);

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
        className={'rv-modal rv-dialog' + (req.kind === 'dir' || req.kind === 'file' ? ' rv-dialog-dir' : '')}
        role="dialog"
        aria-modal="true"
        aria-label={title}
        onClick={(e) => e.stopPropagation()}
        onKeyDown={(e) => {
          if (e.key === 'Escape') {
            e.stopPropagation();
            cancel();
          } else if (e.key === 'Enter' && req.kind !== 'dir' && req.kind !== 'file') {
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

        {req.kind === 'file' && (
          <div className="rv-dirpick">
            <div className="rv-row rv-dirpick-bar">
              <span className="rv-dirpick-prompt">❯</span>
              <input
                className="rv-input rv-dirpick-path"
                value={dlgInput}
                placeholder="输入目录后回车，或从下面点选图片"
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

            <div className="rv-scroll-list rv-dirpick-list" role="listbox" aria-label="图片与子目录">
              {loading && <div className="rv-empty">读取中…</div>}
              {!loading && dirs.length === 0 && files.length === 0 && (
                <div className="rv-empty">
                  {cur ? '（这个目录里没有子目录也没有图片）' : '（没有可选的盘符）'}
                </div>
              )}
              {dirs.map((d) => (
                <div
                  key={d.path}
                  className="rv-item rv-dirpick-item"
                  role="option"
                  aria-selected={false}
                  title={d.path}
                  onClick={() => void goto(d.path)}
                >
                  <span className="rv-dirpick-icon">▸</span>
                  <span className="rv-truncate">{d.name}</span>
                </div>
              ))}
              {files.map((f) => (
                <div
                  key={f.path}
                  className={'rv-item rv-dirpick-item' + (picked === f.path ? ' rv-item-picked' : '')}
                  role="option"
                  aria-selected={picked === f.path}
                  title={f.path}
                  onClick={() => setPicked(f.path)}
                  onDoubleClick={() => {
                    setPicked(f.path);
                    finish(f.path);
                  }}
                >
                  <span className="rv-dirpick-icon">🖼</span>
                  <span className="rv-truncate">{f.name}</span>
                  <span className="rv-grow" />
                  <span className="rv-small rv-dim">{fmtBytes(f.size)}</span>
                </div>
              ))}
            </div>

            <div className="rv-dirpick-foot">
              <span className="rv-small rv-dim rv-truncate" title={picked}>
                已选：{picked || '（未选择图片）'}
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
            disabled={(req.kind === 'dir' && !cur) || (req.kind === 'file' && !picked)}
            autoFocus={req.kind !== 'prompt' && req.kind !== 'dir' && req.kind !== 'file'}
          >
            {req.okText ?? (req.kind === 'alert' ? '好' : req.kind === 'dir' ? '选择此目录' : req.kind === 'file' ? '选择这张' : '确定')}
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
