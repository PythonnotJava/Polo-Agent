// Package skill 解析 SKILL.md、维护索引、导入与校验。
package skill

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"polo-agent/internal/workspace"
)

// 索引与导入的边界常量。
const (
	MaxIndexItems = 80
	MaxZipSize    = 200 * 1024 * 1024 // 压缩 200MB
	MaxUnzipSize  = 500 * 1024 * 1024 // 解压 500MB
)

// Meta 是 SKILL.md 的 frontmatter。
type Meta struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Version     string   `json:"version,omitempty"`
	WhenToUse   string   `json:"whenToUse,omitempty"`
	Tags        []string `json:"tags,omitempty"`
}

// Entry 是索引里的一条。
type Entry struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	WhenToUse   string `json:"whenToUse,omitempty"`
	BodyChars   int    `json:"bodyChars"`
	UpdatedAt   string `json:"updatedAt"`
	Valid       bool   `json:"valid"`
	Error       string `json:"error,omitempty"`
	Source      string `json:"source"` // workspace | zip | builtin
	Path        string `json:"path"`
}

// Skill 是一份已解析的 skill。
type Skill struct {
	Meta Meta
	Body string // 正文（不含 frontmatter）
	Dir  string
	Path string
}

// Parse 解析一个 SKILL.md 全文，返回 Meta 与正文。
//
// 只做一件事：从 `---` 包起来的 frontmatter 里读出 name 和 description
// （参考 RemindAI V2.0 的 parse_frontmatter：行式 key: value，宽松解析）。
// 不校验 name 的字符集、不限制 description 长度 —— 写了什么就认什么。
func Parse(raw string) (Meta, string, error) {
	var m Meta
	s := strings.TrimPrefix(raw, "\ufeff")
	// frontmatter 必须是最开头的一行 ---（前面允许空行 / 空白）
	trimmed := strings.TrimLeft(s, " \t\r\n")
	if !strings.HasPrefix(trimmed, "---") {
		return m, "", errors.New("缺少 frontmatter（文件必须以 --- 开头）")
	}
	body0 := trimmed[len("---"):]
	// 找结束行 ---（或 ...）
	lines := strings.Split(body0, "\n")
	endAt := -1
	for i, ln := range lines {
		t := strings.TrimSpace(ln)
		if i == 0 && t != "" {
			// 第一行 --- 后面还有内容（`---name: x` 这种写法）→ 不算合法 frontmatter 起始
			return m, "", errors.New("frontmatter 起始行 --- 后面不能有内容")
		}
		if t == "---" || t == "..." {
			endAt = i
			break
		}
	}
	if endAt < 0 {
		return m, "", errors.New("frontmatter 没有结束的 ---")
	}
	fm := strings.Join(lines[1:endAt], "\n")
	body := strings.TrimSpace(strings.Join(lines[endAt+1:], "\n"))

	// 行式解析：key: value。也认缩进的块标量（description: > / | 后面跟缩进行）。
	fmLines := strings.Split(strings.ReplaceAll(fm, "\r\n", "\n"), "\n")
	for i := 0; i < len(fmLines); i++ {
		line := fmLines[i]
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		colon := strings.Index(t, ":")
		if colon < 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(t[:colon]))
		val := strings.TrimSpace(t[colon+1:])
		// 块标量：`|` / `>` / `|-` / `>-` → 收拢后面缩进的行
		if val == "|" || val == ">" || val == "|-" || val == ">-" || val == "|+" || val == ">+" {
			var buf []string
			for i+1 < len(fmLines) {
				nxt := fmLines[i+1]
				if strings.TrimSpace(nxt) == "" {
					i++
					continue
				}
				if nxt == strings.TrimLeft(nxt, " \t") { // 不再缩进 → 块结束
					break
				}
				buf = append(buf, strings.TrimSpace(nxt))
				i++
			}
			sep := " "
			if strings.HasPrefix(val, "|") {
				sep = "\n"
			}
			val = strings.Join(buf, sep)
		}
		val = strings.Trim(val, `"'`)
		switch key {
		case "name":
			m.Name = val
		case "description":
			m.Description = val
		case "version":
			m.Version = val
		case "when_to_use", "when-to-use", "whentouse":
			m.WhenToUse = val
		case "tags":
			v := strings.Trim(val, "[]")
			for _, tg := range strings.Split(v, ",") {
				if tg = strings.Trim(strings.TrimSpace(tg), `"'`); tg != "" {
					m.Tags = append(m.Tags, tg)
				}
			}
		}
	}
	return m, body, nil
}

// ReadOne 读一个 skill 目录。
func ReadOne(dir string) (*Skill, error) {
	p := filepath.Join(dir, workspace.SkillFile)
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	meta, body, err := Parse(string(raw))
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(meta.Name) == "" {
		// 没写 name（或写空了）：用目录名兜底，别让一条 skill 因为一个字段就废掉
		meta.Name = filepath.Base(dir)
	}
	return &Skill{Meta: meta, Body: body, Dir: dir, Path: p}, nil
}

