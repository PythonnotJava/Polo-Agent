// 主题化弹窗：替换浏览器原生 prompt / confirm / alert。
//
// 为什么必须自己画：WebView2 的原生弹窗是系统 UI，不认 CSS 变量，切到终端主题后
// 仍然是浅色系统框 —— 风格割裂。这里用一套 rv-* 的组件画，颜色全走 --rv-* 变量，
// 所以 retro / terminal 两套主题下自动换肤（终端风依然只改配色与字体，不改控件）。
//
// 用法：
//   const dir = await uiPrompt({ message: '工作区目录的绝对路径', defaultValue: '/x' });
//   if (!(await uiConfirm({ message: '删除这个技能？', danger: true }))) return;
//   await uiAlert({ message: '已保存' });

import { create } from 'zustand';

export type DialogKind = 'alert' | 'confirm' | 'prompt' | 'dir' | 'file';

export interface DialogRequest {
  id: number;
  kind: DialogKind;
  /** 标题（默认按 kind 给） */
  title?: string;
  message: string;
  /** prompt 的初始值 */
  defaultValue?: string;
  placeholder?: string;
  okText?: string;
  cancelText?: string;
  /** 危险操作：确认按钮用 rv-btn-danger */
  danger?: boolean;
  /** 可选的快捷选项（点一下直接填进输入框） */
  suggestions?: string[];
  /** 弹窗自己的 resolver：由 DialogHost 调用 */
  resolve: (value: any) => void;
}

interface DialogState {
  req: DialogRequest | null;
  open: (r: DialogRequest) => void;
  close: () => void;
}

let seq = 0;

export const useDialog = create<DialogState>((set) => ({
  req: null,
  open: (r) => set({ req: r }),
  close: () => set({ req: null }),
}));

function open2(kind: DialogKind, opts: Omit<DialogRequest, 'id' | 'kind' | 'resolve'>): Promise<any> {
  return new Promise((resolve) => {
    useDialog.getState().open({ id: ++seq, kind, resolve, ...opts });
  });
}

/** 目录选择器。返回选中的目录；取消返回 null。 */
export function uiPickDir(
  opts: string | (Omit<DialogRequest, 'id' | 'kind' | 'resolve'>),
): Promise<string | null> {
  const o = typeof opts === 'string' ? { message: opts } : opts;
  return open2('dir', o).then((v) => (typeof v === 'string' && v ? v : null));
}

/** 图片选择器（自绘，不走系统文件对话框）。返回选中图片的绝对路径；取消返回 null。 */
export function uiPickImage(
  opts: string | (Omit<DialogRequest, 'id' | 'kind' | 'resolve'>),
): Promise<string | null> {
  const o = typeof opts === 'string' ? { message: opts } : opts;
  return open2('file', o).then((v) => (typeof v === 'string' && v ? v : null));
}

/** 提示框（只有一个「好」）。 */
export function uiAlert(opts: string | (Omit<DialogRequest, 'id' | 'kind' | 'resolve'>)): Promise<void> {
  const o = typeof opts === 'string' ? { message: opts } : opts;
  return open2('alert', o).then(() => undefined);
}

/** 确认框（好 / 取消）。返回 true 表示点了确认。 */
export function uiConfirm(opts: string | (Omit<DialogRequest, 'id' | 'kind' | 'resolve'>)): Promise<boolean> {
  const o = typeof opts === 'string' ? { message: opts } : opts;
  return open2('confirm', o).then((v) => v === true);
}

/** 输入框。返回 null 表示取消。 */
export function uiPrompt(
  opts: string | (Omit<DialogRequest, 'id' | 'kind' | 'resolve'>),
): Promise<string | null> {
  const o = typeof opts === 'string' ? { message: opts } : opts;
  return open2('prompt', o).then((v) => (typeof v === 'string' ? v : null));
}
