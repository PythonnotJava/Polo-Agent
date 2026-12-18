package engine

import (
	"strings"
	"testing"

	"polo-agent/internal/agent"
	"polo-agent/internal/protocol"
	"polo-agent/internal/tools"
)

// 三个偏好工具都在注册表里，且都不过 self_check 门禁（控制类）。
func TestPrefToolsRegisteredAsControl(t *testing.T) {
	e, _ := newTestEngine(t, nil)
	for _, name := range []string{"pref_set", "pref_add", "pref_delete"} {
		spec, ok := e.reg.SpecOf(name)
		if !ok {
			t.Fatalf("%s 没注册", name)
		}
		if spec.Class != string(protocol.ClassControl) {
			t.Fatalf("%s 应是控制类，实际 %q", name, spec.Class)
		}
		if spec.ReadOnly {
			t.Fatalf("%s 会写文件，ReadOnly 不该是 true（以前 pref_set 就写错了）", name)
		}
		if spec.ParallelSafe {
			t.Fatalf("%s 不该并行安全", name)
		}
		if agent.IsCapabilityTool(name) {
			t.Fatalf("%s 不该受 self_check 门禁约束", name)
		}
		if !subToolAllowedFor(e, name) == false {
			// 子 Agent 用不了偏好工具（只读白名单里没有）—— 这是刻意的
			t.Fatalf("%s 不该在子 Agent 白名单里", name)
		}
	}
}

func subToolAllowedFor(e *Engine, name string) bool { return subToolAllowed(name, e) }

// pref_add：追加一条备注。
func TestPrefAddAppendsNote(t *testing.T) {
	e, _ := newTestEngine(t, nil)
	tool := &prefAddTool{e: e}
	res := tool.Execute(nil, tools.Call{
		ID: "c1", Name: "pref_add", Args: map[string]any{"text": "回答统一用简体中文"},
	})
	if !res.OK {
		t.Fatalf("pref_add 失败: %s", res.Content)
	}
	notes := e.prefs.Get().Notes
	if len(notes) != 1 || notes[0] != "回答统一用简体中文" {
		t.Fatalf("notes = %v", notes)
	}
	// 空文本要报错
	res2 := tool.Execute(nil, tools.Call{ID: "c2", Name: "pref_add", Args: map[string]any{"text": "  "}})
	if res2.OK {
		t.Fatal("空文本应报错")
	}
}

// pref_delete：删掉一条（note.<i> / defaults.<k> / policy 恢复 default）。
func TestPrefDeleteRemovesEntry(t *testing.T) {
	e, _ := newTestEngine(t, nil)
	add := &prefAddTool{e: e}
	add.Execute(nil, tools.Call{Args: map[string]any{"text": "第一条"}})
	add.Execute(nil, tools.Call{Args: map[string]any{"text": "第二条"}})
	set := &prefSetTool{e: e}
	set.Execute(nil, tools.Call{Args: map[string]any{"key": "ask_policy", "value": "never"}})

	del := &prefDeleteTool{e: e}
	res := del.Execute(nil, tools.Call{Args: map[string]any{"key": "note.0"}})
	if !res.OK {
		t.Fatalf("删 note.0 失败: %s", res.Content)
	}
	if got := e.prefs.Get().Notes; len(got) != 1 || got[0] != "第二条" {
		t.Fatalf("notes = %v, want [第二条]", got)
	}

	del.Execute(nil, tools.Call{Args: map[string]any{"key": "ask_policy"}})
	if e.prefs.Get().AskPolicy != "default" {
		t.Fatalf("ask_policy 应恢复 default，实际 %q", e.prefs.Get().AskPolicy)
	}

	// 删不存在的 → 报错 + 列可用键
	bad := del.Execute(nil, tools.Call{Args: map[string]any{"key": "note.99"}})
	if bad.OK || !strings.Contains(bad.Content, "TOOL_EXECUTION_FAILED") {
		t.Fatalf("删不存在的应报错: %s", bad.Content)
	}
}

// pref_set 未知 key：报错并给可用键提示（以前静默进 defaults）。
func TestPrefSetUnknownKeyFails(t *testing.T) {
	e, _ := newTestEngine(t, nil)
	tool := &prefSetTool{e: e}
	res := tool.Execute(nil, tools.Call{Args: map[string]any{"key": "ask-policy", "value": "never"}})
	if res.OK {
		t.Fatalf("未知 key 应报错: %s", res.Content)
	}
	if !strings.Contains(res.Content, "ask_policy") {
		t.Fatalf("应提示可用键: %s", res.Content)
	}
}

// 提示词里教了「主动记偏好」——把这条规则钉住，免得以后被删掉。
func TestPromptTeachesProactivePref(t *testing.T) {
	sp := agent.BuildSystemPrompt(agent.PromptEnv{
		WorkspaceRoot: "/w", WorkspaceID: "ws-1", PrefsSection: "", ToolList: "",
	})
	// 主轨道（BuildSystemPrompt）要教：三个工具 + 「不用等用户说记住」的主动指引
	for _, want := range []string{"pref_add", "pref_delete", "pref_set", "不用等他说"} {
		if !strings.Contains(sp, want) {
			t.Fatalf("系统提示缺 %q（主动记偏好的指引）", want)
		}
	}
}

// 偏好条目化：Entries 给 UI 用，字段齐全。
func TestPrefEntriesForUI(t *testing.T) {
	e, _ := newTestEngine(t, nil)
	e.SetPref("note", "别用 emoji")
	e.SetPref("defaults.language", "zh-CN")
	es := e.PrefEntries()
	if len(es) < 4 {
		t.Fatalf("条目太少: %d", len(es))
	}
	kinds := map[string]int{}
	for _, x := range es {
		kinds[x.Kind]++
		if x.Key == "" || x.Label == "" {
			t.Fatalf("条目缺 key/label: %+v", x)
		}
	}
	if kinds["policy"] != 2 || kinds["note"] < 1 || kinds["default"] < 1 {
		t.Fatalf("条目类型分布不对: %v", kinds)
	}
}

// ClearPrefs 真的全清（不是只重置两个 policy）。
func TestClearPrefsClearsAll(t *testing.T) {
	e, _ := newTestEngine(t, nil)
	e.SetPref("note", "一条备注")
	e.SetPref("defaults.foo", "bar")
	e.SetPref("ask_policy", "never")
	if err := e.ClearPrefs(); err != nil {
		t.Fatal(err)
	}
	p := e.prefs.Get()
	if p.AskPolicy != "default" || len(p.Notes) != 0 || p.Defaults["foo"] != nil {
		t.Fatalf("没清干净: %+v", p)
	}
}
