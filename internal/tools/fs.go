package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"polo-agent/internal/protocol"
	"polo-agent/internal/workspace"
)

// ---- 文件工具 ----

const maxReadBytes = 256 * 1024 // 单次 fs_read 256 KB 上限
const maxSearchHits = 200
const maxListEntries = 500

// FSRead 读文件（支持 start_line / end_line）。
type FSRead struct{ Ws *workspace.Workspace }

func (t *FSRead) ID() string { return "builtin.fs.read" }
func (t *FSRead) Spec() Spec {
	return Spec{
		Name:        "fs_read",
		Description: "读取工作区内的文本文件。什么时候用：需要看文件内容时；什么时候别用：只想确认文件是否存在用 fs_list。支持 start_line / end_line（1 起，含）。单次 256KB，超了截断并提示。",
		Parameters:  schemaOf(map[string]any{"path": str("相对工作区根的路径"), "start_line": num("起始行（1 起，可选）"), "end_line": num("结束行（含，可选）")}, "path"),
		ParallelSafe: true, ReadOnly: true, Class: string(protocol.ClassCapability),
	}
}
func (t *FSRead) Execute(ctx context.Context, call Call) Result {
	rel, ok := argStr(call, "path")
	if !ok {
		return ErrorResult("INVALID_ARGS", "缺少 path 参数", "传 {\"path\":\"a.txt\"}")
	}
	abs, err := t.Ws.Resolve(rel)
	if err != nil {
		return ErrorResult("PATH_DENIED", err.Error(), "只能在 .agent 之外的路径？不，只能在工作区内，且不要用 ..")
	}
	fi, err := os.Stat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return ErrorResult("FILE_NOT_FOUND", "文件不存在: "+rel, "用 fs_list 看看目录里有什么")
		}
		return ErrorResult("TOOL_EXECUTION_FAILED", err.Error(), "")
	}
	if fi.IsDir() {
		return ErrorResult("IS_A_DIRECTORY", rel+" 是目录", "用 fs_list 列目录")
	}
	raw, err := os.ReadFile(abs)
	if err != nil {
		return ErrorResult("TOOL_EXECUTION_FAILED", err.Error(), "")
	}
	text := string(raw)
	// 行范围 + 字节上限
	lines := strings.Split(text, "\n")
	start := 1
	end := len(lines)
	if v, exists := argInt(call, "start_line"); exists && v > 0 {
		start = v
	}
	if v, exists := argInt(call, "end_line"); exists && v > 0 {
		end = v
	}
	if start < 1 {
		start = 1
	}
	if end > len(lines) {
		end = len(lines)
	}
	truncated := false
	if len(raw) > maxReadBytes {
		truncated = true
	}
	if start > len(lines) || end < start {
		return OKResult(fmt.Sprintf("[file %s 共 %d 行，请自行核对 start_line/end_line]\n", rel, len(lines)))
	}
	body := strings.Join(lines[start-1:end], "\n")
	if len(body) > maxReadBytes {
		body = body[:maxReadBytes]
		truncated = true
	}
	out := fmt.Sprintf("<tool_result source=\"fs_read\" path=\"%s\" lines=\"%d-%d\" truncated=\"%v\">\n%s\n</tool_result>",
		rel, start, end, truncated, body)
	if truncated {
		out += fmt.Sprintf("\n[已截断，完整内容见工作区文件 %s]", rel)
	}
	return OKResult(out)
}

// FSWrite 写文件（临时文件 + rename 原子落盘）。
type FSWrite struct {
	Ws   *workspace.Workspace
	Head string // 首行内容（可选，用于 diff 预览）
}

func (t *FSWrite) ID() string { return "builtin.fs.write" }
func (t *FSWrite) Spec() Spec {
	return Spec{
		Name:             "fs_write",
		Description:      "写文件（覆盖或新建）。什么时候用：需要落盘产物时；什么时候别用：只想读内容用 fs_read。原子落盘（先写临时文件再 rename）；覆盖已存在文件属不可逆动作，需审批。",
		Parameters:       schemaOf(map[string]any{"path": str("相对工作区根的路径"), "content": str("完整文件内容")}, "path", "content"),
		RequiresApproval: true, ParallelSafe: false, ReadOnly: false, Class: string(protocol.ClassCapability),
	}
}
func (t *FSWrite) Execute(ctx context.Context, call Call) Result {
	rel, ok := argStr(call, "path")
	if !ok {
		return ErrorResult("INVALID_ARGS", "缺少 path 参数", "")
	}
	content, ok := argStr(call, "content")
	if !ok {
		return ErrorResult("INVALID_ARGS", "缺少 content 参数", "")
	}
	abs, err := t.Ws.Resolve(rel)
	if err != nil {
		return ErrorResult("PATH_DENIED", err.Error(), "")
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return ErrorResult("TOOL_EXECUTION_FAILED", err.Error(), "")
	}
	tmp := abs + ".polo-tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return ErrorResult("TOOL_EXECUTION_FAILED", err.Error(), "")
	}
	if err := os.Rename(tmp, abs); err != nil {
		os.Remove(tmp)
		return ErrorResult("TOOL_EXECUTION_FAILED", err.Error(), "")
	}
	return OKResult(fmt.Sprintf("已写入 %s（%d 字节）", rel, len(content)))
}

