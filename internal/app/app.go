// Package app 把 engine 暴露给 Wails（方法绑定）与 headless CLI。
package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"polo-agent/internal/engine"
	"polo-agent/internal/eventbus"
	"polo-agent/internal/llm"
	"polo-agent/internal/protocol"
	"polo-agent/internal/settings"
	"polo-agent/internal/store"
	"polo-agent/internal/workspace"
)

// App 是桌面应用的后端（Wails 绑定对象）。
type App struct {
	mu       sync.Mutex
	ws       *workspace.Workspace
	eng      *engine.Engine
	st       *store.Store
	bus      *eventbus.Bus
	set      *settings.Settings
	provider llm.Provider
	// providerNote 是一句话状态（当前用哪张卡 / 为什么退回 fake）
	providerNote string
	sessionID string

	// emit 把事件推给前端（Wails EventsEmit 或 headless NDJSON）
	emitFn func(protocol.EventEnvelope)
	// Ctx 是 Wails 的上下文（EventsEmit 用）
	Ctx context.Context
	// wailsEmit 由 main 注入
	OnEvent func(ev protocol.EventEnvelope)
	// sink 收集事件（headless --json 输出用）
	Events chan protocol.EventEnvelope
}

// New 建一个空 App。会按配置里的主模型卡先把 provider 建好
// （否则一打开就是 fake，界面里说了话才发现「fake provider 脚本已耗尽」）。
func New() *App {
	s, err := settings.Load()
	if err != nil || s == nil {
		s = settings.Default()
	}
	a := &App{set: s, Events: make(chan protocol.EventEnvelope, 1024)}
	a.rebuildProvider()
	return a
}

// OpenWorkspace 打开工作区（幂等建 .agent/），加载 state.db，恢复中断的 Run。
func (a *App) OpenWorkspace(dir string) (*WorkspaceInfo, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.eng != nil {
		a.eng.Close()
		if a.st != nil {
			a.st.Close()
		}
	}
	// 切走工作区要把上一个工作区的锁放掉：句柄留着的话，那个目录的 workspace.lock
	// 一直算「有人占着」，之后再打开它会被判「已有一个 Polo 实例在写」。
	if a.ws != nil {
		a.ws.Unlock()
		a.ws = nil
	}
	ws, err := workspace.Open(dir)
	if err != nil {
		return nil, err
	}
	if err := ws.TryLock(); err != nil {
		return nil, err
	}
	st, err := store.Open(ws.StatePath())
	if err != nil {
		return nil, err
	}
	bus := eventbus.New(st)
	prov := a.provider
	if prov == nil {
		prov = llm.NewFake()
	}
	eng, err := engine.New(engine.Options{
		Workspace: ws, Store: st, Bus: bus, Provider: prov, Settings: a.set,
	})
	if err != nil {
		st.Close()
		return nil, err
	}
	a.ws, a.st, a.bus, a.eng = ws, st, bus, eng
	rememberWorkspace(ws.Root)

	// 崩溃安全：把上次 running/queued 标 interrupted；未落结果的工具调用标 unknown
	nRuns, nCalls, _ := eng.RecoverInterrupted()

	// 恢复上次的会话（否则重开后看不到上次的 Run / 历史）；没有就新建一个。
	// 注意：这里必须无条件按「这个工作区自己的 kv」来定 —— 以前只在 a.sessionID=="" 时才恢复，
	// 结果换了工作区之后还拿着上一个工作区的 sessionId，新工作区打开就是空对话。
	// kv 表在 state.db 里，每个工作区各有一份，所以切工作区读到的自然就是它自己的 last_session。
	a.sessionID = ""
	if last, ok, _ := st.GetKV("last_session"); ok && last != "" {
		if se, err := st.GetSession(last); err != nil || se != nil {
			a.sessionID = last
		}
	}
	if a.sessionID == "" {
		if rows, err := st.ListSessions(); err == nil && len(rows) > 0 {
			a.sessionID = rows[0].ID // 没有 last_session 记录时，用最近更新的那个会话
		}
	}
	if a.sessionID == "" {
		a.sessionID = fmt.Sprintf("s-%d", time.Now().UnixNano())
	}
	eng.EnsureSession(a.sessionID)
	eng.SetCurrentSession(a.sessionID)
	_ = st.SetKV("last_session", a.sessionID)

	// 老工作区：标题还停在默认值、但已经有第一句话的会话，按第一句话补一个标题
	// （这些会话是在做自动起名之前建的，不补的话列表里永远是一排「新会话」）
	eng.BackfillSessionTitles()

	// 订阅事件 → 推给前端
	ch, _ := bus.SubscribeAll()
	go a.pump(ch)

	info := &WorkspaceInfo{
		Root: ws.Root, ID: ws.ID,
		AgentDir: ws.AgentDir, StatePath: ws.StatePath(),
		Interrupted: nRuns, UnknownToolCalls: nCalls,
	}
	a.emit(protocol.EventEnvelope{
		SessionID: a.sessionID, Lane: protocol.LaneChat,
		Type: protocol.EvWorkspaceOpened, Payload: mustJSON(info),
	})
	return info, nil
}

