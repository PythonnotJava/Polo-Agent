import type { ObjectionCard as Card } from './protocol';

// 反驳卡片：证据 + 后果 + 替代方案 + 用户裁决
export function ObjectionCard({
  card,
  choice,
  onResolve,
}: {
  card: Card;
  choice?: 'accept' | 'override';
  onResolve: (choice: 'accept' | 'override') => void;
}) {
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
          <button className="rv-btn rv-btn-ok" onClick={() => onResolve('accept')}>
            按建议改
          </button>
          <button className="rv-btn rv-btn-danger" onClick={() => onResolve('override')}>
            仍然我的
          </button>
        </div>
      )}
      {resolved && (
        <div className="rv-small" style={{ marginTop: 8 }}>
          {choice === 'accept' ? '已选择：按建议改。' : '已选择：仍然我的（将按你的方案执行，并保留意见）。'}
        </div>
      )}
    </div>
  );
}

export default ObjectionCard;
