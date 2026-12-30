package engine

import (
	"context"
	"sort"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"polo-agent/internal/agent"
	"polo-agent/internal/eventbus"
	"polo-agent/internal/llm"
	"polo-agent/internal/mcp"
	"polo-agent/internal/prefs"
	"polo-agent/internal/protocol"
	"polo-agent/internal/settings"
	"polo-agent/internal/skill"
	"polo-agent/internal/store"
	"polo-agent/internal/tools"
	"polo-agent/internal/watch"
	"polo-agent/internal/workspace"
)

// Engine 是一个工作区级的装配体（单例）。
type Engine struct {
	ws       *workspace.Workspace
	st       *store.Store
	bus      *eventbus.Bus
	reg      *tools.MemRegistry
	skillIdx *skill.Index
	mcp      *mcp.Manager
	watch    *watch.Manager
	prefs    *prefs.Store
	set      *settings.Settings
	llm      *llm.Client
	hub      *tools.ShellHub

	mu       sync.Mutex
	sessions map[string]*SessionCtx

	// 租约（内存态，崩溃后释放）
	leaseMu sync.Mutex
	leases  map[string]string // 规范化相对路径 -> runID
	// shell 互斥 owner
	shellOwner string

	// 待决卡片
	pendMu       sync.Mutex
	approvals    map[string]chan agent.ApprovalOutcome
	clarifies    map[string]chan agent.ClarifyAnswer
	objections   map[string]chan agent.ObjectionDecision
	// 反驳去重 (runId|actionHash) -> true
	objectionMu  sync.Mutex
	objectionsSeen map[string]bool
	grants       map[string]bool // 「仍然我的」授权

	// 审批模式（manual / auto，来自 settings 与 .agent/config.json）
	approvalModeVal string
	// alwaysAllowed：本会话该类工具已「always」放行
	alwaysAllowed map[string]bool
	// 子 Agent 并发闸门
	subSem chan struct{}
	// currentSession 是最近活跃的会话（SessionID() 优先返回它）
	currentSession string
	// rootCtx 是引擎生命周期 ctx（Close 时取消，Run 的 replan ctx 都从它派生）
	rootCtx    context.Context
	rootCancel context.CancelFunc

	// 全局预算（session 级）
	globalMu   sync.Mutex
	sessionTok map[string]int

	idSeq  int
	idMu   sync.Mutex
	closed bool
}

// storeToolCallRow 是 store.ToolCallRow 的别名（避免多处 import）。
type storeToolCallRow = store.ToolCallRow

// Options 是打开引擎的参数。
type Options struct {
	Workspace *workspace.Workspace
	Store     *store.Store
	Bus       *eventbus.Bus
	Provider  llm.Provider
	Settings  *settings.Settings
	Sched     *llm.Scheduler
}

// New 装配一个工作区级 Engine。
func New(o Options) (*Engine, error) {
	set := o.Settings
	if set == nil {
		s, err := settings.Load()
		if err != nil {
			s = settings.Default()
		}
		set = s
	}
	sched := o.Sched
	if sched == nil {
		sched = llm.NewScheduler(set.ChatSlots, set.OtherSlots)
	}
	e := &Engine{
		ws: o.Workspace, st: o.Store, bus: o.Bus, set: set,
		sessions:       map[string]*SessionCtx{},
		leases:         map[string]string{},
		approvals:      map[string]chan agent.ApprovalOutcome{},
		clarifies:      map[string]chan agent.ClarifyAnswer{},
		objections:     map[string]chan agent.ObjectionDecision{},
		objectionsSeen: map[string]bool{},
		grants:         map[string]bool{},
		alwaysAllowed:  map[string]bool{},
		sessionTok:     map[string]int{},
		approvalModeVal: set.ApprovalMode,
	}
	if e.approvalModeVal == "" {
		e.approvalModeVal = "auto"
	}
	e.rootCtx, e.rootCancel = context.WithCancel(context.Background())
	// 工作区级 config.json 里也可写 approvalMode
	if raw, err := os.ReadFile(e.ws.ConfigPath()); err == nil {
		var wc struct {
			ApprovalMode string `json:"approvalMode"`
		}
		if json.Unmarshal(raw, &wc) == nil && wc.ApprovalMode != "" {
			e.approvalModeVal = wc.ApprovalMode
		}
	}
	e.llm = llm.NewClient(o.Provider, sched)
	e.reg = tools.NewRegistry()
	e.hub = tools.NewShellHub(e.ws.Root, e.ws.TmpDir())
	e.skillIdx = skill.Build(e.ws.SkillDir())
	e.mcp = mcp.NewManager(e.ws.MCPDir(), e.ws.LogsDir())
	p, err := prefs.Load(e.ws.PrefsPath())
	if err != nil {
		p, _ = prefs.Load(filepath.Join(os.TempDir(), "polo-prefs-fallback.json"))
	}
	e.prefs = p
	e.watch = watch.NewManager(e.ws.Root)
	subN := set.MaxSubAgents
	if subN <= 0 {
		subN = 3
	}
	e.subSem = make(chan struct{}, subN)
	// 反驳卡开场白词池：进程启动时装一次（读应用配置目录的 snarks.json），之后常驻内存
	agent.EnsureObjectionSnarks(settings.SnarksPath())
	e.registerBuiltinTools()
	e.wireWatch()
	e.restoreWatchers() // 工作区级的 watcher 从 .agent/config.json 读回（否则重启就丢）
	return e, nil
}

