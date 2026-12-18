package workspace

import (
	"os"
	"path/filepath"
	"testing"
)

// 新名字：.agent/.skill 与 .agent/.mcp（带点）。
func TestEnsureUsesDottedDirs(t *testing.T) {
	dir := t.TempDir()
	w, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{".skill", ".mcp"} {
		p := filepath.Join(w.AgentDir, sub)
		if fi, err := os.Stat(p); err != nil || !fi.IsDir() {
			t.Fatalf("缺目录 %s: %v", p, err)
		}
	}
	// 老的（无点）不该被创建
	for _, sub := range []string{"skill", "mcp"} {
		if _, err := os.Stat(filepath.Join(w.AgentDir, sub)); err == nil {
			t.Fatalf("不该创建老目录 %s", sub)
		}
	}
	if got := filepath.Base(w.SkillDir()); got != ".skill" {
		t.Fatalf("SkillDir = %q, want .skill", got)
	}
	if got := filepath.Base(w.MCPDir()); got != ".mcp" {
		t.Fatalf("MCPDir = %q, want .mcp", got)
	}
}

// 老工作区：.agent/skill → .agent/.skill，内容不丢。
func TestMigrateLegacySkillDir(t *testing.T) {
	dir := t.TempDir()
	agent := filepath.Join(dir, DirAgent)
	oldSkill := filepath.Join(agent, "skill", "pdf-extract")
	if err := os.MkdirAll(oldSkill, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(oldSkill, "SKILL.md"), []byte("---\nname: pdf-extract\n---\n正文"), 0o644)
	oldMCP := filepath.Join(agent, "mcp")
	os.MkdirAll(oldMCP, 0o755)
	os.WriteFile(filepath.Join(oldMCP, "weather.json"), []byte(`{"name":"weather"}`), 0o644)

	w, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	// 迁过去了
	if _, err := os.Stat(filepath.Join(w.SkillDir(), "pdf-extract", "SKILL.md")); err != nil {
		t.Fatalf("skill 没迁过来: %v", err)
	}
	if _, err := os.Stat(filepath.Join(w.MCPDir(), "weather.json")); err != nil {
		t.Fatalf("mcp 没迁过来: %v", err)
	}
	// 老的没了
	if _, err := os.Stat(filepath.Join(agent, "skill")); err == nil {
		t.Fatal("老 skill 目录还在")
	}
	if _, err := os.Stat(filepath.Join(agent, "mcp")); err == nil {
		t.Fatal("老 mcp 目录还在")
	}
}

// 两个都在：不覆盖新目录里的东西（也不因为老目录报错）。
func TestMigrateDoesNotClobber(t *testing.T) {
	dir := t.TempDir()
	agent := filepath.Join(dir, DirAgent)
	os.MkdirAll(filepath.Join(agent, "skill"), 0o755)
	os.MkdirAll(filepath.Join(agent, ".skill", "new-one"), 0o755)
	os.WriteFile(filepath.Join(agent, ".skill", "new-one", "SKILL.md"), []byte("new"), 0o644)
	os.WriteFile(filepath.Join(agent, "skill", "old.txt"), []byte("old"), 0o644)

	w, _ := Open(dir)
	// 新的还在、没被覆盖
	b, _ := os.ReadFile(filepath.Join(w.SkillDir(), "new-one", "SKILL.md"))
	if string(b) != "new" {
		t.Fatalf("新目录被破坏了: %q", b)
	}
	// 老的也没被删（用户自己决定怎么处理）
	if _, err := os.Stat(filepath.Join(agent, "skill", "old.txt")); err != nil {
		t.Fatalf("不该删老目录: %v", err)
	}
}

// 迁移是幂等的：再来一次不出错。
func TestMigrateIdempotent(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, DirAgent, "skill", "a"), 0o755)
	for i := 0; i < 3; i++ {
		if _, err := Open(dir); err != nil {
			t.Fatalf("第 %d 次 Open 失败: %v", i+1, err)
		}
	}
}
