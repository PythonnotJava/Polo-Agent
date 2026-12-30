// Package workspace 定义工作区目录契约、路径沙箱与文件锁。
// 所有 .agent 下的目录名只在这里定义一次，其余包引用这里的常量（D1）。
package workspace

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// 目录与文件名契约（唯一事实源）。
const (
	DirAgent   = ".agent"
	DirSkill   = ".skill"
	DirMCP     = ".mcp"
	DirTmp     = "tmp"
	DirLogs    = "logs"
	FileConfig = "config.json"
	FileState  = "state.db"
	FilePrefs  = "preferences.json"
	FileLock   = "lock"
	FileGitIgn = ".gitignore"

	// SkillFile 是每个 skill 目录的入口文件名。
	SkillFile = "SKILL.md"
)

// 默认 .gitignore 内容（只忽略运行时产物，用户自己写的技能/配置要能提交）。
const defaultGitIgnore = "state.db\nstate.db-*\nlogs/\ntmp/\nlock\n"

// Workspace 是一个已打开的工作区。
type Workspace struct {
	Root     string // 绝对路径
	AgentDir string // <root>/.agent
	ID       string // 由绝对路径派生的稳定哈希

	mu     sync.Mutex
	lockFh *os.File
}

// IDFor 由绝对路径派生稳定哈希（同目录每次相同，跨机器无关）。
func IDFor(absRoot string) string {
	h := sha256.Sum256([]byte(strings.ToLower(filepath.Clean(absRoot))))
	return "ws-" + hex.EncodeToString(h[:8])
}

// Open 打开（必要时创建）一个工作区，幂等地补齐 .agent 目录契约。
// 幂等：已存在的文件不覆盖、不删除，只在缺失时创建。
func Open(dir string) (*Workspace, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("workspace.open: 目录为空")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("workspace.open: %w", err)
	}
	abs = filepath.Clean(abs)
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return nil, fmt.Errorf("workspace.open: 创建根目录失败: %w", err)
	}
	w := &Workspace{Root: abs, AgentDir: filepath.Join(abs, DirAgent), ID: IDFor(abs)}
	if err := w.ensure(); err != nil {
		return nil, err
	}
	return w, nil
}

// legacyDirs 是老版本用过的目录名（无点前缀）。打开工作区时一次性改名到新名字。
var legacyDirs = map[string]string{
	"skill": DirSkill, // .agent/skill   → .agent/.skill
	"mcp":   DirMCP,   // .agent/mcp     → .agent/.mcp
}

// migrateLegacyDirs 把老的 .agent/skill、.agent/mcp 改名成 .agent/.skill、.agent/.mcp。
// 只在「新目录不存在 && 老目录存在」时动，绝不会覆盖已有数据。
func (w *Workspace) migrateLegacyDirs() error {
	for oldName, newName := range legacyDirs {
		oldPath := filepath.Join(w.AgentDir, oldName)
		newPath := filepath.Join(w.AgentDir, newName)
		if _, err := os.Stat(oldPath); err != nil {
			continue // 老的没有：不用迁
		}
		if _, err := os.Stat(newPath); err == nil {
			continue // 两个都在：不动（用户自己已经建了新的）
		}
		if err := os.Rename(oldPath, newPath); err != nil {
			return fmt.Errorf("workspace.migrate: %s → %s 失败: %w", oldName, newName, err)
		}
	}
	return nil
}

// ensure 只补缺失项，不覆盖已有内容（mtime 不变）。
func (w *Workspace) ensure() error {
	if err := w.migrateLegacyDirs(); err != nil {
		return err
	}
	dirs := []string{
		w.AgentDir,
		filepath.Join(w.AgentDir, DirSkill),
		filepath.Join(w.AgentDir, DirMCP),
		filepath.Join(w.AgentDir, DirTmp),
		filepath.Join(w.AgentDir, DirLogs),
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("workspace.ensure: %w", err)
		}
	}
	files := map[string]string{
		filepath.Join(w.AgentDir, FileGitIgn): defaultGitIgnore,
		filepath.Join(w.AgentDir, FileConfig): defaultConfigJSON,
		filepath.Join(w.AgentDir, FilePrefs):  defaultPreferencesJSON,
	}
	for p, content := range files {
		if _, err := os.Stat(p); err == nil {
			continue // 已存在：绝不覆盖
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("workspace.ensure: %w", err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			return fmt.Errorf("workspace.ensure: 写 %s 失败: %w", p, err)
		}
	}
	return nil
}

const defaultConfigJSON = `{
  "version": 1,
  "approvalMode": "auto",
  "watchers": []
}
`

const defaultPreferencesJSON = `{
  "ask_policy": "default",
  "objection_policy": "default",
  "defaults": { "language": "zh-CN", "output_format": "markdown" },
  "notes": []
}
`

// Agent 路径辅助 -------------------------------------------------------------

