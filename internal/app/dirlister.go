package app

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// DirEntry 是目录选择器里的一行。
type DirEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// DirListing 是一次目录枚举的结果。
type DirListing struct {
	// Path 是当前目录（空 = 正在看盘符根）
	Path string `json:"path"`
	// Parent 是上一级；空 = 已经在最顶层
	Parent string `json:"parent"`
	// Drives 是盘符列表（只在顶层 / 根时给）
	Drives []DirEntry `json:"drives,omitempty"`
	// Dirs 是当前目录下的子目录（隐藏目录不列）
	Dirs []DirEntry `json:"dirs"`
	// IsRoot 表示当前在「盘符根」这一层
	IsRoot bool `json:"isRoot"`
}

// ListDirs 列出某个目录下的子目录；path 为空时列出盘符（Windows）或 / 。
// 只读、不做任何写操作；不递归，避免在巨型目录上卡住。
func (a *App) ListDirs(path string) (*DirListing, error) {
	path = strings.TrimSpace(path)

	// 顶层：列盘符（Windows）或根 /
	if path == "" {
		out := &DirListing{IsRoot: true, Dirs: []DirEntry{}}
		for _, d := range listDrives() {
			out.Drives = append(out.Drives, d)
		}
		return out, nil
	}

	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("路径不合法: %w", err)
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return nil, fmt.Errorf("目录不存在: %s", abs)
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("不是目录: %s", abs)
	}

	out := &DirListing{Path: abs, Dirs: []DirEntry{}}
	// 上一级：到盘符根（C:\）就不再往上
	parent := filepath.Dir(abs)
	if parent == abs {
		out.Parent = "" // 已经到顶层
	} else {
		out.Parent = parent
	}
	// 顶层也顺便给盘符（方便直接跳盘）
	if runtime.GOOS == "windows" && len(abs) <= 3 {
		for _, d := range listDrives() {
			out.Drives = append(out.Drives, d)
		}
		out.IsRoot = true
	}

	entries, err := os.ReadDir(abs)
	if err != nil {
		return nil, fmt.Errorf("读目录失败: %w", err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue // 隐藏目录（.agent / .git 之类）不列
		}
		out.Dirs = append(out.Dirs, DirEntry{Name: name, Path: filepath.Join(abs, name)})
	}
	sort.Slice(out.Dirs, func(i, j int) bool {
		return strings.ToLower(out.Dirs[i].Name) < strings.ToLower(out.Dirs[j].Name)
	})
	return out, nil
}

// listDrives 返回可用的盘符（Windows）或根目录（其它系统）。
func listDrives() []DirEntry {
	if runtime.GOOS != "windows" {
		return []DirEntry{{Name: "/", Path: "/"}}
	}
	out := []DirEntry{}
	for c := 'A'; c <= 'Z'; c++ {
		root := string(c) + `:\`
		if _, err := os.Stat(root); err == nil {
			out = append(out, DirEntry{Name: string(c) + ":", Path: root})
		}
	}
	return out
}

// HomeDir 返回用户主目录（选择器的默认落脚点）。
func (a *App) HomeDir() string {
	if h, err := os.UserHomeDir(); err == nil {
		return h
	}
	return ""
}
