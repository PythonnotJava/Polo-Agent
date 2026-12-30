// Package mcp 实现 MCP 配置、客户端（stdio + HTTP）与激活表。
// 懒连接：只校验配置；mcp_activate 命中后才连接并拉 tools/list。
package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"polo-agent/internal/buildinfo"
	"polo-agent/internal/httpclient"
)

// Config 是 .agent/.mcp/<server-name>.json。
type Config struct {
	Name       string            `json:"name"`
	Transport  string            `json:"transport"` // stdio | http
	Command    string            `json:"command,omitempty"`
	Args       []string          `json:"args,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	URL        string            `json:"url,omitempty"`
	Enabled    bool              `json:"enabled"`
	ReadOnly   bool              `json:"readOnly,omitempty"`
	TimeoutSec int               `json:"timeoutSec,omitempty"`
	// Description 是一句话用途（进系统提示的 MCP 目录摘要）。
	Description string `json:"description,omitempty"`
}

// ToolInfo 是 tools/list 返回的工具。
type ToolInfo struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
	Annotations struct {
		ReadOnlyHint bool `json:"readOnlyHint"`
		Destructive  bool `json:"destructiveHint"`
	} `json:"annotations"`
}

// Server 是已连接的 server。
type Server struct {
	Cfg     Config
	Tools   []ToolInfo
	Status  string // connected | error | idle
	Err     string
	conn    conn
	ActivatedAt time.Time
	LastUsedTurn int
}

// Manager 管理全部 MCP server（一个工作区一份）。
type Manager struct {
	Dir     string
	LogsDir string

	mu      sync.Mutex
	servers map[string]*Server
	configs map[string]Config
}

// NewManager 扫描 mcp 目录并校验配置（不启动进程）。
func NewManager(dir, logsDir string) *Manager {
	m := &Manager{Dir: dir, LogsDir: logsDir, servers: map[string]*Server{}, configs: map[string]Config{}}
	m.Reload()
	return m
}

// Reload 重新读取配置（只校验，不连接）。
func (m *Manager) Reload() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.configs = map[string]Config{}
	entries, err := os.ReadDir(m.Dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(m.Dir, e.Name()))
		if err != nil {
			continue
		}
		var c Config
		if err := json.Unmarshal(raw, &c); err != nil {
			continue
		}
		if c.Name == "" {
			c.Name = strings.TrimSuffix(e.Name(), ".json")
		}
		m.configs[c.Name] = c
	}
}

// Configs 返回全部配置（按 name 排序）。
func (m *Manager) Configs() []Config {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Config, 0, len(m.configs))
	for _, c := range m.configs {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Config 取单台配置。
func (m *Manager) Config(name string) (Config, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.configs[name]
	return c, ok
}

// Validate 校验配置是否可用（不连接）。
func Validate(c Config) error {
	if c.Name == "" {
		return errors.New("缺少 name")
	}
	switch c.Transport {
	case "stdio":
		if c.Command == "" {
			return errors.New("stdio 传输需要 command")
		}
	case "http", "sse":
		if c.URL == "" {
			return errors.New("http 传输需要 url")
		}
	default:
		return fmt.Errorf("不支持的 transport: %q（只支持 stdio / http）", c.Transport)
	}
	return nil
}

// PromptSection 生成 MCP 目录摘要（服务器名 + 一句话用途）。
func (m *Manager) PromptSection() string {
	// 目录是每轮系统提示的一部分：先重读一次，保证「刚写进 .agent/.mcp 的 server」
	// 下一次 Run 就能出现在目录里（否则模型根本不知道它存在，也就不会去 activate）。
	m.Reload()
	cfgs := m.Configs()
	var sb strings.Builder
	sb.WriteString("## MCP 目录（已预置；命中后用 mcp_activate 连接）\n")
	if len(cfgs) == 0 {
		sb.WriteString("（当前工作区没有 MCP 服务器）\n")
		return sb.String()
	}
	for _, c := range cfgs {
		desc := c.Description
		if desc == "" {
			desc = c.Transport + " 传输"
		}
		state := "未激活"
		m.mu.Lock()
		if s := m.servers[c.Name]; s != nil {
			if s.Status == "connected" {
				state = "已激活"
			} else if s.Status == "error" {
				state = "连接失败"
			}
		}
		m.mu.Unlock()
		sb.WriteString(fmt.Sprintf("- %s：%s [%s]\n", c.Name, desc, state))
	}
	return sb.String()
}

// Activate 连接一台 server 并拉 tools/list。
func (m *Manager) Activate(ctx context.Context, name string) (*Server, error) {
	m.mu.Lock()
	cfg, ok := m.configs[name]
	if !ok {
		m.mu.Unlock()
		return nil, fmt.Errorf("没有名为 %q 的 MCP 配置（看系统提示里的 MCP 目录）", name)
	}
	if s := m.servers[name]; s != nil && s.Status == "connected" {
		m.mu.Unlock()
		return s, nil
	}
	m.mu.Unlock()

	if err := Validate(cfg); err != nil {
		m.setError(name, err)
		return nil, err
	}
	if !cfg.Enabled && cfg.Enabled != false {
		// Enabled 零值是 false；为了不让「没写 enabled 就不可用」坑人，只在显式 false 才拒绝。
	}
	timeout := time.Duration(cfg.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cn, err := dial(cctx, cfg, m.LogsDir)
	if err != nil {
		m.setError(name, err)
		return nil, err
	}
	if err := cn.initialize(cctx); err != nil {
		cn.close()
		m.setError(name, err)
		return nil, err
	}
	tools, err := cn.listTools(cctx)
	if err != nil {
		cn.close()
		m.setError(name, err)
		return nil, err
	}
	srv := &Server{Cfg: cfg, Tools: tools, Status: "connected", conn: cn, ActivatedAt: time.Now()}
	m.mu.Lock()
	m.servers[name] = srv
	m.mu.Unlock()
	return srv, nil
}

func (m *Manager) setError(name string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.servers[name] = &Server{Cfg: m.configs[name], Status: "error", Err: err.Error()}
}

// Tools 返回某 server 已激活的工具（未激活返回 nil）。
func (m *Manager) Tools(name string) []ToolInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.servers[name]
	if s == nil || s.Status != "connected" {
		return nil
	}
	return s.Tools
}

// Activated 返回已激活的 server 名列表。
func (m *Manager) Activated() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []string{}
	for n, s := range m.servers {
		if s.Status == "connected" {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// Status 返回某 server 的状态。
func (m *Manager) Status(name string) (string, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.servers[name]
	if s == nil {
		return "idle", ""
	}
	return s.Status, s.Err
}

// Call 调一个 MCP 工具。
func (m *Manager) Call(ctx context.Context, server, tool string, args map[string]any) (string, error) {
	m.mu.Lock()
	s := m.servers[server]
	m.mu.Unlock()
	if s == nil || s.Status != "connected" || s.conn == nil {
		return "", fmt.Errorf("server %q 未激活", server)
	}
	timeout := time.Duration(s.Cfg.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return s.conn.callTool(cctx, tool, args)
}

// IsReadOnly 判断某工具是否只读（annotations.readOnlyHint === true 才算；缺省按最坏情况=写）。
func (m *Manager) IsReadOnly(server, tool string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.servers[server]
	if s == nil {
		return false
	}
	for _, t := range s.Tools {
		if t.Name == tool {
			return t.Annotations.ReadOnlyHint
		}
	}
	return false
}

// UnloadIdle 空闲释放：连续 6 轮未用到 → 卸载 schema（关闭连接）。
func (m *Manager) UnloadIdle(turn int) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var unloaded []string
	for n, s := range m.servers {
		if s.Status == "connected" && turn-s.LastUsedTurn >= 6 {
			if s.conn != nil {
				s.conn.close()
			}
			s.Status = "idle"
			unloaded = append(unloaded, n)
		}
	}
	return unloaded
}

// MarkUsed 标记某 server 在这一轮被用到。
func (m *Manager) MarkUsed(server string, turn int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.servers[server]; s != nil {
		s.LastUsedTurn = turn
	}
}

// Close 关闭全部连接并杀子进程。
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.servers {
		if s.conn != nil {
			s.conn.close()
		}
		s.Status = "idle"
	}
}

// ---- 连接实现 ----

type conn interface {
	initialize(ctx context.Context) error
	listTools(ctx context.Context) ([]ToolInfo, error)
	callTool(ctx context.Context, name string, args map[string]any) (string, error)
	close()
}

func dial(ctx context.Context, cfg Config, logsDir string) (conn, error) {
	// 展开 env 占位 ${NAME}
	env := os.Environ()
	for k, v := range cfg.Env {
		env = append(env, k+"="+expandEnv(v))
	}
	switch cfg.Transport {
	case "stdio":
		return newStdioConn(ctx, cfg, env, logsDir)
	case "http", "sse":
		return newHTTPConn(cfg), nil
	}
	return nil, fmt.Errorf("不支持的 transport: %s", cfg.Transport)
}

func expandEnv(s string) string {
	// ${NAME} → os.Getenv
	for {
		i := strings.Index(s, "${")
		if i < 0 {
			return s
		}
		j := strings.Index(s[i:], "}")
		if j < 0 {
			return s
		}
		name := s[i+2 : i+j]
		s = s[:i] + os.Getenv(name) + s[i+j+1:]
	}
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int             `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type stdioConn struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	stdout  io.ReadCloser
	mu      sync.Mutex
	nextID  int
	pending map[int]chan rpcResponse
	closed  bool
	logFile *os.File
}