// Index 是 skill 索引（扫描 .agent/.skill 下所有子目录）。
type Index struct {
	Entries []Entry
}

// Build 扫描 skillDir 构建索引。缺失或解析失败 → 标 error，不静默跳过。
func Build(skillDir string) *Index {
	idx := &Index{}
	entries, err := os.ReadDir(skillDir)
	if err != nil {
		return idx
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(skillDir, e.Name())
		sk, err := ReadOne(dir)
		fi, _ := os.Stat(filepath.Join(dir, workspace.SkillFile))
		updated := ""
		if fi != nil {
			updated = fi.ModTime().UTC().Format(time.RFC3339)
		}
		if err != nil {
			idx.Entries = append(idx.Entries, Entry{
				Name: e.Name(), Valid: false, Error: err.Error(),
				Path: dir, Source: sourceOf(dir), UpdatedAt: updated,
			})
			continue
		}
		idx.Entries = append(idx.Entries, Entry{
			Name: sk.Meta.Name, Description: sk.Meta.Description, WhenToUse: sk.Meta.WhenToUse,
			BodyChars: len([]rune(sk.Body)), Valid: true, Path: dir,
			Source: sourceOf(dir), UpdatedAt: updated,
		})
	}
	sort.Slice(idx.Entries, func(i, j int) bool { return idx.Entries[i].Name < idx.Entries[j].Name })
	return idx
}

// sourceOf 读取目录里的 .source 标记（导入时写入）。
func sourceOf(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, ".source"))
	if err != nil {
		return "workspace"
	}
	s := strings.TrimSpace(string(b))
	if s == "" {
		return "workspace"
	}
	return s
}

// Valid 返回合法的条目。
func (i *Index) Valid() []Entry {
	out := []Entry{}
	for _, e := range i.Entries {
		if e.Valid {
			out = append(out, e)
		}
	}
	return out
}

// Find 按 name 找条目。
func (i *Index) Find(name string) (Entry, bool) {
	for _, e := range i.Entries {
		if e.Name == name {
			return e, true
		}
	}
	return Entry{}, false
}

