import type { ClarificationCard as Card } from './protocol';

export function ClarificationCard({
  card,
  answer,
  onAnswer,
}: {
  card: Card;
  answer?: string;
  onAnswer: (optionId: string, text?: string) => void;
}) {
  const answered = answer !== undefined && answer !== '';
  return (
    <div className="rv-card rv-corner-frame">
      <div className="rv-card-head">
        <span className="rv-tag">反问 · 需要你确认</span>
        {card.blocking ? <span className="rv-tag rv-tag-warn">阻塞该任务</span> : <span className="rv-tag rv-tag-soft">非阻塞</span>}
      </div>
      <div style={{ fontSize: 14, marginBottom: 6 }}>{card.question}</div>
      {card.understanding && (
        <div className="rv-msg-body rv-small" style={{ opacity: 0.85, marginBottom: 6 }}>
          我的理解：{card.understanding}
        </div>
      )}
      {card.options.map((o) => (
        <button
          key={o.id}
          className={'rv-option' + (answer === o.id ? ' rv-option-picked' : '')}
          disabled={answered}
          onClick={() => onAnswer(o.id)}
        >
          <span>
            {o.label}
            {card.default === o.id ? '（默认）' : ''}
          </span>
          {o.effect && <span className="rv-option-effect">{o.effect}</span>}
        </button>
      ))}
      {answered && <div className="rv-small" style={{ marginTop: 6 }}>已选 {answer}，继续执行。</div>}
    </div>
  );
}

export default ClarificationCard;