// Status 是当前后端的概要状态（前端启动时主动拉一次，避免 OnStartup 事件早于订阅而丢失）。
type Status struct {
	Workspace *WorkspaceInfo `json:"workspace"`
	SessionID string         `json:"sessionId"`
	Approval  string         `json:"approvalMode"`
	Skills      int              `json:"skills"`
	Runs        []map[string]any `json:"runs"`
	Interrupted  []map[string]any `json:"interrupted,omitempty"`
	ProviderNote string           `json:"providerNote,omitempty"`
	Theme        string           `json:"theme,omitempty"`
}

// GetStatus 返回当前状态（前端 mount 时拉）。
func (a *App) GetStatus() *Status {
	a.mu.Lock()
	ws, eng, sid := a.ws, a.eng, a.sessionID
	a.mu.Unlock()
	st := &Status{Approval: a.set.ApprovalMode, ProviderNote: a.ProviderNote(), Theme: a.set.Theme}
	if ws != nil {
		st.Workspace = &WorkspaceInfo{Root: ws.Root, ID: ws.ID, AgentDir: ws.AgentDir, StatePath: ws.StatePath()}
	}
	st.SessionID = sid
	if eng != nil {
		st.Skills = len(eng.SkillIndex().Valid())
		if sid != "" {
			st.Runs = eng.RunsOf(sid)
			if rows, err := eng.InterruptedRuns(sid); err == nil {
				st.Interrupted = rows
			}
		}
	}
	return st
}

// WorkspaceInfo 是打开工作区后的概要。
type WorkspaceInfo struct {
	Root             string `json:"root"`
	ID               string `json:"id"`
	AgentDir         string `json:"agentDir"`
	StatePath        string `json:"statePath"`
	Interrupted      int    `json:"interrupted"`
	UnknownToolCalls int    `json:"unknownToolCalls"`
}

func (a *App) pump(ch chan protocol.EventEnvelope) {
	for ev := range ch {
		if a.OnEvent != nil {
			a.OnEvent(ev)
		}
		select {
		case a.Events <- ev:
		default:
		}
	}
}

func (a *App) emit(ev protocol.EventEnvelope) {
	if a.bus != nil {
		a.bus.Publish(ev)
		return
	}
	if a.OnEvent != nil {
		a.OnEvent(ev)
	}
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	if len(b) == 0 {
		b = []byte("{}")
	}
	return b
}

// SetProvider 注入 LLM provider（由 main 依 settings 构建）。
func (a *App) SetProvider(p llm.Provider) {
	a.mu.Lock()
	a.provider = p
	a.mu.Unlock()
}

// Engine 返回引擎（测试用）。
func (a *App) Engine() *engine.Engine { return a.eng }

// Store 返回 store。
func (a *App) Store() *store.Store { return a.st }

// Bus 返回事件总线。
func (a *App) Bus() *eventbus.Bus { return a.bus }

// Settings 返回配置。
func (a *App) Settings() *settings.Settings { return a.set }

// ---- Wails 绑定的命令（UI → Go）----

// CreateSession 建一个会话。
func (a *App) CreateSession() (string, error) {
	id := fmt.Sprintf("s-%d", time.Now().UnixNano())
	if a.eng != nil {
		a.eng.EnsureSession(id)
		a.eng.SetCurrentSession(id)
	}
	a.mu.Lock()
	a.sessionID = id
	st := a.st
	a.mu.Unlock()
	if st != nil {
		_ = st.SetKV("last_session", id)
	}
	a.emit(protocol.EventEnvelope{
		SessionID: id, Lane: protocol.LaneChat, Type: protocol.EvSessionCreated,
		Payload: mustJSON(map[string]any{"sessionId": id, "title": store.DefaultSessionTitle}),
	})
	return id, nil
}