func (w *Workspace) SkillDir() string   { return filepath.Join(w.AgentDir, DirSkill) }
func (w *Workspace) MCPDir() string     { return filepath.Join(w.AgentDir, DirMCP) }
func (w *Workspace) TmpDir() string     { return filepath.Join(w.AgentDir, DirTmp) }
func (w *Workspace) LogsDir() string    { return filepath.Join(w.AgentDir, DirLogs) }
func (w *Workspace) StatePath() string  { return filepath.Join(w.AgentDir, FileState) }
func (w *Workspace) ConfigPath() string { return filepath.Join(w.AgentDir, FileConfig) }
func (w *Workspace) PrefsPath() string  { return filepath.Join(w.AgentDir, FilePrefs) }
func (w *Workspace) LockPath() string   { return filepath.Join(w.AgentDir, FileLock) }

// Resolve 把相对路径解析成工作区内的绝对路径，并做沙箱校验。
// 规则：相对路径以工作区根为基准；拒绝 `..` 逃逸、绝对路径逃逸、符号链接逃逸。
func (w *Workspace) Resolve(rel string) (string, error) {
	return w.resolve(rel, false)
}

// CanonicalPath 仅用于调度时识别同一路径的多个写法。实际读写仍通过 Resolve 重新校验。
func (w *Workspace) CanonicalPath(rel string) (string, error) {
	return w.resolve(rel, true)
}

func (w *Workspace) resolve(rel string, canonical bool) (string, error) {
	if rel == "" {
		return "", &PathError{Rel: rel, Reason: "路径为空"}
	}
	if filepath.IsAbs(rel) || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "\\") {
		// 绝对路径只允许落在工作区内。
		if !w.within(w.Root, rel) {
			return "", &PathError{Rel: rel, Reason: "绝对路径越出工作区"}
		}
		return w.checkSymlink(rel, canonical)
	}
	joined := filepath.Clean(filepath.Join(w.Root, filepath.FromSlash(rel)))
	if !w.within(w.Root, joined) {
		return "", &PathError{Rel: rel, Reason: "路径逃逸（..）"}
	}
	return w.checkSymlink(joined, canonical)
}

// within 判断 target 是否在 root 之内（含 root 本身）。
func (w *Workspace) within(root, target string) bool {
	r := filepath.Clean(root)
	t := filepath.Clean(target)
	if strings.EqualFold(r, t) {
		return true
	}
	sep := string(filepath.Separator)
	rr := r
	if !strings.HasSuffix(rr, sep) {
		rr += sep
	}
	return strings.HasPrefix(strings.ToLower(t), strings.ToLower(rr))
}

// checkSymlink 解析已存在部分的符号链接，确认最终仍在工作区内。
func (w *Workspace) checkSymlink(abs string, canonical bool) (string, error) {
	// 找到最深的已存在祖先，对它做 EvalSymlinks。
	probe := abs
	for {
		if _, err := os.Lstat(probe); err == nil {
			break
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			break
		}
		probe = parent
	}
	real, err := filepath.EvalSymlinks(probe)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return abs, nil
		}
		return "", &PathError{Rel: abs, Reason: "解析符号链接失败: " + err.Error()}
	}
	// 把剩余未存在的部分拼回真实路径。
	rest, _ := filepath.Rel(probe, abs)
	if rest == "." {
		rest = ""
	}
	realFull := filepath.Join(real, rest)
	if !w.within(w.Root, realFull) {
		// root 自身也可能在符号链接下，做一次真实化再比较。
		rootReal, err := filepath.EvalSymlinks(w.Root)
		if err == nil && w.within(rootReal, realFull) {
			// 允许：真实根之内
		} else {
			return "", &PathError{Rel: abs, Reason: "符号链接逃出工作区"}
		}
	}
	if canonical {
		return realFull, nil
	}
	return abs, nil
}

// PathError 是沙箱拒绝。
type PathError struct {
	Rel    string
	Reason string
}

func (e *PathError) Error() string {
	return fmt.Sprintf("路径被沙箱拒绝: %s（%s）", e.Rel, e.Reason)
}

// IsPathError 判断是否为沙箱拒绝。
func IsPathError(err error) bool {
	var pe *PathError
	return errors.As(err, &pe)
}

// Rel 把工作区内绝对路径转回相对路径（用于展示）。
func (w *Workspace) Rel(abs string) string {
	r, err := filepath.Rel(w.Root, abs)
	if err != nil {
		return abs
	}
	return filepath.ToSlash(r)
}

// TryLock 拿工作区锁，防双开写坏 state.db。拿不到返回 error。
func (w *Workspace) TryLock() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lockFh != nil {
		return nil
	}
	fh, err := os.OpenFile(w.LockPath(), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return fmt.Errorf("workspace.lock: %w", err)
	}
	// Windows 上靠独占打开 + 写入 pid；进程退出操作系统会释放句柄。
	if _, err := fh.WriteAt([]byte(fmt.Sprintf("%d\n", os.Getpid())), 0); err != nil {
		fh.Close()
		return fmt.Errorf("workspace.lock: 已有一个 Polo 实例在写这个工作区")
	}
	w.lockFh = fh
	return nil
}

// Unlock 释放工作区锁。
func (w *Workspace) Unlock() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lockFh != nil {
		_ = w.lockFh.Close()
		w.lockFh = nil
	}
}
