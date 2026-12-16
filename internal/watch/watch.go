// Package watch 是监听轨（L2）：文件变更 / MCP 通知 / 定时器。
// 监听本身不花 LLM；事件先合并（同 watcher 窗口内 → 一条 observation）、再限流。
package watch

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

// Watcher 是 .agent/config.json 里的一条 watcher。
type Watcher struct {
	ID         string   `json:"id"`
	Type       string   `json:"type"` // file | schedule | mcp
	Path       string   `json:"path,omitempty"`
	Events     []string `json:"events,omitempty"`
	DebounceMs int      `json:"debounceMs,omitempty"`
	Sink       string   `json:"sink"` // notify | feed:<runId> | drop
	Server     string   `json:"server,omitempty"`
	Kind       string   `json:"kind,omitempty"`
	EveryMs    int      `json:"everyMs,omitempty"` // schedule 用（简化：毫秒）
	RRule      string   `json:"rrule,omitempty"`   // schedule 用（示意，仅解析 FREQ）
	Enabled    bool     `json:"enabled"`
}

// Observation 是一条合并后的观察。
type Observation struct {
	WatcherID string   `json:"watcherId"`
	Type      string   `json:"type"`
	Sink      string   `json:"sink"`
	Summary   string   `json:"summary"`
	Events    int      `json:"events"`
	Paths     []string `json:"paths,omitempty"`
	At        string   `json:"at"`
}

// Fire 是限流后的唤醒（交给上层：notify → 对话轨观察卡；feed → Run inbox）。
type Fire struct {
	WatcherID string
	Sink      string
	Observation Observation
}

// Manager 管理所有 watcher。
type Manager struct {
	Root    string
	OnFire  func(Fire)
	OnFired func(watcherID string, count int) // watcher.fired 事件

	mu       sync.Mutex
	watchers map[string]*runner
	// maxWakePerMin 每 watcher ≤ 1 次唤醒/分钟（D12）。
	maxWakePerMin int
}

type runner struct {
	W          Watcher
	manager    *Manager
	root       string
	fsw        *fsnotify.Watcher
	ctx        context.Context
	cancel     context.CancelFunc

	mu        sync.Mutex
	buf       []string
	timer     *time.Timer
	lastWake  time.Time
	pending   int // 限流期间累积的事件数
	stopped   bool
	fireCount int
}

// NewManager 建一个监听管理器。
func NewManager(root string) *Manager {
	return &Manager{Root: root, watchers: map[string]*runner{}, maxWakePerMin: 1}
}

// SetOnFire 设置唤醒回调。
func (m *Manager) SetOnFire(fn func(Fire)) { m.mu.Lock(); m.OnFire = fn; m.mu.Unlock() }
func (m *Manager) SetOnFired(fn func(string, int)) { m.mu.Lock(); m.OnFired = fn; m.mu.Unlock() }

// Add 添加（或替换）一个 watcher 并启动。
func (m *Manager) Add(w Watcher) error {
	if w.ID == "" {
		w.ID = fmt.Sprintf("w-%d", time.Now().UnixNano())
	}
	if w.DebounceMs <= 0 {
		w.DebounceMs = 2000 // 默认 2s 合并窗口
	}
	if w.Sink == "" {
		w.Sink = "notify"
	}
	m.Remove(w.ID)
	ctx, cancel := context.WithCancel(context.Background())
	r := &runner{W: w, ctx: ctx, cancel: cancel, manager: m, root: m.Root}
	m.mu.Lock()
	m.watchers[w.ID] = r
	m.mu.Unlock()

	switch w.Type {
	case "file":
		if err := r.startFile(m.Root); err != nil {
			m.Remove(w.ID)
			return err
		}
	case "schedule":
		go r.runSchedule()
	case "mcp":
		// MCP 通知由 mcp 包回调进来（Feed 方法）；这里只登记。
	default:
		m.Remove(w.ID)
		return fmt.Errorf("不支持的 watcher 类型: %s", w.Type)
	}
	return nil
}

// Remove 停止并删除一个 watcher。
func (m *Manager) Remove(id string) {
	m.mu.Lock()
	r := m.watchers[id]
	delete(m.watchers, id)
	m.mu.Unlock()
	if r != nil {
		r.stop()
	}
}

// List 列出所有 watcher。
func (m *Manager) List() []Watcher {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Watcher, 0, len(m.watchers))
	for _, r := range m.watchers {
		out = append(out, r.W)
	}
	return out
}

// Stop 停掉全部。
func (m *Manager) Stop() {
	m.mu.Lock()
	list := make([]*runner, 0, len(m.watchers))
	for _, r := range m.watchers {
		list = append(list, r)
	}
	m.watchers = map[string]*runner{}
	m.mu.Unlock()
	for _, r := range list {
		r.stop()
	}
}

// FireCount 某 watcher 的唤醒次数（测试断言用：20 次改动 → 1 次唤醒）。
func (m *Manager) FireCount(id string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.watchers[id]; r != nil {
		return r.fireCount
	}
	return 0
}

// Feed 由 MCP 通知层调用：往某 watcher 灌一条事件。
func (m *Manager) Feed(id, path string) {
	m.mu.Lock()
	r := m.watchers[id]
	m.mu.Unlock()
	if r != nil {
		r.ingest(path)
	}
}

func (r *runner) stop() {
	r.mu.Lock()
	r.stopped = true
	if r.timer != nil {
		r.timer.Stop()
	}
	r.mu.Unlock()
	r.cancel()
	if r.fsw != nil {
		_ = r.fsw.Close()
	}
}