// ListSessions 列出会话。
func (a *App) ListSessions() ([]store.Session, error) {
	if a.st == nil {
		return []store.Session{}, nil
	}
	return a.st.ListSessions()
}

// SwitchSession 切换当前会话（左侧列表点选）。
func (a *App) SwitchSession(sessionID string) error {
	a.mu.Lock()
	eng, st := a.eng, a.st
	a.mu.Unlock()
	if eng == nil || st == nil {
		return fmt.Errorf("请先打开工作区")
	}
	if strings.TrimSpace(sessionID) == "" {
		return fmt.Errorf("sessionId 为空")
	}
	// 该 id 必须真的存在（老 KV / 手输的假 id 不该被当成会话）
	se, err := st.GetSession(sessionID)
	if err != nil {
		return err
	}
	if se == nil {
		eng.EnsureSession(sessionID)
	}
	a.mu.Lock()
	a.sessionID = sessionID
	a.mu.Unlock()
	eng.EnsureSession(sessionID)
	eng.SetCurrentSession(sessionID)
	_ = st.SetKV("last_session", sessionID)
	return nil
}

// RenameSession 改会话标题。
func (a *App) RenameSession(sessionID, title string) error {
	a.mu.Lock()
	eng := a.eng
	sid := a.sessionID
	a.mu.Unlock()
	if eng == nil {
		return fmt.Errorf("请先打开工作区")
	}
	if sessionID == "" {
		sessionID = sid
	}
	return eng.RenameSession(sessionID, title)
}

// DeleteSession 删掉一个会话（连同它的消息 / Run / 事件）。
// 删的是当前会话时，自动切到剩下最近的一个；一个都不剩就新建一个，界面永远有个可用的会话。
func (a *App) DeleteSession(sessionID string) error {
	a.mu.Lock()
	eng, st, cur := a.eng, a.st, a.sessionID
	a.mu.Unlock()
	if eng == nil || st == nil {
		return fmt.Errorf("请先打开工作区")
	}
	if sessionID == "" {
		return fmt.Errorf("sessionId 为空")
	}
	if err := eng.DeleteSession(sessionID); err != nil {
		return err
	}
	if cur != sessionID {
		return nil
	}
	rest, err := st.ListSessions()
	if err == nil && len(rest) > 0 {
		return a.SwitchSession(rest[0].ID)
	}
	_, err = a.CreateSession()
	return err
}

// SendMessage 发一条消息。
func (a *App) SendMessage(sessionID, text string) error {
	if a.eng == nil {
		return fmt.Errorf("请先打开工作区")
	}
	if sessionID == "" {
		sessionID = a.ensureSession()
	}
	a.mu.Lock()
	a.sessionID = sessionID
	a.mu.Unlock()
	a.eng.SetCurrentSession(sessionID)
	a.eng.SendMessageAsync(sessionID, text)
	return nil
}

func (a *App) ensureSession() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sessionID == "" {
		a.sessionID = fmt.Sprintf("s-%d", time.Now().UnixNano())
		if a.eng != nil {
			a.eng.EnsureSession(a.sessionID)
			a.eng.SetCurrentSession(a.sessionID)
		}
	}
	return a.sessionID
}

// CancelRun 取消一个 Run。
func (a *App) CancelRun(runID string) error { return a.eng.CancelRun(runID) }

// PauseRun 暂停。
func (a *App) PauseRun(runID string) error { return a.eng.PauseRun(runID) }

// Recoveries returns resumable requests for the selected session.
func (a *App) Recoveries(sessionID string) []map[string]string {
	if a.eng == nil {
		return nil
	}
	return a.eng.Recoveries(sessionID)
}

func (a *App) ResolveChatRecovery(sessionID, token string, resume bool) error {
	if a.eng == nil {
		return fmt.Errorf("工作区已关闭")
	}
	return a.eng.ResolveChatRecovery(sessionID, token, resume)
}

// ResumeRun 继续。
func (a *App) ResumeRun(runID string) error { return a.eng.ResumeRun(runID) }

// RouteOverride 改判路由。
func (a *App) RouteOverride(sessionID, disp, runID, content string) error {
	return a.eng.RouteOverride(sessionID, disp, runID, content)
}

// ApprovalRespond 回应审批。
func (a *App) ApprovalRespond(id, decision string) error {
	return a.eng.ResolveApproval(id, decision)
}

