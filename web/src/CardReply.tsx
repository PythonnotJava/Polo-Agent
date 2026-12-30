import { useRef, useState } from 'react';

// 预设选项和自定义回答共用一次提交，失败时保留输入。
export function useCardReply(onSubmit: (choice: string, text: string) => Promise<void>) {
  const lock = useRef(false);
  const [pending, setPending] = useState(false);
  const [error, setError] = useState('');
  async function submit(choice: string, text = '') {
    if (lock.current) return;
    lock.current = true;
    setPending(true);
    setError('');
    try {
      await onSubmit(choice, text);
    } catch (err) {
      setError(String(err));
    } finally {
      lock.current = false;
      setPending(false);
    }
  }
  return { pending, error, submit };
}

export function CardReply({ label, action, pending, error, submit }: {
  label: string;
  action: string;
  pending: boolean;
  error: string;
  submit: (text: string) => void;
}) {
  const [draft, setDraft] = useState('');
  const send = () => {
    if (!pending && draft.trim()) submit(draft.trim());
  };
  return (
    <div style={{ marginTop: 10 }}>
      <div className="rv-row" style={{ flexWrap: 'wrap', alignItems: 'flex-end', gap: 8 }}>
        <textarea
          className="rv-input"
          aria-label={label}
          placeholder={label + '（Ctrl + Enter 提交）'}
          rows={2}
          style={{ minHeight: 58, minWidth: 'min(100%, 180px)', resize: 'vertical' }}
          value={draft}
          disabled={pending}
          onChange={(ev) => setDraft(ev.target.value)}
          onKeyDown={(ev) => {
            ev.stopPropagation();
            if ((ev.ctrlKey || ev.metaKey) && ev.key === 'Enter' && !ev.nativeEvent.isComposing) {
              ev.preventDefault();
              send();
            }
          }}
        />
        <button type="button" className="rv-btn rv-btn-ok" disabled={pending || !draft.trim()} onClick={send}>
          {pending ? '提交中…' : action}
        </button>
      </div>
      {error && <div role="alert" className="rv-small" style={{ marginTop: 6 }}>提交失败，{error}</div>}
    </div>
  );
}
