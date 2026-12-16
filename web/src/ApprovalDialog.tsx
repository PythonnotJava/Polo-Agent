import type { ApprovalRequest } from './protocol';

export function ApprovalDialog({
  req,
  decision,
  onRespond,
}: {
  req: ApprovalRequest;
  decision?: string;
  onRespond: (decision: 'approve' | 'reject' | 'always') => void;
}) {
  const resolved = decision !== undefined;
  return (
    <div className="rv-card rv-card-danger rv-corner-frame">
      <div className="rv-card-head">
        <span className="rv-tag rv-tag-danger">审批请求</span>
        <span className="rv-tag rv-mono">{req.tool}</span>
        {req.irreversible && <span className="rv-tag rv-tag-warn">不可逆</span>}
      </div>
      <pre className="rv-mono" style={{ margin: 0, whiteSpace: 'pre-wrap', maxHeight: 200, overflow: 'auto' }}>
        {JSON.stringify(req.args, null, 2)}
      </pre>
      {req.diff && (
        <pre className="rv-mono" style={{ marginTop: 8, whiteSpace: 'pre-wrap', maxHeight: 240, overflow: 'auto', borderTop: '2px solid #8b4513', paddingTop: 8 }}>
          {req.diff}
        </pre>
      )}
      {!resolved ? (
        <div className="rv-row" style={{ marginTop: 10 }}>
          <button className="rv-btn rv-btn-ok" onClick={() => onRespond('approve')}>
            同意
          </button>
          <button className="rv-btn rv-btn-danger" onClick={() => onRespond('reject')}>
            拒绝
          </button>
          <button className="rv-btn" onClick={() => onRespond('always')}>
            本会话都放行
          </button>
        </div>
      ) : (
        <div className="rv-small" style={{ marginTop: 8 }}>已处理：{decision}</div>
      )}
    </div>
  );
}

export default ApprovalDialog;