// ClarificationAnswer 回答反问卡。
func (a *App) ClarificationAnswer(id, optionID, text string) error {
	return a.eng.AnswerClarification(id, optionID, text)
}

// ObjectionResolve 裁决反驳卡。
func (a *App) ObjectionResolve(id, choice string) error {
	return a.eng.ResolveObjection(id, choice)
}

func (a *App) ObjectionReply(id, text string) error {
	return a.eng.ReplyObjection(id, text)
}

// SkillImport 导入 skill（folder 或 zip）。
func (a *App) SkillImport(path, onConflict string) (any, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	var res any
	if info.IsDir() {
		res, err = engine.ImportSkillDir(a.ws.SkillDir(), path, onConflict)
	} else if strings.HasSuffix(strings.ToLower(path), ".zip") {
		res, err = engine.ImportSkillZip(a.ws.SkillDir(), path, onConflict)
	} else {
		return nil, fmt.Errorf("只支持文件夹或 .zip")
	}
	if err != nil {
		return nil, err
	}
	a.eng.RefreshSkills()
	return res, nil
}

// SkillRemove 删除 skill（只删 .agent/.skill/<name>）。
func (a *App) SkillRemove(name string) error {
	return engine.RemoveSkill(a.ws.SkillDir(), name)
}

// SkillRefresh 重建索引。
func (a *App) SkillRefresh() any {
	idx := a.eng.RefreshSkills()
	return idx.Entries
}

// SkillList 列出 skill 索引。
func (a *App) SkillList() any { return a.eng.SkillIndex().Entries }

// MCPSave 保存 MCP 配置。
func (a *App) MCPSave(cfgJSON string) error {
	if err := engine.SaveMCP(a.ws.MCPDir(), cfgJSON); err != nil {
		return err
	}
	// 落盘后立刻重读配置表：否则界面上刚加的 server 当前会话里激活不了
	// （m.configs 只在 OpenWorkspace 建 engine 时扫过一次），得关掉重开工作区才生效。
	a.eng.MCPManager2().Reload()
	return nil
}

// MCPRemove 删除 MCP 配置。
func (a *App) MCPRemove(name string) error {
	if err := engine.RemoveMCP(a.ws.MCPDir(), name); err != nil {
		return err
	}
	a.eng.MCPManager2().Reload()
	return nil
}

// MCPTest 试连一台 MCP。
func (a *App) MCPTest(name string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	a.eng.MCPManager2().Reload() // 配置可能是刚保存的
	srv, err := a.eng.MCPManager2().Activate(ctx, name)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("连接成功，%d 个工具", len(srv.Tools)), nil
}

// WatchSave 保存一个 watcher。
func (a *App) WatchSave(watchJSON string) error {
	return engine.SaveWatcher(a.eng, watchJSON)
}

// WatchRemove 删除一个 watcher。
func (a *App) WatchRemove(id string) error {
	a.eng.RemoveWatcher(id)
	return nil
}

// PrefSet 写偏好。
func (a *App) PrefSet(key string, value any) error { return a.eng.SetPref(key, value) }

// PrefGet 读偏好（原始对象；保留给旧 UI）。
func (a *App) PrefGet() any { return a.eng.Prefs2() }

// PrefEntries 返回条目化偏好列表（设置页「条目」视图用）。
func (a *App) PrefEntries() any { return a.eng.PrefEntries() }

// PrefDelete 删掉一条偏好条目（defaults.language / note.1 / ask_policy …）。
func (a *App) PrefDelete(key string) error { return a.eng.DelPref(key) }

// PrefClear 清空偏好（恢复默认）。
func (a *App) PrefClear() error { return a.eng.ClearPrefs() }

// SettingsGet 读设置。
func (a *App) SettingsGet() *settings.Settings { return a.set }

// ModelCardView 是给 UI 的模型卡视图。
type ModelCardView struct {
	settings.ModelCard
	// KeySet 表示 key 有没有（来自 apiKey 明文或 apiKeyEnv 环境变量）
	KeySet bool `json:"keySet"`
	// KeySource 是 key 从哪来的一句人话（"已填写" / "环境变量 X"），没 key 为空
	KeySource string `json:"keySource"`
	// AvatarChar 是没上传头像时的首字母
	AvatarChar string `json:"avatarChar"`
	IsMain     bool   `json:"isMain"`
	IsChat     bool   `json:"isChat"`
	// Family 是协议族（openai / anthropic / google / fake）—— 给卡片上色用
	Family string `json:"family"`
}

