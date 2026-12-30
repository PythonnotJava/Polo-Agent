// Package store 是 SQLite 持久层（modernc.org/sqlite，纯 Go，无 CGO）。
// 表：sessions / runs / messages / tool_calls / self_checks / clarifications /
// objections / approvals / watchers / prefs / kv / events。
package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// Store 是工作区级 SQLite 句柄。
type Store struct {
	db *sql.DB
	mu sync.Mutex // 串行化写事务（SQLite 单写者）
}

const schema = `
CREATE TABLE IF NOT EXISTS sessions (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  title TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS runs (
  id TEXT PRIMARY KEY,
  session_id TEXT NOT NULL,
  goal TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL DEFAULT 'queued',
  phase TEXT NOT NULL DEFAULT 'IDLE',
  parent_id TEXT NOT NULL DEFAULT '',
  lane TEXT NOT NULL DEFAULT 'task',
  budget_json TEXT NOT NULL DEFAULT '{}',
  transcript_json TEXT NOT NULL DEFAULT '[]',
  inbox_json TEXT NOT NULL DEFAULT '[]',
  error TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_runs_session ON runs(session_id);
CREATE TABLE IF NOT EXISTS messages (
  id TEXT PRIMARY KEY,
  session_id TEXT NOT NULL,
  run_id TEXT NOT NULL DEFAULT '',
  lane TEXT NOT NULL DEFAULT 'chat',
  role TEXT NOT NULL,
  content TEXT NOT NULL DEFAULT '',
  meta_json TEXT NOT NULL DEFAULT '{}',
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_messages_session ON messages(session_id, created_at);
CREATE TABLE IF NOT EXISTS tool_calls (
  id TEXT PRIMARY KEY,
  session_id TEXT NOT NULL,
  run_id TEXT NOT NULL DEFAULT '',
  call_id TEXT NOT NULL DEFAULT '',
  name TEXT NOT NULL,
  args_json TEXT NOT NULL DEFAULT '{}',
  result TEXT NOT NULL DEFAULT '',
  ok INTEGER NOT NULL DEFAULT 0,
  duration_ms INTEGER NOT NULL DEFAULT 0,
  status TEXT NOT NULL DEFAULT 'done',
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_toolcalls_run ON tool_calls(run_id);
CREATE TABLE IF NOT EXISTS self_checks (
  id TEXT PRIMARY KEY,
  session_id TEXT NOT NULL,
  run_id TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL DEFAULT 'solve',
  payload_json TEXT NOT NULL DEFAULT '{}',
  created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS clarifications (
  id TEXT PRIMARY KEY,
  session_id TEXT NOT NULL,
  run_id TEXT NOT NULL DEFAULT '',
  question TEXT NOT NULL DEFAULT '',
  understanding TEXT NOT NULL DEFAULT '',
  options_json TEXT NOT NULL DEFAULT '[]',
  default_id TEXT NOT NULL DEFAULT '',
  blocking INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL DEFAULT 'open',
  answer_option TEXT NOT NULL DEFAULT '',
  answer_text TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS objections (
  id TEXT PRIMARY KEY,
  session_id TEXT NOT NULL,
  run_id TEXT NOT NULL DEFAULT '',
  stance TEXT NOT NULL DEFAULT 'warn',
  action_hash TEXT NOT NULL DEFAULT '',
  payload_json TEXT NOT NULL DEFAULT '{}',
  status TEXT NOT NULL DEFAULT 'open',
  choice TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS approvals (
  id TEXT PRIMARY KEY,
  session_id TEXT NOT NULL,
  run_id TEXT NOT NULL DEFAULT '',
  call_id TEXT NOT NULL DEFAULT '',
  tool TEXT NOT NULL DEFAULT '',
  args_json TEXT NOT NULL DEFAULT '{}',
  status TEXT NOT NULL DEFAULT 'pending',
  created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS watchers (
  id TEXT PRIMARY KEY,
  session_id TEXT NOT NULL DEFAULT '',
  type TEXT NOT NULL,
  config_json TEXT NOT NULL DEFAULT '{}',
  created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS observations (
  id TEXT PRIMARY KEY,
  session_id TEXT NOT NULL DEFAULT '',
  watcher_id TEXT NOT NULL DEFAULT '',
  type TEXT NOT NULL DEFAULT '',
  summary TEXT NOT NULL DEFAULT '',
  events INTEGER NOT NULL DEFAULT 0,
  paths_json TEXT NOT NULL DEFAULT '[]',
  sink TEXT NOT NULL DEFAULT '',
  at TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_obs_created ON observations(created_at);
CREATE INDEX IF NOT EXISTS idx_obs_session ON observations(session_id, created_at);
CREATE TABLE IF NOT EXISTS prefs (
  key TEXT PRIMARY KEY,
  value_json TEXT NOT NULL DEFAULT 'null',
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS kv (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS events (
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  session_id TEXT NOT NULL,
  ts TEXT NOT NULL,
  lane TEXT NOT NULL DEFAULT 'chat',
  run_id TEXT NOT NULL DEFAULT '',
  type TEXT NOT NULL,
  payload_json TEXT NOT NULL DEFAULT '{}'
);
CREATE INDEX IF NOT EXISTS idx_events_session ON events(session_id, seq);
`