// Close 释放资源（杀子进程、关 MCP）。
func (e *Engine) Close() {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	e.closed = true
	if e.rootCancel != nil {
		e.rootCancel()
	}
	sessions := make([]*SessionCtx, 0, len(e.sessions))
	for _, s := range e.sessions {
		sessions = append(sessions, s)
	}
	e.mu.Unlock()
	for _, s := range sessions {
		s.cancelAll()
	}
	e.watch.Stop()
	e.mcp.Close()
	e.hub.KillAll()
}

// Workspace 返回工作区。
func (e *Engine) Workspace() *workspace.Workspace { return e.ws }

// SessionID 返回当前（默认）会话 id。Runtime 用它落库。
func (e *Engine) SessionID() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.currentSession != "" {
		if _, ok := e.sessions[e.currentSession]; ok {
			return e.currentSession
		}
	}
	ids := make([]string, 0, len(e.sessions))
	for id := range e.sessions {
		ids = append(ids, id)
	}
	if len(ids) > 0 {
		sort.Strings(ids)
		return ids[0]
	}
	return "default"
}

// SetCurrentSession 设置当前会话（多会话切换时用）。
func (e *Engine) SetCurrentSession(id string) {
	e.mu.Lock()
	e.currentSession = id
	e.mu.Unlock()
}

// ---- id 生成 ----

func (e *Engine) nextID(prefix string) string {
	e.idMu.Lock()
	defer e.idMu.Unlock()
	e.idSeq++
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%s-%d-%s", prefix, e.idSeq, hex.EncodeToString(b))
}

func nowUTC() time.Time { return time.Now() }

func newID(prefix string) string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%s-%d-%s", prefix, time.Now().UnixNano()%100000, hex.EncodeToString(b))
}

// ---- 事件 ----

func (e *Engine) emit(lane protocol.Lane, runID string, typ protocol.EventType, payload any) protocol.EventEnvelope {
	return e.Emit(lane, e.sessionForRun(runID), runID, typ, payload)
}

// sessionForRun 优先使用任务或对话所属会话，只有无归属的事件才跟随当前界面。
func (e *Engine) sessionForRun(runID string) string {
	if sid := sessionFromChatRunID(runID); sid != "" {
		return sid
	}
	if runID != "" {
		if rc := e.runCtx(runID); rc != nil {
			return rc.Run.SessionID
		}
	}
	return e.SessionID()
}

// Emit 是给工具层用的公开版本。
func (e *Engine) Emit(lane protocol.Lane, sessionID, runID string, typ protocol.EventType, payload any) protocol.EventEnvelope {
	b, _ := json.Marshal(payload)
	if len(b) == 0 {
		b = []byte("{}")
	}
	if sessionID == "" {
		sessionID = e.SessionID()
	}
	return e.bus.Publish(protocol.EventEnvelope{
		SessionID: sessionID, Lane: lane, RunID: runID, Type: typ, Payload: b,
	})
}

// ---- 会话 ----

