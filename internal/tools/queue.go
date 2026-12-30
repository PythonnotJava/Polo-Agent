package tools

import (
	"context"
	"path/filepath"
	"runtime"
	"strings"

	"polo-agent/internal/workspace"
)

// QueueLimit 以操作系统报告的逻辑 CPU 数为准。
func QueueLimit() int { return 2 * runtime.NumCPU() }

// Access 的零值独占整个批次。没有明确资源范围的工具按独占处理。
type Access struct {
	path   string
	write  bool
	shared bool
}

// WorkspaceRead 对整个工作区持有共享读权限。
func WorkspaceRead() Access { return Access{path: "/"} }

// ToolAccess 只用于排序。控制、审批、实际文件访问仍由原执行链处理。
func ToolAccess(root, name string, args map[string]any) Access {
	switch name {
	case "fs_search":
		// 搜索可能遍历整个工作区。
		return WorkspaceRead()
	case "fs_read", "fs_list", "fs_write", "fs_delete":
		p, _ := args["path"].(string)
		if name == "fs_list" && p == "" {
			p = "."
		}
		ws := workspace.Workspace{Root: root}
		resolved, err := ws.CanonicalPath(p)
		if err != nil {
			return Access{}
		}
		// 末尾加分隔符以区分 dir/ 与 dir2/，同时识别目录及其子文件。
		key := strings.ToLower(filepath.ToSlash(filepath.Clean(resolved)))
		return Access{path: strings.TrimRight(key, "/") + "/", write: name == "fs_write" || name == "fs_delete"}
	case "run_list", "run_inspect", "watch_list", "shell_job_output":
		return Access{shared: true}
	default:
		// shell 可能修改任意文件。skill_read、self_check 等会修改会话状态。
		return Access{}
	}
}

func (a Access) conflicts(b Access) bool {
	if a == (Access{}) || b == (Access{}) {
		return true
	}
	if a.shared || b.shared || (!a.write && !b.write) {
		return false
	}
	return a.path == "/" || b.path == "/" || strings.HasPrefix(a.path, b.path) || strings.HasPrefix(b.path, a.path)
}

// RunQueue 保证冲突调用的提交顺序，包括尚在等待的调用。每完成一个就释放依赖、
// 补足窗口。停止时不再派发，等已启动的任务退出后才交还结果切片的所有权。
func RunQueue(ctx context.Context, access []Access, limit int, run func(int) string) string {
	if ctx.Err() != nil {
		return "cancelled"
	}
	limit = min(max(1, limit), QueueLimit(), len(access))
	wait := make([]int, len(access))
	for i, a := range access {
		for _, prev := range access[:i] {
			if a.conflicts(prev) {
				wait[i]++
			}
		}
	}
	type completion struct {
		index   int
		outcome string
	}
	done := make(chan completion, limit)
	active := 0
	outcome := "continue"
	for {
		for i, deps := range wait {
			if active >= limit || outcome != "continue" || ctx.Err() != nil {
				break
			}
			if deps != 0 {
				continue
			}
			wait[i] = -1
			active++
			go func() {
				done <- completion{i, run(i)}
			}()
		}
		if active == 0 {
			if ctx.Err() != nil {
				return "cancelled"
			}
			return outcome
		}
		finished := <-done
		active--
		if outcome == "continue" && finished.outcome != "" {
			outcome = finished.outcome
		}
		for j := finished.index + 1; j < len(wait); j++ {
			if wait[j] > 0 && access[j].conflicts(access[finished.index]) {
				wait[j]--
			}
		}
	}
}