// Open 打开（必要时创建）一个工作区的 state.db 并跑迁移。
func Open(path string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store.open: %w", err)
	}
	// 纯 Go 驱动不支持真正的多连接并发写；用单连接串行化最稳。
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("store.open: 迁移失败: %w", err)
	}
	return &Store{db: db}, nil
}

// Close 关闭数据库。
func (s *Store) Close() error { return s.db.Close() }

// DB 暴露底层句柄（仅同包测试用）。
func (s *Store) DB() *sql.DB { return s.db }

func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }

// ---- 会话 ----

// DefaultSessionTitle 是新建会话的默认标题（拿到第一条用户消息后会被自动起名替换）。
const DefaultSessionTitle = "新会话"

// Session 是一次对话会话。
type Session struct {
	ID          string `json:"id"`
	WorkspaceID string `json:"workspaceId"`
	Title       string `json:"title"`
	CreatedAt   string `json:"createdAt"`
	UpdatedAt   string `json:"updatedAt"`
}

// EnsureSession 幂等创建会话（已存在则返回原有）。
func (s *Store) EnsureSession(id, wsID string) (*Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var se Session
	err := s.db.QueryRow(`SELECT id, workspace_id, title, created_at, updated_at FROM sessions WHERE id=?`, id).
		Scan(&se.ID, &se.WorkspaceID, &se.Title, &se.CreatedAt, &se.UpdatedAt)
	if err == nil {
		return &se, nil
	}
	ts := now()
	if _, err := s.db.Exec(`INSERT INTO sessions(id, workspace_id, title, created_at, updated_at) VALUES(?,?,?,?,?)`,
		id, wsID, DefaultSessionTitle, ts, ts); err != nil {
		return nil, err
	}
	return &Session{ID: id, WorkspaceID: wsID, Title: DefaultSessionTitle, CreatedAt: ts, UpdatedAt: ts}, nil
}

