package skill

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 宽松解析：只要 --- 里能读到 name 和 description 就算过。
func TestParseLoose(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
		desc string
	}{
		{"标准", "---\nname: pdf-extract\ndescription: 从 PDF 提取文本\n---\n正文", "pdf-extract", "从 PDF 提取文本"},
		{"带引号", "---\nname: \"pdf-extract\"\ndescription: '描述'\n---\n正文", "pdf-extract", "描述"},
		{"大写名字也认", "---\nName: PDF_Extract\ndescription: x\n---\n正文", "PDF_Extract", "x"},
		{"中文名字也认", "---\nname: 表格提取\ndescription: 描述\n---\n正文", "表格提取", "描述"},
		{"冒号在 value 里", "---\nname: a\ndescription: 用法: 这样用\n---\n正文", "a", "用法: 这样用"},
		{"多余字段忽略", "---\nname: a\nversion: 1.2.3\ntags: [x, y]\ndescription: d\n---\n正文", "a", "d"},
		{"块标量 >", "---\nname: a\ndescription: >\n  第一行\n  第二行\n---\n正文", "a", "第一行 第二行"},
		{"块标量 |", "---\nname: a\ndescription: |\n  第一行\n  第二行\n---\n正文", "a", "第一行\n第二行"},
		{"... 作结束行", "---\nname: a\ndescription: d\n...\n正文", "a", "d"},
		{"BOM", "\ufeff---\nname: a\ndescription: d\n---\n正文", "a", "d"},
		{"CRLF", "---\r\nname: a\r\ndescription: d\r\n---\r\n正文", "a", "d"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m, body, err := Parse(c.raw)
			if err != nil {
				t.Fatalf("不该报错: %v", err)
			}
			if m.Name != c.want {
				t.Fatalf("name = %q, want %q", m.Name, c.want)
			}
			if m.Description != c.desc {
				t.Fatalf("description = %q, want %q", m.Description, c.desc)
			}
			if body == "" {
				t.Fatal("正文不该空")
			}
		})
	}
}

// 宽松 = 不再因为「格式不合规范」把 skill 判死。
func TestParseNoMoreStrictRules(t *testing.T) {
	// 以前：name 必须小写带连字符、description ≤200 字。现在都不管了。
	raw := "---\nname: My Skill 中文大写\ndescription: " + string(make([]byte, 0)) + "很长" + "很长很长" + "\n---\n正文"
	long := ""
	for i := 0; i < 400; i++ {
		long += "字"
	}
	raw = "---\nname: My Skill 中文大写\ndescription: " + long + "\n---\n正文"
	m, _, err := Parse(raw)
	if err != nil {
		t.Fatalf("旧的严格规则不该再生效: %v", err)
	}
	if m.Name != "My Skill 中文大写" {
		t.Fatalf("name = %q", m.Name)
	}
	if len([]rune(m.Description)) < 300 {
		t.Fatalf("description 被截断/拒绝了: %d 字", len([]rune(m.Description)))
	}
}

// 真的坏文件仍然要报错（没有 frontmatter / 没结束的 ---）。
func TestParseStillRejectsBroken(t *testing.T) {
	for _, raw := range []string{
		"没有 frontmatter 的正文",
		"---\nname: a\ndescription: d\n", // 没结束的 ---
		"---name: a\ndescription: d\n---\n",
	} {
		if _, _, err := Parse(raw); err == nil {
			t.Fatalf("应当报错: %q", raw[:20])
		}
	}
}

// 没写 name → 用目录名兜底（别因为一个字段让 skill 消失）。
func TestReadOneFallbackName(t *testing.T) {
	dir := t.TempDir()
	sk := filepath.Join(dir, "my-skill")
	if err := os.MkdirAll(sk, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(sk, "SKILL.md"), []byte("---\ndescription: 只有描述\n---\n正文"), 0o644)
	got, err := ReadOne(sk)
	if err != nil {
		t.Fatal(err)
	}
	if got.Meta.Name != "my-skill" {
		t.Fatalf("name = %q, want 目录名 my-skill", got.Meta.Name)
	}
}

// 真实世界里那种长描述（skill-creator 的 description 有 319 字）——旧规则会拒。
func TestParseRealLongDescription(t *testing.T) {
	desc := "Create new skills, modify and improve existing skills, and measure skill performance. " +
		"Use when users want to create a skill from scratch, edit, or optimize an existing skill, " +
		"run evals to test a skill, benchmark skill performance with variance analysis, " +
		"or optimize a skill's description for better triggering accuracy."
	raw := "---\nname: skill-creator\ndescription: " + desc + "\n---\n\n# Skill Creator\n\n正文若干。\n"
	m, body, err := Parse(raw)
	if err != nil {
		t.Fatalf("真实 SKILL.md 解析失败: %v", err)
	}
	if m.Name != "skill-creator" || m.Description != desc {
		t.Fatalf("字段不对: name=%q desc=%q", m.Name, m.Description)
	}
	if !strings.Contains(body, "# Skill Creator") {
		t.Fatalf("正文不对: %q", body)
	}
	t.Logf("name=%q desc=%d 字 body=%d 字", m.Name, len([]rune(m.Description)), len([]rune(body)))
}