// SessionCtx 是一个会话的运行时（不是锁）。
type SessionCtx struct {
	ID             string
	mu             sync.Mutex
	chatHist       []agent.Message // 对话轨自己的历史
	runs           map[string]*RunCtx
	queue          []string // 等当前任务结束再创建的任务原文
	chatCtx        context.Context
	cancelChat     context.CancelFunc
	chatBusy       bool
	chatCheckpoint *chatCheckpoint
	pendingChat    []string // 等待对话模型处理的用户消息，按到达顺序消费
	// 当前轮用户原文，后续排队的消息不能覆盖它。
	lastUserText string
	// 对话轨最近一次路由（给 route.override 用）
	lastRoute map[string]string
}

// RunCtx 是一个 Run 的运行时。
type RunCtx struct {
	Run    *agent.Run
	mu     sync.Mutex
	cancel context.CancelFunc
	inbox  []agent.InboxItem
	// injectInterject 由 interjectRun 置位；safePoint 消费后写进 transcript
	injectInterject  bool
	interjectContent string
	// interjected 表示用户发了 interject（用于 cancel 后区分「interject 重启」与「用户取消」）
	interjected  bool
	clock        *agent.RunClock
	resumeEngine *agent.Engine // 同一进程内继续，保留自问、反问次数和已加载的工具
	subMu        sync.Mutex
	subs         map[string]*SubCtx
	// waiting 表示 Run 现在在等哪张卡（"" | clarification | objection）
	waiting string
	// noAutoStart 为 true 时调度器不自动启动它（测试里「先排脚本再启动」用）
	noAutoStart bool
}

// SubCtx 是一个子 Agent 的运行时。
type SubCtx struct {
	ID       string
	Task     string
	State    string
	Turns    int
	Started  time.Time
	Duration time.Duration
}

// EnsureSession 建（或取）会话运行时。
func (e *Engine) EnsureSession(id string) *SessionCtx {
	e.mu.Lock()
	defer e.mu.Unlock()
	if s := e.sessions[id]; s != nil {
		return s
	}
	s := &SessionCtx{ID: id, runs: map[string]*RunCtx{}, lastRoute: map[string]string{}}
	s.chatCtx, s.cancelChat = context.WithCancel(e.rootCtx)
	e.restoreNetworkRuns(s)
	e.sessions[id] = s
	e.currentSession = id
	if _, err := e.st.EnsureSession(id, e.ws.ID); err != nil {
		// 落库失败不致命（内存仍可用）
		_ = err
	}
	return s
}

// sessionOf 取 run 所属会话。
func (e *Engine) sessionOf(id string) *SessionCtx {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.sessions[id]
}

// runCtx 按 runId 找 RunCtx。
func (e *Engine) runCtx(runID string) *RunCtx {
	e.mu.Lock()
	all := make([]*SessionCtx, 0, len(e.sessions))
	for _, s := range e.sessions {
		all = append(all, s)
	}
	e.mu.Unlock()
	for _, s := range all {
		s.mu.Lock()
		rc := s.runs[runID]
		s.mu.Unlock()
		if rc != nil {
			return rc
		}
	}
	return nil
}

// cancelAll 取消会话里的全部 Run。
func (s *SessionCtx) cancelAll() {
	s.cancelChat()
	s.mu.Lock()
	s.pendingChat = nil
	s.queue = nil
	list := make([]*RunCtx, 0, len(s.runs))
	for _, rc := range s.runs {
		list = append(list, rc)
	}
	s.mu.Unlock()
	for _, rc := range list {
		rc.cancelRun()
	}
}

func (rc *RunCtx) cancelRun() {
	rc.mu.Lock()
	c := rc.cancel
	rc.mu.Unlock()
	if c != nil {
		c()
	}
}

// ---- 小工具 ----

func statFile(p string) (os.FileInfo, error) { return os.Stat(p) }

func (e *Engine) pathExists(rel string) bool {
	abs, err := e.ws.Resolve(rel)
	if err != nil {
		return false
	}
	_, err = os.Stat(abs)
	return err == nil
}

func (e *Engine) approvalMode() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.approvalModeVal
}

// SetApprovalMode 切换审批模式，并写回 .agent/config.json。
// 必须写盘：engine.New 会读工作区 config.json 的 approvalMode（工作区级优先），
// 不写的话重启后就被旧值盖回去，UI 上切了等于没切。
func (e *Engine) SetApprovalMode(m string) {
	if m != "manual" && m != "auto" {
		m = "auto"
	}
	e.mu.Lock()
	e.approvalModeVal = m
	e.mu.Unlock()
	if e.set != nil {
		e.set.ApprovalMode = m
	}
	e.persistApprovalMode()
}