// ModelsGet 返回当前配置的模型卡 + 协议元数据（UI 的模型卡片页用）。
func (a *App) ModelsGet() map[string]any {
	a.mu.Lock()
	set := a.set
	a.mu.Unlock()
	cards := []ModelCardView{}
	for _, m := range set.Models {
		v := ModelCardView{
			ModelCard:  m,
			KeySet:     m.ResolveKey() != "",
			KeySource:  m.KeySource(),
			AvatarChar: m.AvatarChar(),
			IsMain:     m.ID == set.MainModelID,
			IsChat:     m.ID == set.ChatModelID,
			Family:     llm.FamilyOf(m.Protocol),
		}
		// 不把明文 key 发给前端（前端只需知道有没有）
		v.ModelCard.APIKey = ""
		v.KeySet = m.ResolveKey() != ""
		cards = append(cards, v)
	}
	return map[string]any{
		"cards":        cards,
		"protocols":    settings.Protocols(),
		"mainModelId":  set.MainModelID,
		"chatModelId":  set.ChatModelID,
		"approvalMode": set.ApprovalMode,
	}
}

// ModelSave 新增或更新一张模型卡（用户自己填的：名字 / 供应商 / 协议 / 地址 / key / 模型 / 上下文 / 输出 / 头像）。
// ID 为空时自动生成。返回保存后的卡片 id。
func (a *App) ModelSave(cardJSON string) (string, error) {
	var in settings.ModelCard
	if err := json.Unmarshal([]byte(cardJSON), &in); err != nil {
		return "", fmt.Errorf("模型卡不是合法 JSON: %w", err)
	}
	in.Protocol = settings.NormalizeProtocol(in.Protocol)
	if in.Name == "" {
		in.Name = firstNonEmptyStr(in.Model, in.Provider, "未命名模型")
	}
	if in.Model == "" {
		return "", fmt.Errorf("请填写模型名（model）")
	}
	if in.Protocol != settings.ProtoFake && in.BaseURL == "" {
		return "", fmt.Errorf("请填写 API 地址（baseUrl）")
	}
	// 头像统一压成 100×100 PNG data URL（省 config.json 体积；顺手兼容老的原图头像）
	if in.Avatar != "" {
		shrunk, err := ShrinkAvatarDataURL(in.Avatar)
		if err != nil {
			return "", fmt.Errorf("头像处理失败: %w", err)
		}
		in.Avatar = shrunk
	}
	a.mu.Lock()
	if in.ID == "" {
		in.ID = fmt.Sprintf("m-%d", time.Now().UnixNano())
	}
	// 更新时，若前端没回传明文 key（视图里清空了），保留原来存的
	if in.APIKey == "" {
		if old, ok := a.set.ModelByID(in.ID); ok && old.APIKey != "" {
			in.APIKey = old.APIKey
		}
	}
	created := a.set.UpsertModel(in)
	err := settings.Save(a.set)
	a.mu.Unlock()
	if err != nil {
		return "", err
	}
	if created && a.set.MainModelID == "" {
		_ = a.ModelSetMain(in.ID)
	}
	a.rebuildProvider()
	return in.ID, nil
}

// ModelSetMain 把某张卡设为主模型（重配 provider）。
func (a *App) ModelSetMain(id string) error {
	a.mu.Lock()
	if _, ok := a.set.ModelByID(id); !ok {
		a.mu.Unlock()
		return fmt.Errorf("没有这张模型卡: %s", id)
	}
	a.set.MainModelID = id
	err := settings.Save(a.set)
	a.mu.Unlock()
	if err != nil {
		return err
	}
	a.rebuildProvider()
	return nil
}

// ModelSetChat 把某张卡设为对话轨模型（空 = 沿用主模型）。
func (a *App) ModelSetChat(id string) error {
	a.mu.Lock()
	if id != "" {
		if _, ok := a.set.ModelByID(id); !ok {
			a.mu.Unlock()
			return fmt.Errorf("没有这张模型卡: %s", id)
		}
	}
	a.set.ChatModelID = id
	err := settings.Save(a.set)
	a.mu.Unlock()
	return err
}