// FSDelete 删除文件 / 空目录。
type FSDelete struct{ Ws *workspace.Workspace }

func (t *FSDelete) ID() string { return "builtin.fs.delete" }
func (t *FSDelete) Spec() Spec {
	return Spec{
		Name:             "fs_delete",
		Description:      "删除文件或空目录。什么时候用：用户明确要求删除时；什么时候别用：只是想清临时文件。这是不可逆动作，始终需要审批。",
		Parameters:       schemaOf(map[string]any{"path": str("相对工作区根的路径")}, "path"),
		RequiresApproval: true, ParallelSafe: false, ReadOnly: false, Class: string(protocol.ClassCapability),
	}
}
func (t *FSDelete) Execute(ctx context.Context, call Call) Result {
	rel, ok := argStr(call, "path")
	if !ok {
		return ErrorResult("INVALID_ARGS", "缺少 path 参数", "")
	}
	abs, err := t.Ws.Resolve(rel)
	if err != nil {
		return ErrorResult("PATH_DENIED", err.Error(), "")
	}
	fi, err := os.Stat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return ErrorResult("FILE_NOT_FOUND", "文件不存在: "+rel, "")
		}
		return ErrorResult("TOOL_EXECUTION_FAILED", err.Error(), "")
	}
	if fi.IsDir() {
		// 只删空目录
		entries, err := os.ReadDir(abs)
		if err != nil {
			return ErrorResult("TOOL_EXECUTION_FAILED", err.Error(), "")
		}
		if len(entries) > 0 {
			return ErrorResult("DIR_NOT_EMPTY", rel+" 不是空目录，拒绝递归删除", "先确认目录内容再决定")
		}
		if err := os.Remove(abs); err != nil {
			return ErrorResult("TOOL_EXECUTION_FAILED", err.Error(), "")
		}
		return OKResult("已删除空目录 " + rel)
	}
	if err := os.Remove(abs); err != nil {
		return ErrorResult("TOOL_EXECUTION_FAILED", err.Error(), "")
	}
	return OKResult("已删除 " + rel)
}

// FSList 列目录（隐藏 .agent/.git/node_modules）。
type FSList struct{ Ws *workspace.Workspace }

func (t *FSList) ID() string { return "builtin.fs.list" }
func (t *FSList) Spec() Spec {
	return Spec{
		Name:        "fs_list",
		Description: "列出目录内容（隐藏 .agent/、.git/、node_modules）。什么时候用：确认目录结构时；什么时候别用：找文件内容用 fs_search。",
		Parameters:  schemaOf(map[string]any{"path": str("相对路径，空=工作区根")}),
		ParallelSafe: true, ReadOnly: true, Class: string(protocol.ClassCapability),
	}
}
func (t *FSList) Execute(ctx context.Context, call Call) Result {
	rel, _ := argStr(call, "path")
	if rel == "" {
		rel = "."
	}
	abs, err := t.Ws.Resolve(rel)
	if err != nil {
		return ErrorResult("PATH_DENIED", err.Error(), "")
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		return ErrorResult("TOOL_EXECUTION_FAILED", err.Error(), "")
	}
	sb := strings.Builder{}
	n := 0
	hidden := 0
	for _, e := range entries {
		name := e.Name()
		if name == ".agent" || name == ".git" || name == "node_modules" {
			hidden++
			continue
		}
		if n >= maxListEntries {
			break
		}
		suffix := ""
		if e.IsDir() {
			suffix = "/"
		}
		sb.WriteString(name + suffix + "\n")
		n++
	}
	out := fmt.Sprintf("<tool_result source=\"fs_list\" path=\"%s\">\n%s</tool_result>", rel, sb.String())
	if hidden > 0 {
		out += fmt.Sprintf("\n[已隐藏 %d 个目录]", hidden)
	}
	return OKResult(out)
}