// persistApprovalMode 把当前审批模式写进 .agent/config.json（保留其它字段）。
func (e *Engine) persistApprovalMode() {
	e.mu.Lock()
	mode := e.approvalModeVal
	e.mu.Unlock()
	cfg := map[string]any{}
	if raw, err := readFile(e.ws.ConfigPath()); err == nil {
		_ = json.Unmarshal(raw, &cfg)
	}
	cfg["approvalMode"] = mode
	if b, err := json.MarshalIndent(cfg, "", "  "); err == nil {
		_ = writeFileAtomic(e.ws.ConfigPath(), b)
	}
}

// skillBody 读 skill 正文（命中后才调）。
func (e *Engine) skillBody(name string) (string, int, error) {
	cur := skill.Build(e.ws.SkillDir())
	ent, ok := cur.Find(name)
	if !ok {
		return "", 0, fmt.Errorf("没有名为 %q 的 skill（看系统提示里的 SKILL 索引）", name)
	}
	sk, err := skill.ReadOne(ent.Path)
	if err != nil {
		return "", 0, err
	}
	return sk.Body, len([]rune(sk.Body)), nil
}

// skillIndexNames 返回合法 skill 名字（自问 candidates 校验用）。
func (e *Engine) skillIndexNames() []string {
	cur := skill.Build(e.ws.SkillDir())
	out := []string{}
	for _, ent := range cur.Valid() {
		out = append(out, ent.Name)
	}
	return out
}

// RefreshSkills 重建索引（UI 手动刷新 / 导入后）。
func (e *Engine) RefreshSkills() *skill.Index {
	e.skillIdx = skill.Build(e.ws.SkillDir())
	return e.skillIdx
}

// SkillIndex 返回当前索引。
func (e *Engine) SkillIndex() *skill.Index { return e.skillIdx }

// mcpReadOnly 判断 mcp__server__tool 是否只读。
func (e *Engine) mcpReadOnly(fullName string) bool {
	srv, tool, ok := splitMCPName(fullName)
	if !ok {
		return false
	}
	return e.mcp.IsReadOnly(srv, tool)
}

func splitMCPName(full string) (server, tool string, ok bool) {
	if !strings.HasPrefix(full, "mcp__") {
		return "", "", false
	}
	rest := strings.TrimPrefix(full, "mcp__")
	i := strings.Index(rest, "__")
	if i < 0 {
		return "", "", false
	}
	return rest[:i], rest[i+2:], true
}

// activateMCP 连接并返回该 server 的工具定义。
func (e *Engine) activateMCP(ctx context.Context, name string) ([]llm.ToolDef, error) {
	// 先重读 .agent/.mcp：m.configs 只在 NewManager 时扫过一次，
	// 而配置可能是刚写进来的（模型用 fs_write 自造 MCP server、或别处刚保存），
	// 不重读就会报「没有名为 … 的 MCP 配置」——同一会话内写了也用不了。
	e.mcp.Reload()
	srv, err := e.mcp.Activate(ctx, name)
	if err != nil {
		return nil, err
	}
	out := []llm.ToolDef{}
	for _, t := range srv.Tools {
		out = append(out, llm.ToolDef{
			Name:        "mcp__" + name + "__" + t.Name,
			Description: "[MCP " + name + "] " + t.Description,
			Parameters:  t.InputSchema,
		})
	}
	e.emit(protocol.LaneTask, "", protocol.EvWatcherFired, map[string]any{
		"kind": "mcp_activated", "server": name, "tools": len(out),
	})
	return out, nil
}

// callMCPTool 调一个 MCP 工具（返回结果原样，视为不可信内容）。
func (e *Engine) callMCPTool(ctx context.Context, call tools.Call) tools.Result {
	srv, tool, ok := splitMCPName(call.Name)
	if !ok {
		return tools.ErrorResult("UNKNOWN_TOOL", "MCP 工具名不合法: "+call.Name, "")
	}
	out, err := e.mcp.Call(ctx, srv, tool, call.Args)
	if err != nil {
		return tools.ErrorResult("MCP_CALL_FAILED", err.Error(), "试试别的工具或换路")
	}
	return tools.OKResult("<tool_result source=\"mcp\" server=\"" + srv + "\" tool=\"" + tool + "\">\n" + out + "\n</tool_result>")
}