// ModelRemove 删掉一张模型卡。
func (a *App) ModelRemove(id string) error {
	a.mu.Lock()
	ok := a.set.RemoveModel(id)
	err := settings.Save(a.set)
	a.mu.Unlock()
	if !ok {
		return fmt.Errorf("没有这张模型卡: %s", id)
	}
	if err != nil {
		return err
	}
	a.rebuildProvider()
	return nil
}

// ModelFetchModels 去服务端「拉模型列表」（按协议走不同端点）。
// 参数从临时输入里拿（还没保存的卡也能测）：protocol / baseUrl / apiKey。
func (a *App) ModelFetchModels(protocol, baseURL, apiKey string) ([]llm.ModelListItem, error) {
	protocol = settings.NormalizeProtocol(protocol)
	if apiKey == "" {
		// 没传 key 时，看能不能从已存的同协议卡里借一个（方便"我已经填过一次了"）
		a.mu.Lock()
		for _, m := range a.set.Models {
			if settings.NormalizeProtocol(m.Protocol) == protocol && m.ResolveKey() != "" && baseURL == "" {
				apiKey = m.ResolveKey()
				break
			}
		}
		a.mu.Unlock()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	return llm.ListModels(ctx, protocol, baseURL, apiKey)
}

// firstNonEmptyStr 取第一个非空字符串。
func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// ModelTest 用某张卡发一次最小补全，验证「能用」。
func (a *App) ModelTest(id string) (string, error) {
	a.mu.Lock()
	card, ok := a.set.ModelByID(id)
	a.mu.Unlock()
	if !ok {
		return "", fmt.Errorf("没有这张模型卡: %s", id)
	}
	key := card.ResolveKey()
	if settings.NormalizeProtocol(card.Protocol) != settings.ProtoFake && key == "" {
		if card.APIKeyEnv != "" {
			return "", fmt.Errorf("还没填 API key，环境变量 %s 也没设置", card.APIKeyEnv)
		}
		return "", fmt.Errorf("还没填 API key")
	}
	prov := llm.FromCard(card.Protocol, card.BaseURL, key, card.Model)
	if prov == nil {
		return "", fmt.Errorf("不支持的协议: %s", card.Protocol)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	t0 := time.Now()
	resp, err := prov.Complete(ctx, llm.Request{
		Model:     card.Model,
		Messages:  []llm.Message{{Role: llm.RoleUser, Content: "只回一个词：ok"}},
		MaxTokens: 32,
		Purpose:   "run",
	})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("通了（%dms，回：%s）", time.Since(t0).Milliseconds(), strings.TrimSpace(resp.Content)), nil
}

// SettingsSet 改设置。
func (a *App) SettingsSet(patchJSON string) error {
	var patch map[string]any
	if err := json.Unmarshal([]byte(patchJSON), &patch); err != nil {
		return err
	}
	for k, v := range patch {
		switch k {
		case "approvalMode":
			if s, ok := v.(string); ok {
				a.set.ApprovalMode = s
				if a.eng != nil {
					a.eng.SetApprovalMode(s)
				}
			}
		case "maxConcurrentRuns":
			a.set.MaxConcurrentRuns = intOf(v)
		case "chatModelId":
			if s, ok := v.(string); ok {
				a.set.ChatModelID = s
			}
		case "mainModelId":
			if s, ok := v.(string); ok {
				a.set.MainModelID = s
			}
		case "theme":
			if s, ok := v.(string); ok {
				a.set.Theme = settings.NormalizeTheme(s)
			}
		}
	}
	if err := settings.Save(a.set); err != nil {
		return err
	}
	// 重建 provider
	a.rebuildProvider()
	return nil
}

func intOf(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	}
	return 0
}

// rebuildProvider 依 settings 的主模型卡构建 provider。
// 与 headless CLI 一致：缺 key 时退回 fake provider（不联网），并把原因记在 providerNote 里，
// 免得「说了话才发现 fake provider 脚本已耗尽」。
func (a *App) rebuildProvider() {
	a.mu.Lock()
	defer a.mu.Unlock()
	card, ok := a.set.MainModel()
	if !ok {
		a.provider = llm.NewFake()
		a.providerNote = "没有配置模型卡 → 用 fake provider（不联网）"
		if a.eng != nil {
			a.eng.SetProvider(a.provider)
		}
		return
	}
	key := card.ResolveKey()
	if settings.NormalizeProtocol(card.Protocol) != settings.ProtoFake && key == "" {
		a.provider = llm.NewFake()
		if card.APIKeyEnv != "" {
			a.providerNote = "缺少 API key（环境变量 " + card.APIKeyEnv + " 未设置）→ 用 fake provider"
		} else {
			a.providerNote = "缺少 API key → 用 fake provider（去设置页的模型卡片里填）"
		}
		if a.eng != nil {
			a.eng.SetProvider(a.provider)
		}
		return
	}
	p := llm.FromCard(card.Protocol, card.BaseURL, key, card.Model)
	if p != nil {
		a.provider = p
		a.providerNote = "使用 " + card.Name + "（" + card.Model + "）"
		if a.eng != nil {
			a.eng.SetProvider(p)
		}
	}
}

// ProviderNote 返回当前 provider 的一句话状态（UI 顶部提示用）。
func (a *App) ProviderNote() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.providerNote
}