// PromptSection 生成系统提示里的 skill 索引段（≤60 字/条，最多 80 条）。
func (i *Index) PromptSection() string {
	var sb strings.Builder
	sb.WriteString("## SKILL 索引（已预置；命中后用 skill_read 读正文，不要翻目录）\n")
	valid := i.Valid()
	if len(valid) == 0 {
		sb.WriteString("（当前工作区没有可用的 skill）\n")
		if len(i.Entries) > 0 {
			sb.WriteString("注意：以下条目解析失败：\n")
			for _, e := range i.Entries {
				sb.WriteString(fmt.Sprintf("- %s（错误：%s）\n", e.Name, e.Error))
			}
		}
		return sb.String()
	}
	n := len(valid)
	if n > MaxIndexItems {
		n = MaxIndexItems
	}
	for _, e := range valid[:n] {
		desc := e.Description
		if len([]rune(desc)) > 60 {
			desc = string([]rune(desc)[:60]) + "…"
		}
		extra := ""
		if e.WhenToUse != "" {
			extra = "（何时用：" + truncateRunes(e.WhenToUse, 30) + "）"
		}
		sb.WriteString(fmt.Sprintf("- %s：%s%s [source=%s]\n", e.Name, desc, extra, e.Source))
	}
	if len(valid) > MaxIndexItems {
		sb.WriteString(fmt.Sprintf("（还有 %d 条未列出）\n", len(valid)-MaxIndexItems))
	}
	if len(i.Entries) > len(valid) {
		sb.WriteString("注意：以下条目解析失败（不静默跳过）：\n")
		for _, e := range i.Entries {
			if !e.Valid {
				sb.WriteString(fmt.Sprintf("- %s（错误：%s）\n", e.Name, e.Error))
			}
		}
	}
	return sb.String()
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// ImportResult 是导入结果。
type ImportResult struct {
	Name      string `json:"name"`
	Action    string `json:"action"` // imported | overwritten | renamed | skipped
	Message   string `json:"message"`
	BodyChars int    `json:"bodyChars"`
}

// Conflict 表示重名冲突（让用户选：覆盖/跳过/重命名）。
type Conflict struct {
	Name string
	Path string
}

// ImportDir 导入一个目录（folder 方式）。onConflict 决定重名时怎么办。
func ImportDir(skillDir, srcDir, source, onConflict string) (*ImportResult, error) {
	sk, err := ReadOne(srcDir)
	if err != nil {
		return nil, fmt.Errorf("校验失败: %w", err)
	}
	target := filepath.Join(skillDir, sk.Meta.Name)
	if _, err := os.Stat(target); err == nil {
		switch onConflict {
		case "skip":
			return &ImportResult{Name: sk.Meta.Name, Action: "skipped", Message: "同名 skill 已存在，跳过"}, nil
		case "rename":
			for i := 2; ; i++ {
				alt := fmt.Sprintf("%s-%d", sk.Meta.Name, i)
				t := filepath.Join(skillDir, alt)
				if _, err := os.Stat(t); os.IsNotExist(err) {
					target = t
					sk.Meta.Name = alt
					break
				}
			}
			fallthrough
		case "overwrite", "":
			if onConflict != "rename" {
				if err := os.RemoveAll(target); err != nil {
					return nil, err
				}
			}
		default:
			return nil, fmt.Errorf("未知的重名策略: %s", onConflict)
		}
	}
	if err := copyTree(srcDir, target); err != nil {
		return nil, err
	}
	_ = os.WriteFile(filepath.Join(target, ".source"), []byte(source), 0o644)
	action := "imported"
	if onConflict == "overwrite" {
		action = "overwritten"
	}
	if onConflict == "rename" {
		action = "renamed"
	}
	return &ImportResult{Name: sk.Meta.Name, Action: action, Message: "已导入", BodyChars: len([]rune(sk.Body))}, nil
}

// ImportZip 从 zip 导入。安全：拒绝含 .. 的条目；大小上限；不允许符号链接逃逸。
func ImportZip(skillDir, zipPath, onConflict string) (*ImportResult, error) {
	fi, err := os.Stat(zipPath)
	if err != nil {
		return nil, err
	}
	if fi.Size() > MaxZipSize {
		return nil, fmt.Errorf("zip 超过 %d MB 上限", MaxZipSize/1024/1024)
	}
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, fmt.Errorf("不是合法的 zip: %w", err)
	}
	defer zr.Close()

	// 安全检查
	var total int64
	for _, f := range zr.File {
		if strings.Contains(f.Name, "..") {
			return nil, fmt.Errorf("zip 含非法条目（..）：%s", f.Name)
		}
		if strings.HasPrefix(f.Name, "/") || filepath.IsAbs(f.Name) {
			return nil, fmt.Errorf("zip 含绝对路径条目：%s", f.Name)
		}
		if f.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("zip 含符号链接，拒绝导入：%s", f.Name)
		}
		if strings.Contains(strings.ReplaceAll(f.Name, "\\", "/"), "/../") {
			return nil, fmt.Errorf("zip 含非法条目：%s", f.Name)
		}
		total += int64(f.UncompressedSize64)
		if total > MaxUnzipSize {
			return nil, fmt.Errorf("解压后超过 %d MB 上限", MaxUnzipSize/1024/1024)
		}
	}

	// 找 SKILL.md（可能在根，也可能在唯一的一级子目录里）
	rootPrefix := findSkillPrefix(zr)
	if rootPrefix == "" {
		return nil, errors.New("zip 里没有找到 SKILL.md")
	}
	tmp, err := os.MkdirTemp("", "polo-skill-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)

	for _, f := range zr.File {
		name := strings.ReplaceAll(f.Name, "\\", "/")
		if rootPrefix != "" {
			if !strings.HasPrefix(name, rootPrefix) {
				continue
			}
			name = strings.TrimPrefix(name, rootPrefix)
		}
		name = strings.TrimPrefix(name, "/")
		if name == "" {
			continue
		}
		dest := filepath.Join(tmp, filepath.FromSlash(name))
		if !strings.HasPrefix(filepath.Clean(dest), filepath.Clean(tmp)) {
			return nil, fmt.Errorf("zip 条目逃逸：%s", f.Name)
		}
		if f.FileInfo().IsDir() {
			_ = os.MkdirAll(dest, 0o755)
			continue
		}
		_ = os.MkdirAll(filepath.Dir(dest), 0o755)
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		// 二次大小校验（防 zip bomb）
		limit := io.LimitReader(rc, MaxUnzipSize)
		data, err := io.ReadAll(limit)
		rc.Close()
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(dest, data, 0o644); err != nil {
			return nil, err
		}
	}
	return ImportDir(skillDir, tmp, "zip", onConflict)
}

func findSkillPrefix(zr *zip.ReadCloser) string {
	for _, f := range zr.File {
		n := strings.ReplaceAll(f.Name, "\\", "/")
		if n == workspace.SkillFile {
			return ""
		}
		if strings.HasSuffix(n, "/"+workspace.SkillFile) {
			i := strings.LastIndex(n, "/"+workspace.SkillFile)
			return n[:i+1]
		}
	}
	return ""
}

func copyTree(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == ".source" {
			return nil
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil // 不复制符号链接
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
}

// ToJSON 把索引序列化成 JSON（UI 用）。
func (i *Index) ToJSON() string {
	b, _ := json.Marshal(i.Entries)
	return string(b)
}