// ListSessions 按更新时间倒序返回会话。
func (s *Store) ListSessions() ([]Session, error) {
	rows, err := s.db.Query(`SELECT id, workspace_id, title, created_at, updated_at FROM sessions ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Session{}
	for rows.Next() {
		var se Session
		if err := rows.Scan(&se.ID, &se.WorkspaceID, &se.Title, &se.CreatedAt, &se.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, se)
	}
	return out, rows.Err()
}

// TouchSession 更新会话时间戳与标题。
func (s *Store) TouchSession(id, title string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if title != "" {
		_, err := s.db.Exec(`UPDATE sessions SET updated_at=?, title=? WHERE id=?`, now(), title, id)
		return err
	}
	_, err := s.db.Exec(`UPDATE sessions SET updated_at=? WHERE id=?`, now(), id)
	return err
}

// GetSession 取一个会话（不存在时返回 nil, nil）。
func (s *Store) GetSession(id string) (*Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var se Session
	err := s.db.QueryRow(`SELECT id, workspace_id, title, created_at, updated_at FROM sessions WHERE id=?`, id).
		Scan(&se.ID, &se.WorkspaceID, &se.Title, &se.CreatedAt, &se.UpdatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &se, nil
}

// SessionTitleCandidate 是「标题还是默认值、但有第一句用户消息可用」的会话。
type SessionTitleCandidate struct {
	ID   string
	Text string
}

// SessionsNeedingTitle 找标题还停在默认值（或空）的会话，并带上它的第一句用户消息。
// 老工作区里早就会话了、但当时还没做自动起名，打开时按这个补一次标题。
func (s *Store) SessionsNeedingTitle() ([]SessionTitleCandidate, error) {
	rows, err := s.db.Query(`SELECT s.id, COALESCE((
			SELECT m.content FROM messages m
			WHERE m.session_id = s.id AND m.role = 'user'
			ORDER BY m.created_at, m.id LIMIT 1), '')
		FROM sessions s
		WHERE TRIM(COALESCE(s.title,'')) = '' OR s.title = ?
		ORDER BY s.updated_at DESC`, DefaultSessionTitle)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SessionTitleCandidate{}
	for rows.Next() {
		var c SessionTitleCandidate
		if err := rows.Scan(&c.ID, &c.Text); err != nil {
			return nil, err
		}
		if strings.TrimSpace(c.Text) != "" {
			out = append(out, c)
		}
	}
	return out, rows.Err()
}

// RenameSession 只改标题（顺序按 updated_at 排，所以时间戳也一起刷新）。
func (s *Store) RenameSession(id, title string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE sessions SET title=?, updated_at=? WHERE id=?`, title, now(), id)
	return err
}

