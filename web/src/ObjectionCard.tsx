import { CardReply, useCardReply } from './CardReply';
import type { ObjectionCard as Card } from './protocol';

// 反驳卡片：证据 + 后果 + 替代方案 + 用户裁决
export function ObjectionCard({
  card,
  choice,
  replyText,
  onResolve,
}: {
  card: Card;
  choice?: 'accept' | 'override' | 'custom';
  replyText?: string;
  onResolve: (choice: string, text: string) => Promise<void>;
}) {
  const { pending, submit, error } = useCardReply(onResolve);
  const resolved = choice !== undefined;
  return (
    <div className={'rv-card rv-corner-frame ' + (card.stance === 'block' ? 'rv-card-danger' : 'rv-card-warn')}>
      {card.headline && <div className="rv-objection-yell">{card.headline}</div>}
      <div className="rv-card-head">
        <span className="rv-tag rv-tag-danger">反驳 · {card.stance === 'block' ? '阻断' : '警示'}</span>
        {card.unverified && <span className="rv-tag rv-tag-warn">证据未核实</span>}
        {card.actionHash && <span className="rv-tag rv-tag-soft rv-mono">{card.actionHash}</span>}
      </div>
      <dl className="rv-kv">
        <dt>我认同的目标</dt>
        <dd>{card.goal}</dd>
        <dt>具体问题</dt>
        <dd>{card.problem}</dd>
        <dt>证据</dt>
        <dd>
          {(card.evidence ?? []).map((e, i) => (
            <div key={i} className="rv-mono">· {e}</div>
          ))}
        </dd>
        <dt>后果</dt>
        <dd>{card.consequences}</dd>
        <dt>替代方案</dt>
        <dd>
          {(card.alternative ?? []).map((a, i) => (
            <div key={i}>· {a}</div>
          ))}
        </dd>
      </dl>
      <div style={{ marginTop: 8, fontSize: 14 }}>{card.question}</div>
      {!resolved && (
        <div className="rv-row" style={{ marginTop: 8 }}>
          <button className="rv-btn rv-btn-ok" disabled={pending} onClick={() => submit('accept')}>
            按建议改
          </button>
          <button className="rv-btn rv-btn-danger" disabled={pending} onClick={() => submit('override')}>
            仍然我的
          </button>
        </div>
      )}
      {!resolved && (
        <CardReply label="也可以直接写下你的方案" action="提交方案" pending={pending} error={error} submit={(text) => submit('custom', text)} />
      )}
      {resolved && (
        <div className="rv-small" style={{ marginTop: 8 }}>
          {choice === 'custom' ? <span className="rv-msg-body">你的方案 · {replyText}</span> : choice === 'accept' ? '已选择：按建议改。' : '已选择：仍然我的（将按你的方案执行，并保留意见）。'}
        </div>
      )}
    </div>
  );
}

export default ObjectionCard;
