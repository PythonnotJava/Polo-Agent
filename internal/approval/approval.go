// Package approval 是审批策略：manual / auto。
//
//   - manual：RequiresApproval 的工具都要用户点确认。
//   - auto（默认）：一律自动放行 —— 连不可逆清单（fs_delete / 覆盖已写文件 /
//     shell_exec / MCP 写工具）也不弹框。用户要的就是「别拦我」。
//
// 想收紧就切回 manual；不可逆清单仍然用于「标红提示」（UI 上打 irreversible 标签），
// 只是不再阻断执行。
package approval

// 模式。
const (
	ModeManual = "manual"
	ModeAuto   = "auto"
)

// IrreversibleTools 是不可逆清单（用于提示 / 标红；auto 模式下不再阻断）。
// 注意：fs_write 只在「覆盖已存在文件」时才算不可逆，由 NeedsApproval 的 targetExists 判断。
var IrreversibleTools = map[string]bool{
	"fs_delete":           true,
	"shell_exec":          true,
	"shell_exec_background": true,
}

// NeedsApproval 判断一次工具调用在当前模式下是否需要审批。
// existsFn 用于 fs_write 判断目标是否已存在（覆盖=不可逆）。
func NeedsApproval(mode, tool string, requiresApproval, targetExists bool, mcpReadOnly bool, isMCP bool) bool {
	if !requiresApproval && !isMCP {
		return false
	}
	if isMCP && mcpReadOnly {
		return false // 只读 MCP 工具不审批
	}
	if mode == ModeAuto {
		// auto：全部自动放行 —— 包括不可逆操作（用户明确要"别拦我"）。
		// 不可逆清单仍用于 UI 标红与 record，但不再阻断。
		return false
	}
	// manual：RequiresApproval 的都要确认
	return requiresApproval || (isMCP && !mcpReadOnly)
}

// DeniedResult 是审批拒绝时的标准返回。
func DeniedResult() string {
	return `{"error":"APPROVAL_DENIED","message":"用户拒绝了这次调用","hint":"换个方案，不要用完全相同的参数重试"}`
}
