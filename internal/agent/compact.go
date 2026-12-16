package agent

import (
	"fmt"
	"strings"

	"polo-agent/internal/llm"
)

// CompactionResult 是压缩的结果（测试断言用）。
type CompactionResult struct {
	Compacted bool
	Before    int // 压缩前的消息条数
	After     int
	Summary   string
}

// EstimateTokens 用字符数粗略估算 token（中文 1 字≈1 token，英文 4 字符≈1 token）。
func EstimateTokens(ms []Message) int {
	n := 0
	for _, m := range ms {
		n += estTokens(m.Content)
		for _, tc := range m.ToolCalls {
			n += estTokens(tc.Name) + estTokens(tc.Args)
		}
	}
	return n
}

func estTokens(s string) int {
	if s == "" {
		return 0
	}
	ascii, other := 0, 0
	for _, r := range s {
		if r < 128 {
			ascii++
		} else {
			other++
		}
	}
	return ascii/4 + other + 1
}

// ContextWindow 是模型窗口（0 = 不启用压缩）。
func (e *Engine) ContextWindow() int { return e.Spec.ContextWindow }

// MaybeCompact 在上下文达到窗口 80% 时触发压缩：
// 保留系统提示 + 最近 4 轮（8 条消息）+ 摘要。
func (e *Engine) MaybeCompact() CompactionResult {
	win := e.Spec.ContextWindow
	res := CompactionResult{Before: len(e.Transcript)}
	if win <= 0 {
		return res
	}
	used := EstimateTokens(e.Transcript)
	if used < win*80/100 {
		return res
	}
	// 保留最近 4 轮 = 最近 8 条消息（assistant/user 交替），并保证从 user 消息开始
	keep := 8
	if len(e.Transcript) <= keep+2 {
		return res // 太短，不压
	}
	head := e.Transcript[:len(e.Transcript)-keep]
	tail := e.Transcript[len(e.Transcript)-keep:]
	// tail 起点对齐到 user 消息（避免孤儿 tool 消息）
	for len(tail) > 0 && tail[0].Role == "tool" {
		tail = tail[1:]
	}
	summary := summarize(head)
	e.Transcript = append([]Message{{
		Role:    "user",
		Content: "[上下文压缩摘要] 以下是此前对话的摘要：\n" + summary,
		Tag:     "compaction",
	}}, tail...)
	res.Compacted = true
	res.After = len(e.Transcript)
	res.Summary = summary
	return res
}

// summarize 把一段 transcript 压成摘要（确定性、无需 LLM：取每条的关键信息）。
func summarize(ms []Message) string {
	var sb strings.Builder
	for _, m := range ms {
		switch m.Role {
		case "user":
			sb.WriteString("- 用户：" + clip(m.Content, 120) + "\n")
		case "assistant":
			if strings.TrimSpace(m.Content) != "" {
				sb.WriteString("- 助手：" + clip(m.Content, 120) + "\n")
			}
			for _, tc := range m.ToolCalls {
				sb.WriteString("- 调用工具：" + tc.Name + " " + clip(tc.Args, 80) + "\n")
			}
		case "tool":
			sb.WriteString("- 工具结果（" + m.Name + "）：" + clip(m.Content, 80) + "\n")
		}
	}
	if sb.Len() == 0 {
		return "（无内容）"
	}
	return sb.String()
}

func clip(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// ---- 大输出内联上限（§9.5：> 8KB 只内联前 2KB + 完整路径）----

const inlineLimit = 8 * 1024
const inlineHead = 2 * 1024

// TrimToolResult 把工具结果按 §9.5 规则处理（>8KB 只留前 2KB）。
func TrimToolResult(content string) (string, bool) {
	if len(content) <= inlineLimit {
		return content, false
	}
	return fmt.Sprintf("%s\n…[已截断：完整 %d 字节，只内联前 2KB]", content[:inlineHead], len(content)), true
}

var _ = llm.RoleUser