// History 返回会话全量历史（UI 重启后拉）。
func (a *App) History(sessionID string) (map[string]any, error) {
	if a.st == nil {
		return map[string]any{}, nil
	}
	if sessionID == "" {
		sessionID = a.sessionID
	}
	h, err := a.st.ExportSession(sessionID)
	if err == nil && a.eng != nil {
		questions, _ := h["clarifications"].([]store.ClarificationRow)
		objections, _ := h["objections"].([]store.ObjectionRow)
		h["pendingCardIds"] = a.eng.PendingCardIDs(questions, objections)
	}
	return h, err
}

// Replay 断线重放。
func (a *App) Replay(sessionID string, afterSeq int64) []protocol.EventEnvelope {
	if a.bus == nil {
		return nil
	}
	return a.bus.Replay(sessionID, afterSeq)
}

// Runs 返回会话里 Run 的快照（UI 运行条用）。
func (a *App) Runs(sessionID string) []map[string]any {
	if a.eng == nil {
		return nil
	}
	return a.eng.RunsOf(sessionID)
}

// Watchers 列出 watcher（工作区级的那一份）。
func (a *App) Watchers() any {
	if a.eng == nil {
		return []any{}
	}
	return a.eng.WatchManager().List()
}

// Observations 列出观察记录（监听轨的产出；按时间倒序）。
// 监听与观察都是工作区级的：切会话不影响，看到的都是这同一个工作区的观察。
func (a *App) Observations(limit int) any {
	if a.eng == nil {
		return []any{}
	}
	return a.eng.Observations(limit)
}

// ObservationDelete 删一条观察记录（防止越堆越多）。
func (a *App) ObservationDelete(id string) error { return a.eng.DeleteObservation(id) }

// ObservationsClear 清空观察记录（工作区级，会清掉全部会话的观察）。
func (a *App) ObservationsClear() (int, error) { return a.eng.ClearObservations() }

// Leases 返回租约快照。
func (a *App) Leases() map[string]string { return a.eng.LeaseSnapshot() }

var _ = filepath.Base

// Shutdown 关掉引擎与数据库。
func (a *App) Shutdown() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.eng != nil {
		a.eng.Close()
		a.eng = nil
	}
	if a.st != nil {
		a.st.Close()
		a.st = nil
	}
	if a.ws != nil {
		a.ws.Unlock()
		a.ws = nil
	}
}

// LastWorkspace 读上次打开的工作区（应用级配置里记）。
func LastWorkspace() string {
	p := filepath.Join(settings.Dir(), "last-workspace.txt")
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	// 用记事本 / PowerShell 改过这个文件会带上 UTF-8 BOM，不剥掉的话路径第一位是 U+FEFF，
	// OpenWorkspace 直接报「目录不存在」，上次的工作区就静默恢复不了了。
	return strings.TrimSpace(strings.TrimPrefix(string(b), "\ufeff"))
}

// rememberWorkspace 记下上次打开的工作区。
// 不记临时目录（测试用的 t.TempDir() 会污染用户的「上次工作区」）。
func rememberWorkspace(dir string) {
	if isTempDir(dir) {
		return
	}
	_ = os.MkdirAll(settings.Dir(), 0o755)
	_ = os.WriteFile(filepath.Join(settings.Dir(), "last-workspace.txt"), []byte(dir), 0o644)
}

// isTempDir 判断目录是否位于系统临时目录下。
func isTempDir(dir string) bool {
	tmp := os.TempDir()
	if tmp == "" {
		return false
	}
	t := filepath.Clean(strings.ToLower(tmp))
	d := filepath.Clean(strings.ToLower(dir))
	return d == t || strings.HasPrefix(d, t+string(filepath.Separator))
}