// FSSearch 正则搜内容。
type FSSearch struct{ Ws *workspace.Workspace }

func (t *FSSearch) ID() string { return "builtin.fs.search" }
func (t *FSSearch) Spec() Spec {
	return Spec{
		Name:        "fs_search",
		Description: "用正则搜工作区文件内容，返回 path:line: text（上限 200 条）。什么时候用：找某个符号/字符串在哪；什么时候别用：想读整个文件用 fs_read。会自动跳过 .agent/.git/node_modules 与二进制文件。",
		Parameters:  schemaOf(map[string]any{"pattern": str("正则表达式"), "glob": str("文件名过滤，如 *.go（可选）")}, "pattern"),
		ParallelSafe: true, ReadOnly: true, Class: string(protocol.ClassCapability),
	}
}
func (t *FSSearch) Execute(ctx context.Context, call Call) Result {
	pat, ok := argStr(call, "pattern")
	if !ok || pat == "" {
		return ErrorResult("INVALID_ARGS", "缺少 pattern 参数", "")
	}
	glob, _ := argStr(call, "glob")
	re, err := regexp.Compile(pat)
	if err != nil {
		return ErrorResult("INVALID_ARGS", "正则不合法: "+err.Error(), "")
	}
	hits := []string{}
	filepath.WalkDir(t.Ws.Root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		name := d.Name()
		if d.IsDir() {
			if name == ".agent" || name == ".git" || name == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if len(hits) >= maxSearchHits {
			return filepath.SkipAll
		}
		if glob != "" {
			if ok, _ := filepath.Match(glob, name); !ok {
				return nil
			}
		}
		raw, err := os.ReadFile(path)
		if err != nil || len(raw) == 0 || isBinary(raw) {
			return nil
		}
		rel := t.Ws.Rel(path)
		for i, line := range strings.Split(string(raw), "\n") {
			if re.MatchString(line) {
				hits = append(hits, fmt.Sprintf("%s:%d: %s", rel, i+1, strings.TrimSpace(truncate(line, 300))))
				if len(hits) >= maxSearchHits {
					return filepath.SkipAll
				}
			}
		}
		return nil
	})
	out := fmt.Sprintf("<tool_result source=\"fs_search\" pattern=\"%s\" count=\"%d\">\n%s\n</tool_result>", pat, len(hits), strings.Join(hits, "\n"))
	if len(hits) >= maxSearchHits {
		out += "\n[已达 200 条上限，请缩小范围]"
	}
	return OKResult(out)
}

func isBinary(b []byte) bool {
	n := len(b)
	if n > 512 {
		n = 512
	}
	for i := 0; i < n; i++ {
		if b[i] == 0 {
			return true
		}
	}
	return false
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}

// ---- 参数解析辅助 ----

func schemaOf(props map[string]any, required ...string) json.RawMessage {
	m := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		m["required"] = required
	}
	b, _ := json.Marshal(m)
	return b
}

func str(desc string) map[string]any  { return map[string]any{"type": "string", "description": desc} }
func num(desc string) map[string]any  { return map[string]any{"type": "integer", "description": desc} }
func boolean(desc string) map[string]any { return map[string]any{"type": "boolean", "description": desc} }
func strEnum(desc string, vals ...string) map[string]any {
	return map[string]any{"type": "string", "description": desc, "enum": vals}
}

func argStr(call Call, key string) (string, bool) {
	v, ok := call.Args[key]
	if !ok {
		return "", false
	}
	switch x := v.(type) {
	case string:
		return x, true
	case nil:
		return "", false
	default:
		return fmt.Sprintf("%v", x), true
	}
}

func argInt(call Call, key string) (int, bool) {
	v, ok := call.Args[key]
	if !ok {
		return 0, false
	}
	switch x := v.(type) {
	case float64:
		return int(x), true
	case int:
		return x, true
	case json.Number:
		i, err := x.Int64()
		return int(i), err == nil
	}
	return 0, false
}

func argBool(call Call, key string) (bool, bool) {
	v, ok := call.Args[key]
	if !ok {
		return false, false
	}
	if b, ok := v.(bool); ok {
		return b, true
	}
	return false, false
}

// argRaw 取任意参数并序列化成 JSON 字符串。
func argRaw(call Call, key string) (string, bool) {
	v, ok := call.Args[key]
	if !ok {
		return "", false
	}
	b, _ := json.Marshal(v)
	return string(b), true
}
