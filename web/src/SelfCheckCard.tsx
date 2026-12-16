import type { SelfCheck } from './protocol';

// 自问卡片（三问三答）
export function SelfCheckCard({ sc }: { sc: SelfCheck }) {
  const kindLabel: Record<string, string> = {
    solve: '要解决的问题',
    answer: '要回答的问题',
    chat: '闲聊',
  };
  const hitNames = [...(sc.skills ?? []).map((s) => s.name), ...(sc.mcps ?? []).map((m) => m.name)];
  return (
    <div className="rv-card rv-corner-frame">
      <div className="rv-card-head">
        <span className="rv-tag">SELF-CHECK 自问</span>
        <span className="rv-tag rv-tag-soft">{kindLabel[sc.kind] ?? sc.kind}</span>
        {hitNames.length === 0 ? (
          <span className="rv-tag rv-tag-soft">自问：无匹配技能 → 直接执行</span>
        ) : (
          <span className="rv-tag rv-tag-ok">命中：{hitNames.join(' / ')}</span>
        )}
      </div>
      <div className="rv-kv">
        <dt>分类</dt>
        <dd>{sc.kind}</dd>
        <dt>能力匹配</dt>
        <dd>
          {(sc.skills ?? []).length === 0 && (sc.mcps ?? []).length === 0
            ? '（无命中）'
            : [...(sc.skills ?? []).map((s) => `skill ${s.name}：${s.why}`), ...(sc.mcps ?? []).map((m) => `mcp ${m.name}：${m.why}`)].join('；')}
        </dd>
        <dt>被淘汰候选</dt>
        <dd>
          {(sc.candidates ?? []).length === 0
            ? '（无）'
            : (sc.candidates ?? []).map((c) => `${c.name}（${c.verdict}）：${c.why}`).join('；')}
        </dd>
        <dt>下一步</dt>
        <dd>{sc.next}</dd>
      </div>
    </div>
  );
}

export default SelfCheckCard;
