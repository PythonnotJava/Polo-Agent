package prefs

import (
	"strings"
	"testing"
)

// 条目化：Entries 把偏好拍平成一行行（设置页用）。
func TestEntriesFlatten(t *testing.T) {
	s := &Store{Path: t.TempDir() + "/prefs.json", p: Default()}
	s.p.Notes = []string{"回答用简体中文", "别用 emoji"}

	es := s.Entries()
	if len(es) != 2+len(s.p.Defaults)+2 {
		t.Fatalf("条目数 = %d, want %d", len(es), 2+len(s.p.Defaults)+2)
	}
	// 前两条固定是 policy
	if es[0].Key != "ask_policy" || es[1].Key != "objection_policy" {
		t.Fatalf("前两条应是 policy: %+v %+v", es[0], es[1])
	}
	// 有 note 条目、key 是 note.<i>
	notes := 0
	for _, e := range es {
		if e.Kind == "note" {
			notes++
			if !strings.HasPrefix(e.Key, "note.") {
				t.Fatalf("note 条目 key 应是 note.<i>: %q", e.Key)
			}
		}
	}
	if notes != 2 {
		t.Fatalf("note 条目数 = %d, want 2", notes)
	}
}

// 删除一条：三种 key 都要能删对。
func TestDeleteKinds(t *testing.T) {
	dir := t.TempDir()
	s, _ := Load(dir + "/p.json")
	if err := s.Set("defaults.language", "zh-CN"); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("note", "第一条"); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("note", "第二条"); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("ask_policy", "never"); err != nil {
		t.Fatal(err)
	}

	// 1) defaults.<k>
	if err := s.Delete("defaults.language"); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Get().Defaults["language"]; ok {
		t.Fatal("defaults.language 应删掉")
	}
	// 2) note.<i>：删第 1 条（0 基），剩第二条
	if err := s.Delete("note.0"); err != nil {
		t.Fatal(err)
	}
	if got := s.Get().Notes; len(got) != 1 || got[0] != "第二条" {
		t.Fatalf("删完 notes = %v, want [第二条]", got)
	}
	// 3) policy 删除 = 恢复 default
	if err := s.Delete("ask_policy"); err != nil {
		t.Fatal(err)
	}
	if got := s.Get().AskPolicy; got != "default" {
		t.Fatalf("ask_policy = %q, want default", got)
	}
	// 持久化：重新 Load 应看到一样的结果
	s2, err := Load(dir + "/p.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(s2.Get().Notes) != 1 || s2.Get().AskPolicy != "default" {
		t.Fatalf("没落盘: %+v", s2.Get())
	}
}

// 删不存在的条目要报错（不静默）。
func TestDeleteMissing(t *testing.T) {
	s := &Store{Path: t.TempDir() + "/p.json", p: Default()}
	for _, k := range []string{"defaults.不存在", "note.99", "note.-1", "乱写的", ""} {
		if err := s.Delete(k); err == nil {
			t.Fatalf("删 %q 应报错", k)
		}
	}
}

// 未知 key 写也要报错（以前静默塞进 defaults，极难排查）。
func TestSetUnknownKeyRejected(t *testing.T) {
	s := &Store{Path: t.TempDir() + "/p.json", p: Default()}
	err := s.Set("ask-policy", "never") // 连字符是错的
	if err == nil {
		t.Fatal("未知 key 应报错")
	}
	if !strings.Contains(err.Error(), "ask_policy") {
		t.Fatalf("错误信息里应提示可用键: %v", err)
	}
	if _, ok := s.Get().Defaults["ask-policy"]; ok {
		t.Fatal("不该写进 defaults")
	}
}

// 提示词段落里 notes 带序号（模型才能用 pref_delete 指到具体一条）。
func TestPromptSectionNumberedNotes(t *testing.T) {
	s := &Store{Path: t.TempDir() + "/p.json", p: Default()}
	s.Set("note", "用简体中文")
	s.Set("note", "别用 emoji")
	sec := s.PromptSection()
	if !strings.Contains(sec, "note(1): 用简体中文") || !strings.Contains(sec, "note(2): 别用 emoji") {
		t.Fatalf("notes 应带序号:\n%s", sec)
	}
	if !strings.Contains(sec, "ask_policy: default") {
		t.Fatalf("缺 ask_policy:\n%s", sec)
	}
}

// 清空：defaults + notes + policy 全恢复默认（不是只重置两个 policy）。
func TestClearResetsEverything(t *testing.T) {
	dir := t.TempDir()
	s, _ := Load(dir + "/p.json")
	s.Set("ask_policy", "never")
	s.Set("objection_policy", "never")
	s.Set("note", "一条备注")
	s.Set("defaults.foo", "bar")

	if err := s.Clear(); err != nil {
		t.Fatal(err)
	}
	p := s.Get()
	if p.AskPolicy != "default" || p.ObjectionPolicy != "default" {
		t.Fatalf("policy 没恢复: %+v", p)
	}
	if len(p.Notes) != 0 {
		t.Fatalf("notes 没清: %v", p.Notes)
	}
	if _, ok := p.Defaults["foo"]; ok {
		t.Fatalf("defaults.foo 没清: %v", p.Defaults)
	}
	if p.Defaults["language"] != "zh-CN" {
		t.Fatalf("defaults 应回到默认值集合: %v", p.Defaults)
	}
}

// 备注空字符串应被拒（避免写一堆空行）。
func TestEmptyNoteRejected(t *testing.T) {
	s := &Store{Path: t.TempDir() + "/p.json", p: Default()}
	if err := s.Set("note", "   "); err == nil {
		t.Fatal("空备注应报错")
	}
	if len(s.Get().Notes) != 0 {
		t.Fatalf("不该写进去: %v", s.Get().Notes)
	}
}
