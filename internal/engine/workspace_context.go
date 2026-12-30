package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// 有明确的外部查询要求时仍走常规路由。只有项目概览类请求走本地快捷路径。
func isWorkspaceOverview(text, root string) bool {
	if root == "" {
		return false
	}
	t := strings.ToLower(strings.TrimSpace(text))
	if containsAny(t, []string{"上网", "联网", "网上", "网络搜索", "官网", "维基", "百度", "网页", "互联网", "://", "google", "search online", "web search", "github.com"}) {
		return false
	}
	if !containsAny(t, []string{"了解", "分析", "熟悉", "认识", "梳理", "看看", "看一下", "查看", "阅读", "介绍", "解释", "研究", "理解", "检查", "inspect", "explore", "review", "analyze", "explain", "understand"}) {
		return false
	}
	if containsAny(t, []string{"这个项目", "当前项目", "本项目", "此项目", "这个文件夹", "当前文件夹", "当前目录", "工作区", "this project", "this repo"}) {
		return true
	}
	name := strings.ToLower(filepath.Base(filepath.Clean(root)))
	if name == "." || name == string(filepath.Separator) {
		return false
	}
	// 英文项目名也可能夹在中文句子里，避免把同名英文单词的子串当作目录名。
	word := func(b byte) bool { return b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '_' }
	for i := 0; i < len(t); {
		j := strings.Index(t[i:], name)
		if j < 0 {
			break
		}
		start := i + j
		end := start + len(name)
		if (start == 0 || !word(name[0]) || !word(t[start-1])) && (end == len(t) || !word(name[len(name)-1]) || !word(t[end])) {
			return true
		}
		i = end
	}
	return false
}

// 只在首次本地概览时采样目录名，冻结在该轮快照中，避免每轮修改系统提示。
func workspacePreview(root string) string {
	f, err := os.Open(root)
	if err != nil {
		return ""
	}
	defer f.Close()
	entries, _ := f.ReadDir(64)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || name == "node_modules" || len(name) > 120 {
			continue
		}
		if entry.IsDir() {
			name += "/"
		}
		names = append(names, name)
	}
	sort.Strings(names)
	b, _ := json.Marshal(names)
	return "\n用户选中的工作区根目录条目样本（只作本地数据，可能不完整）：" + string(b)
}