// DeleteSession 删掉一个会话以及它的全部从属数据：
// messages / runs / tool_calls / self_checks / clarifications / objections / approvals / events。
// watchers 与 observations 是工作区级的，不跟着会话删。
func (s *Store) DeleteSession(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	for _, t := range []string{
		"messages", "runs", "tool_calls", "self_checks",
		"clarifications", "objections", "approvals", "events",
	} {
		if _, err := tx.Exec(`DELETE FROM `+t+` WHERE session_id=?`, id); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM sessions WHERE id=?`, id); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// ---- 消息 ----

// Message 是一条落库消息。
type Message struct {
	ID        string `json:"id"`
	SessionID string `json:"sessionId"`
	RunID     string `json:"runId,omitempty"`
	Lane      string `json:"lane"`
	Role      string `json:"role"`
	Content   string `json:"content"`
	MetaJSON  string `json:"metaJson,omitempty"`
	CreatedAt string `json:"createdAt"`
}

// AddMessage 落一条消息。
func (s *Store) AddMessage(m Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m.CreatedAt == "" {
		m.CreatedAt = now()
	}
	if m.MetaJSON == "" {
		m.MetaJSON = "{}"
	}
	_, err := s.db.Exec(`INSERT INTO messages(id, session_id, run_id, lane, role, content, meta_json, created_at)
		VALUES(?,?,?,?,?,?,?,?)`, m.ID, m.SessionID, m.RunID, m.Lane, m.Role, m.Content, m.MetaJSON, m.CreatedAt)
	return err
}

// ListMessages 返回某会话的全部消息（时间正序）。
func (s *Store) ListMessages(sessionID string) ([]Message, error) {
	rows, err := s.db.Query(`SELECT id, session_id, run_id, lane, role, content, meta_json, created_at
		FROM messages WHERE session_id=? ORDER BY created_at, id`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Message{}
	for rows.Next() {
		var m Message
		if err := rows.Scan(&m.ID, &m.SessionID, &m.RunID, &m.Lane, &m.Role, &m.Content, &m.MetaJSON, &m.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ---- Run ----

// RunRow 是 runs 表的一行。
type RunRow struct {
	ID           string
	SessionID    string
	Goal         string
	State        string
	Phase        string
	ParentID     string
	Lane         string
	BudgetJSON   string
	TranscriptJS string
	InboxJSON    string
	Error        string
	CreatedAt    string
	UpdatedAt    string
}

// UpsertRun 写一行 Run（存在则更新）。
func (s *Store) UpsertRun(r RunRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.UpdatedAt == "" {
		r.UpdatedAt = now()
	}
	if r.CreatedAt == "" {
		r.CreatedAt = r.UpdatedAt
	}
	_, err := s.db.Exec(`INSERT INTO runs(id, session_id, goal, state, phase, parent_id, lane, budget_json, transcript_json, inbox_json, error, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET goal=excluded.goal, state=excluded.state, phase=excluded.phase,
		  parent_id=excluded.parent_id, lane=excluded.lane, budget_json=excluded.budget_json,
		  transcript_json=excluded.transcript_json, inbox_json=excluded.inbox_json,
		  error=excluded.error, updated_at=excluded.updated_at`,
		r.ID, r.SessionID, r.Goal, r.State, r.Phase, r.ParentID, r.Lane, r.BudgetJSON, r.TranscriptJS, r.InboxJSON, r.Error, r.CreatedAt, r.UpdatedAt)
	return err
}

// ListRuns 返回某会话的 Run（创建时间正序）。
func (s *Store) ListRuns(sessionID string) ([]RunRow, error) {
	return s.listRuns(sessionID, false)
}

// ListNetworkRuns avoids loading the entire transcript of every completed
// task when reopening a session.
func (s *Store) ListNetworkRuns(sessionID string) ([]RunRow, error) {
	return s.listRuns(sessionID, true)
}

func (s *Store) listRuns(sessionID string, networkOnly bool) ([]RunRow, error) {
	query := `SELECT id, session_id, goal, state, phase, parent_id, lane, budget_json, transcript_json, inbox_json, error, created_at, updated_at
		FROM runs WHERE session_id=?`
	if networkOnly {
		query += " AND state='interrupted' AND error<>''"
	}
	rows, err := s.db.Query(query+" ORDER BY created_at", sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RunRow{}
	for rows.Next() {
		var r RunRow
		if err := rows.Scan(&r.ID, &r.SessionID, &r.Goal, &r.State, &r.Phase, &r.ParentID, &r.Lane, &r.BudgetJSON, &r.TranscriptJS, &r.InboxJSON, &r.Error, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// MarkRunningInterrupted 把重启前仍 running / queued 的 Run 标为 interrupted（崩溃安全）。
func (s *Store) MarkRunningInterrupted() (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`UPDATE runs SET state='interrupted', updated_at=? WHERE state IN ('running','queued')`, now())
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// MarkOrphanToolCallsUnknown 把没有结果的工具调用标 unknown（不盲目重放）。
func (s *Store) MarkOrphanToolCallsUnknown() (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`UPDATE tool_calls SET status='unknown', ok=0 WHERE status='pending'`)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// ---- 工具调用 ----

// ToolCallRow 是 tool_calls 表的一行。
type ToolCallRow struct {
	ID        string
	SessionID string
	RunID     string
	CallID    string
	Name      string
	ArgsJSON  string
	Result    string
	OK        bool
	Duration  int64
	Status    string
	CreatedAt string
}

// BeginToolCall 在工具执行前落一条 pending（崩溃后会被标 unknown）。
func (s *Store) BeginToolCall(t ToolCallRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t.CreatedAt == "" {
		t.CreatedAt = now()
	}
	if t.Status == "" {
		t.Status = "pending"
	}
	_, err := s.db.Exec(`INSERT INTO tool_calls(id, session_id, run_id, call_id, name, args_json, result, ok, duration_ms, status, created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`, t.ID, t.SessionID, t.RunID, t.CallID, t.Name, t.ArgsJSON, t.Result, boolInt(t.OK), t.Duration, t.Status, t.CreatedAt)
	return err
}

// EndToolCall 回填结果。
func (s *Store) EndToolCall(id, result string, ok bool, durationMs int64, status string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if status == "" {
		status = "done"
	}
	_, err := s.db.Exec(`UPDATE tool_calls SET result=?, ok=?, duration_ms=?, status=? WHERE id=?`,
		result, boolInt(ok), durationMs, status, id)
	return err
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ListToolCalls 返回某 Run（runID 为空则全会话）的工具调用。
func (s *Store) ListToolCalls(sessionID, runID string) ([]ToolCallRow, error) {
	q := `SELECT id, session_id, run_id, call_id, name, args_json, result, ok, duration_ms, status, created_at FROM tool_calls WHERE session_id=?`
	args := []any{sessionID}
	if runID != "" {
		q += ` AND run_id=?`
		args = append(args, runID)
	}
	q += ` ORDER BY created_at, id`
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ToolCallRow{}
	for rows.Next() {
		var t ToolCallRow
		var ok int
		if err := rows.Scan(&t.ID, &t.SessionID, &t.RunID, &t.CallID, &t.Name, &t.ArgsJSON, &t.Result, &ok, &t.Duration, &t.Status, &t.CreatedAt); err != nil {
			return nil, err
		}
		t.OK = ok == 1
		out = append(out, t)
	}
	return out, rows.Err()
}

// ---- 自问 / 卡片 / 审批 ----

// SelfCheckRow 是一条自问记录。
type SelfCheckRow struct {
	ID        string
	SessionID string
	RunID     string
	Kind      string
	Payload   string
	CreatedAt string
}

func (s *Store) AddSelfCheck(r SelfCheckRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.CreatedAt == "" {
		r.CreatedAt = now()
	}
	_, err := s.db.Exec(`INSERT INTO self_checks(id, session_id, run_id, kind, payload_json, created_at) VALUES(?,?,?,?,?,?)`,
		r.ID, r.SessionID, r.RunID, r.Kind, r.Payload, r.CreatedAt)
	return err
}

func (s *Store) ListSelfChecks(sessionID, runID string) ([]SelfCheckRow, error) {
	q := `SELECT id, session_id, run_id, kind, payload_json, created_at FROM self_checks WHERE session_id=?`
	args := []any{sessionID}
	if runID != "" {
		q += ` AND run_id=?`
		args = append(args, runID)
	}
	rows, err := s.db.Query(q+` ORDER BY created_at, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SelfCheckRow{}
	for rows.Next() {
		var r SelfCheckRow
		if err := rows.Scan(&r.ID, &r.SessionID, &r.RunID, &r.Kind, &r.Payload, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ClarificationRow 是反问卡。
type ClarificationRow struct {
	ID            string
	SessionID     string
	RunID         string
	Question      string
	Understanding string
	OptionsJSON   string
	DefaultID     string
	Blocking      bool
	Status        string // open | answered | expired
	AnswerOption  string
	AnswerText    string
	CreatedAt     string
}

func (s *Store) AddClarification(c ClarificationRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.CreatedAt == "" {
		c.CreatedAt = now()
	}
	_, err := s.db.Exec(`INSERT INTO clarifications(id, session_id, run_id, question, understanding, options_json, default_id, blocking, status, answer_option, answer_text, created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, c.ID, c.SessionID, c.RunID, c.Question, c.Understanding, c.OptionsJSON, c.DefaultID, boolInt(c.Blocking), c.Status, c.AnswerOption, c.AnswerText, c.CreatedAt)
	return err
}

func (s *Store) AnswerClarification(id, optionID, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE clarifications SET status='answered', answer_option=?, answer_text=? WHERE id=?`, optionID, text, id)
	return err
}

func (s *Store) ListClarifications(sessionID string) ([]ClarificationRow, error) {
	rows, err := s.db.Query(`SELECT id, session_id, run_id, question, understanding, options_json, default_id, blocking, status, answer_option, answer_text, created_at
		FROM clarifications WHERE session_id=? ORDER BY created_at, id`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ClarificationRow{}
	for rows.Next() {
		var c ClarificationRow
		var blocking int
		if err := rows.Scan(&c.ID, &c.SessionID, &c.RunID, &c.Question, &c.Understanding, &c.OptionsJSON, &c.DefaultID, &blocking, &c.Status, &c.AnswerOption, &c.AnswerText, &c.CreatedAt); err != nil {
			return nil, err
		}
		c.Blocking = blocking == 1
		out = append(out, c)
	}
	return out, rows.Err()
}

// ObjectionRow 是反驳卡。
type ObjectionRow struct {
	ID         string
	SessionID  string
	RunID      string
	Stance     string
	ActionHash string
	Payload    string
	Status     string // open | resolved
	Choice     string // accept | override | custom | warn
	CreatedAt  string
}

func (s *Store) AddObjection(o ObjectionRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if o.CreatedAt == "" {
		o.CreatedAt = now()
	}
	_, err := s.db.Exec(`INSERT INTO objections(id, session_id, run_id, stance, action_hash, payload_json, status, choice, created_at)
		VALUES(?,?,?,?,?,?,?,?,?)`, o.ID, o.SessionID, o.RunID, o.Stance, o.ActionHash, o.Payload, o.Status, o.Choice, o.CreatedAt)
	return err
}

func (s *Store) ResolveObjection(id, choice, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE objections SET status='resolved', choice=?,
		payload_json=CASE WHEN ?='' THEN payload_json ELSE json_set(payload_json, '$.replyText', ?) END WHERE id=?`, choice, text, text, id)
	return err
}

func (s *Store) ListObjections(sessionID string) ([]ObjectionRow, error) {
	rows, err := s.db.Query(`SELECT id, session_id, run_id, stance, action_hash, payload_json, status, choice, created_at
		FROM objections WHERE session_id=? ORDER BY created_at, id`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ObjectionRow{}
	for rows.Next() {
		var o ObjectionRow
		if err := rows.Scan(&o.ID, &o.SessionID, &o.RunID, &o.Stance, &o.ActionHash, &o.Payload, &o.Status, &o.Choice, &o.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// ApprovalRow 是审批记录。
type ApprovalRow struct {
	ID        string
	SessionID string
	RunID     string
	CallID    string
	Tool      string
	ArgsJSON  string
	Status    string // pending | approve | reject | always
	CreatedAt string
}

func (s *Store) AddApproval(a ApprovalRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a.CreatedAt == "" {
		a.CreatedAt = now()
	}
	_, err := s.db.Exec(`INSERT INTO approvals(id, session_id, run_id, call_id, tool, args_json, status, created_at) VALUES(?,?,?,?,?,?,?,?)`,
		a.ID, a.SessionID, a.RunID, a.CallID, a.Tool, a.ArgsJSON, a.Status, a.CreatedAt)
	return err
}

func (s *Store) ResolveApproval(id, status string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE approvals SET status=? WHERE id=?`, status, id)
	return err
}

// ---- 事件（可重放） ----

// EventRow 是落库的事件。
type EventRow struct {
	Seq       int64
	SessionID string
	TS        string
	Lane      string
	RunID     string
	Type      string
	Payload   string
}

// AppendEvent 追加一条事件并返回它的 seq。
func (s *Store) AppendEvent(e EventRow) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.TS == "" {
		e.TS = now()
	}
	if e.Payload == "" {
		e.Payload = "{}"
	}
	res, err := s.db.Exec(`INSERT INTO events(session_id, ts, lane, run_id, type, payload_json) VALUES(?,?,?,?,?,?)`,
		e.SessionID, e.TS, e.Lane, e.RunID, e.Type, e.Payload)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// ListEventsAfter 返回某会话 seq > afterSeq 的事件（重放）。
func (s *Store) ListEventsAfter(sessionID string, afterSeq int64, limit int) ([]EventRow, error) {
	if limit <= 0 {
		limit = 1000
	}
	rows, err := s.db.Query(`SELECT seq, session_id, ts, lane, run_id, type, payload_json FROM events
		WHERE session_id=? AND seq>? ORDER BY seq LIMIT ?`, sessionID, afterSeq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EventRow{}
	for rows.Next() {
		var e EventRow
		if err := rows.Scan(&e.Seq, &e.SessionID, &e.TS, &e.Lane, &e.RunID, &e.Type, &e.Payload); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ---- kv / prefs ----

func (s *Store) SetKV(key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`INSERT INTO kv(key, value, updated_at) VALUES(?,?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`, key, value, now())
	return err
}

func (s *Store) GetKV(key string) (string, bool, error) {
	var v string
	err := s.db.QueryRow(`SELECT value FROM kv WHERE key=?`, key).Scan(&v)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return v, true, nil
}

// SetPref 写一条偏好镜像。
func (s *Store) SetPref(key string, value any) error {
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err = s.db.Exec(`INSERT INTO prefs(key, value_json, updated_at) VALUES(?,?,?)
		ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json, updated_at=excluded.updated_at`, key, string(b), now())
	return err
}

func (s *Store) ListPrefs() (map[string]any, error) {
	rows, err := s.db.Query(`SELECT key, value_json FROM prefs`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]any{}
	for rows.Next() {
		var k, vj string
		if err := rows.Scan(&k, &vj); err != nil {
			return nil, err
		}
		var v any
		_ = json.Unmarshal([]byte(vj), &v)
		out[k] = v
	}
	return out, rows.Err()
}

// WatcherRow 是 watchers 表。
type WatcherRow struct {
	ID        string
	SessionID string
	Type      string
	Config    string
	CreatedAt string
}

func (s *Store) SaveWatcher(w WatcherRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w.CreatedAt == "" {
		w.CreatedAt = now()
	}
	_, err := s.db.Exec(`INSERT INTO watchers(id, session_id, type, config_json, created_at) VALUES(?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET type=excluded.type, config_json=excluded.config_json`, w.ID, w.SessionID, w.Type, w.Config, w.CreatedAt)
	return err
}

func (s *Store) DeleteWatcher(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`DELETE FROM watchers WHERE id=?`, id)
	return err
}

func (s *Store) ListWatchers() ([]WatcherRow, error) {
	rows, err := s.db.Query(`SELECT id, session_id, type, config_json, created_at FROM watchers ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WatcherRow{}
	for rows.Next() {
		var w WatcherRow
		if err := rows.Scan(&w.ID, &w.SessionID, &w.Type, &w.Config, &w.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// ExportSession 导出会话全量快照（UI 重启后按 sessionId 拉全量历史）。
func (s *Store) ExportSession(sessionID string) (map[string]any, error) {
	msgs, err := s.ListMessages(sessionID)
	if err != nil {
		return nil, err
	}
	runs, err := s.ListRuns(sessionID)
	if err != nil {
		return nil, err
	}
	calls, err := s.ListToolCalls(sessionID, "")
	if err != nil {
		return nil, err
	}
	scs, err := s.ListSelfChecks(sessionID, "")
	if err != nil {
		return nil, err
	}
	clars, err := s.ListClarifications(sessionID)
	if err != nil {
		return nil, err
	}
	objs, err := s.ListObjections(sessionID)
	if err != nil {
		return nil, err
	}
	prefs, err := s.ListPrefs()
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"sessionId":     sessionID,
		"messages":      msgs,
		"runs":          runs,
		"toolCalls":     calls,
		"selfChecks":    scs,
		"clarifications": clars,
		"objections":    objs,
		"prefs":         prefs,
	}, nil
}

// NormalizePath 让 Windows 下的大小写与分隔符比较一致。
func NormalizePath(p string) string {
	return strings.ToLower(strings.ReplaceAll(p, "/", "\\"))
}

// ObservationRow 是一条落库的观察（监听轨的产出）。
type ObservationRow struct {
	ID        string
	SessionID string
	WatcherID string
	Type      string
	Summary   string
	Events    int
	PathsJSON string
	Sink      string
	At        string
	CreatedAt string
}

// AddObservation 记录一条观察（防止 observation 只在事件流里、UI 删不掉）。
func (s *Store) AddObservation(o ObservationRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if o.CreatedAt == "" {
		o.CreatedAt = now()
	}
	if o.PathsJSON == "" {
		o.PathsJSON = "[]"
	}
	_, err := s.db.Exec(`INSERT OR REPLACE INTO observations
		(id, session_id, watcher_id, type, summary, events, paths_json, sink, at, created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)`,
		o.ID, o.SessionID, o.WatcherID, o.Type, o.Summary, o.Events, o.PathsJSON, o.Sink, o.At, o.CreatedAt)
	return err
}

// ListObservations 返回观察记录（按时间倒序，最新在前）。
// 监听是工作区级的（一个工作区一套 watcher），所以观察也是工作区级共用：
// 这里不按会话过滤，任何会话都能看到全部观察；session_id 只是记录「谁触发的」。
func (s *Store) ListObservations(limit int) ([]ObservationRow, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.Query(`SELECT id, session_id, watcher_id, type, summary, events, paths_json, sink, at, created_at
		FROM observations ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ObservationRow{}
	for rows.Next() {
		var o ObservationRow
		if err := rows.Scan(&o.ID, &o.SessionID, &o.WatcherID, &o.Type, &o.Summary,
			&o.Events, &o.PathsJSON, &o.Sink, &o.At, &o.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// DeleteObservation 删一条观察。
func (s *Store) DeleteObservation(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`DELETE FROM observations WHERE id=?`, id)
	return err
}

// ClearObservations 清空全部观察（工作区级共用的那一份）。
func (s *Store) ClearObservations() (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`DELETE FROM observations`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
