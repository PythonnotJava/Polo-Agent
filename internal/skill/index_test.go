package skill

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 端到端：.agent/.skill 下的三张卡 → 索引长什么样（含解析失败那条）。
func TestBuildFromDottedDir(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "skill") // 调用方给的是 SkillDir()，名字无所谓
	mk := func(name, md string) {
		d := filepath.Join(dir, name)
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "SKILL.md"), []byte(md), 0o644)
	}
	mk("pdf-extract", "---\nname: pdf-extract\ndescription: 从 PDF 提取文本与表格\n---\n\n正文")
	mk("中文技能", "---\nname: 中文技能\ndescription: "+strings.Repeat("长", 400)+"\n---\n正文")
	mk("old-rule-fail", "---\nname: My_Skill\ndescription: 大写下划线\n---\n正文") // 旧规则会拒
	mk("broken-one", "这文件没有 frontmatter\n")

	idx := Build(dir)
	if len(idx.Entries) != 4 {
		t.Fatalf("条目数 = %d, want 4", len(idx.Entries))
	}
	if n := len(idx.Valid()); n != 3 {
		t.Fatalf("valid = %d, want 3（坏的那条应标 error 而不是消失）", n)
	}
	sec := idx.PromptSection()
	for _, want := range []string{"pdf-extract", "从 PDF 提取文本与表格", "中文技能", "My_Skill"} {
		if !strings.Contains(sec, want) {
			t.Fatalf("索引缺 %q:\n%s", want, sec)
		}
	}
	if !strings.Contains(sec, "broken-one") || !strings.Contains(sec, "解析失败") {
		t.Fatalf("解析失败的那条没报出来:\n%s", sec)
	}
	t.Logf("索引:\n%s", sec)
}