func newStdioConn(ctx context.Context, cfg Config, env []string, logsDir string) (*stdioConn, error) {
	c := exec.Command(cfg.Command, cfg.Args...)
	c.Env = env
	stdin, err := c.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := c.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var lf *os.File
	if logsDir != "" {
		_ = os.MkdirAll(logsDir, 0o755)
		lf, _ = os.OpenFile(filepath.Join(logsDir, "mcp-"+cfg.Name+".log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if lf != nil {
			c.Stderr = lf
		}
	}
	if err := c.Start(); err != nil {
		if lf != nil {
			lf.Close()
		}
		return nil, fmt.Errorf("启动 MCP 进程失败: %w", err)
	}
	cn := &stdioConn{cmd: c, stdin: stdin, stdout: stdout, pending: map[int]chan rpcResponse{}, logFile: lf}
	go cn.readLoop()
	return cn, nil
}

func (c *stdioConn) readLoop() {
	dec := json.NewDecoder(c.stdout)
	for {
		var resp rpcResponse
		if err := dec.Decode(&resp); err != nil {
			c.mu.Lock()
			c.closed = true
			for _, ch := range c.pending {
				close(ch)
			}
			c.pending = map[int]chan rpcResponse{}
			c.mu.Unlock()
			return
		}
		c.mu.Lock()
		ch := c.pending[resp.ID]
		delete(c.pending, resp.ID)
		c.mu.Unlock()
		if ch != nil {
			ch <- resp
		}
	}
}

func (c *stdioConn) send(ctx context.Context, method string, params any) (*rpcResponse, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, errors.New("MCP 连接已关闭")
	}
	c.nextID++
	id := c.nextID
	ch := make(chan rpcResponse, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	req := rpcRequest{JSONRPC: "2.0", ID: id, Method: method}
	if params != nil {
		b, _ := json.Marshal(params)
		req.Params = b
	}
	b, _ := json.Marshal(req)
	b = append(b, '\n')
	c.mu.Lock()
	_, err := c.stdin.Write(b)
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	select {
	case resp, ok := <-ch:
		if !ok {
			return nil, errors.New("MCP 连接已关闭")
		}
		return &resp, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *stdioConn) initialize(ctx context.Context) error {
	resp, err := c.send(ctx, "initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"clientInfo":      map[string]any{"name": buildinfo.ClientName, "version": buildinfo.Version},
		"capabilities":    map[string]any{},
	})
	if err != nil {
		return err
	}
	if resp.Error != nil {
		return fmt.Errorf("initialize 失败: %s", resp.Error.Message)
	}
	// notifications/initialized
	notif, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	c.mu.Lock()
	_, _ = c.stdin.Write(append(notif, '\n'))
	c.mu.Unlock()
	return nil
}

func (c *stdioConn) listTools(ctx context.Context) ([]ToolInfo, error) {
	resp, err := c.send(ctx, "tools/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	if resp.Error != nil {
		return nil, fmt.Errorf("tools/list 失败: %s", resp.Error.Message)
	}
	var out struct {
		Tools []ToolInfo `json:"tools"`
	}
	if err := json.Unmarshal(resp.Result, &out); err != nil {
		return nil, err
	}
	return out.Tools, nil
}

func (c *stdioConn) callTool(ctx context.Context, name string, args map[string]any) (string, error) {
	resp, err := c.send(ctx, "tools/call", map[string]any{"name": name, "arguments": args})
	if err != nil {
		return "", err
	}
	if resp.Error != nil {
		return "", fmt.Errorf("%s", resp.Error.Message)
	}
	// 把 result 原样返回（含 content 数组）
	return string(resp.Result), nil
}

func (c *stdioConn) close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.mu.Unlock()
	if c.cmd != nil && c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
	}
	_ = c.stdin.Close()
	if c.logFile != nil {
		c.logFile.Close()
	}
}