func (r *runner) startFile(root string) error {
	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	r.fsw = fsw
	// 监听 root（如果 Path 带目录前缀，就监听那个目录）。简化：监听 root 递归。
	if err := addRecursive(fsw, root); err != nil {
		fsw.Close()
		return err
	}
	go func() {
		for {
			select {
			case <-r.ctx.Done():
				return
			case ev, ok := <-fsw.Events:
				if !ok {
					return
				}
				if !r.match(ev.Name, ev.Op.String()) {
					continue
				}
				r.ingest(relOf(root, ev.Name))
			case _, ok := <-fsw.Errors:
				if !ok {
					return
				}
			}
		}
	}()
	return nil
}

// match 判断事件是否命中 watcher 的 path glob 与 events 过滤。
func (r *runner) match(absPath, op string) bool {
	rel := filepath.ToSlash(relOf(r.root, absPath))
	pat := filepath.ToSlash(r.W.Path)
	if pat != "" && pat != "**" {
		if ok, _ := matchGlob(pat, rel); !ok {
			return false
		}
	}
	if len(r.W.Events) > 0 {
		low := strings.ToLower(op)
		hit := false
		for _, e := range r.W.Events {
			if strings.Contains(low, strings.ToLower(e)) {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}
	return true
}

func relOf(root, abs string) string {
	rel, err := filepath.Rel(root, abs)
	if err != nil {
		return abs
	}
	return rel
}

// ingest 记录一次命中：合并（debounce）+ 限流（1 次唤醒/分钟）。
func (r *runner) ingest(path string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		return
	}
	r.buf = append(r.buf, path)
	if len(r.buf) > 20 {
		r.buf = r.buf[len(r.buf)-20:] // 摘要最多 20 个事件
	}
	if r.timer != nil {
		return // 已经在等窗口
	}
	win := time.Duration(r.W.DebounceMs) * time.Millisecond
	now := time.Now()
	wait := win
	if !r.lastWake.IsZero() && r.manager != nil {
		elapsed := now.Sub(r.lastWake)
		minGap := time.Minute / time.Duration(r.manager.maxWakePerMin)
		if elapsed < minGap {
			// 限流：继续累积，不丢
			wait = minGap - elapsed
			r.pending++
		}
	}
	r.timer = time.AfterFunc(wait, r.flush)
}

func (r *runner) flush() {
	r.mu.Lock()
	if r.stopped {
		r.mu.Unlock()
		return
	}
	paths := r.buf
	r.buf = nil
	r.timer = nil
	r.lastWake = time.Now()
	r.fireCount++
	r.mu.Unlock()

	summary := fmt.Sprintf("%s 触发：%d 个事件", r.W.ID, len(paths))
	if len(paths) > 0 {
		summary += "（" + strings.Join(dedupe(paths), ", ") + "）"
	}
	obs := Observation{
		WatcherID: r.W.ID, Type: r.W.Type, Sink: r.W.Sink,
		Summary: summary, Events: len(paths), Paths: dedupe(paths),
		At: time.Now().UTC().Format(time.RFC3339Nano),
	}
	m := r.manager
	if m != nil {
		if m.OnFire != nil {
			m.OnFire(Fire{WatcherID: r.W.ID, Sink: r.W.Sink, Observation: obs})
		}
		if m.OnFired != nil {
			m.OnFired(r.W.ID, len(paths))
		}
	}
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func (r *runner) runSchedule() {
	every := time.Duration(r.W.EveryMs) * time.Millisecond
	if every <= 0 {
		every = time.Duration(parseRRule(r.W.RRule))
	}
	if every <= 0 {
		every = time.Hour
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-t.C:
			r.ingest("schedule:" + r.W.ID)
		}
	}
}

// parseRRule 极简解析：FREQ=HOURLY/MINUTELY/DAILY。
func parseRRule(s string) time.Duration {
	up := strings.ToUpper(s)
	switch {
	case strings.Contains(up, "MINUTELY"):
		return time.Minute
	case strings.Contains(up, "HOURLY"):
		return time.Hour
	case strings.Contains(up, "DAILY"):
		return 24 * time.Hour
	}
	return 0
}

// addRecursive 递归监听（跳过 .agent/.git/node_modules）。
func addRecursive(fsw *fsnotify.Watcher, root string) error {
	return filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if !info.IsDir() {
			return nil
		}
		base := filepath.Base(path)
		if base == ".agent" || base == ".git" || base == "node_modules" {
			return filepath.SkipDir
		}
		_ = fsw.Add(path)
		return nil
	})
}

// matchGlob 支持 `src/**/*.ts` 这种 ** 语义。
func matchGlob(pattern, name string) (bool, error) {
	pattern = strings.ReplaceAll(pattern, "\\", "/")
	name = strings.ReplaceAll(name, "\\", "/")
	if !strings.Contains(pattern, "**") {
		return filepath.Match(pattern, name)
	}
	// 拆成 前缀/**/后缀 或 **/后缀
	parts := strings.Split(pattern, "**")
	prefix := strings.TrimSuffix(parts[0], "/")
	suffix := strings.TrimPrefix(parts[len(parts)-1], "/")
	if prefix != "" && !strings.HasPrefix(name, prefix+"/") {
		return false, nil
	}
	if suffix != "" {
		ok, err := filepath.Match(suffix, filepath.Base(name))
		if err != nil {
			return false, err
		}
		if !ok {
			// 也允许整段匹配（如 dir/*.ts）
			if ok2, _ := filepath.Match(suffix, name); ok2 {
				return true, nil
			}
			return false, nil
		}
	}
	return true, nil
}

// MarshalWatchers 序列化 watcher 列表。
func MarshalWatchers(list []Watcher) string {
	b, _ := json.Marshal(list)
	return string(b)
}