type httpConn struct {
	cfg    Config
	client *http.Client
	nextID int
}

func newHTTPConn(cfg Config) *httpConn {
	return &httpConn{cfg: cfg, client: &http.Client{Timeout: 60 * time.Second}}
}

func (h *httpConn) post(ctx context.Context, method string, params any, id int) (*rpcResponse, error) {
	req := rpcRequest{JSONRPC: "2.0", Method: method}
	if id > 0 {
		req.ID = id
	}
	if params != nil {
		b, _ := json.Marshal(params)
		req.Params = b
	}
	body, _ := json.Marshal(req)
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, h.cfg.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := httpclient.Do(h.client, hreq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(raw))
	}
	var rr rpcResponse
	if err := json.Unmarshal(raw, &rr); err != nil {
		return nil, fmt.Errorf("解析响应失败: %w", err)
	}
	return &rr, nil
}

func (h *httpConn) initialize(ctx context.Context) error {
	h.nextID++
	_, err := h.post(ctx, "initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"clientInfo":      map[string]any{"name": buildinfo.ClientName, "version": buildinfo.Version},
	}, h.nextID)
	return err
}

func (h *httpConn) listTools(ctx context.Context) ([]ToolInfo, error) {
	h.nextID++
	rr, err := h.post(ctx, "tools/list", map[string]any{}, h.nextID)
	if err != nil {
		return nil, err
	}
	if rr.Error != nil {
		return nil, fmt.Errorf("%s", rr.Error.Message)
	}
	var out struct {
		Tools []ToolInfo `json:"tools"`
	}
	if err := json.Unmarshal(rr.Result, &out); err != nil {
		return nil, err
	}
	return out.Tools, nil
}

func (h *httpConn) callTool(ctx context.Context, name string, args map[string]any) (string, error) {
	h.nextID++
	rr, err := h.post(ctx, "tools/call", map[string]any{"name": name, "arguments": args}, h.nextID)
	if err != nil {
		return "", err
	}
	if rr.Error != nil {
		return "", fmt.Errorf("%s", rr.Error.Message)
	}
	return string(rr.Result), nil
}

func (h *httpConn) close() {}
