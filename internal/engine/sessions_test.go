package engine

import (
	"encoding/json"
	"strings"
	"testing"

	"polo-agent/internal/protocol"
	"polo-agent/internal/store"
)

// 自动起名的规则（与 RemindAI V2.0 的 core/title.ts 对齐）。
func TestAutoTitle(t *testing.T) {
	cases := []struct{ in, want string }{
		{"帮我写一份会议通知", "写一份会议通知"},
		{"麻烦你帮我分析下这个表格", "分析下这个表格"},
		{"请帮我做一个柱状图", "做一个柱状图"},
		{"我想看一下销售数据", "看一下销售数据"},
		{"帮我做个销售同比表。顺便画个柱状图", "做个销售同比表"},
		{"/skill-cti 写一份请假条", "写一份请假条"},
		{"/archify-draw", "/archify-draw"},
		{"## 帮我看看 `config.ts` 这个文件", "看看 config.ts 这个文件"},
		{"总结 https://example.com/a/b 这一页", "总结 这一页"},
		{"", DefaultSessionTitle},
		{"   ", DefaultSessionTitle},
		{"帮我", DefaultSessionTitle},
		{"查杭州天气", "查杭州天气"},
	}
	for _, c := range cases {
		if got := AutoTitle(c.in, 18); got != c.want {
			t.Errorf("AutoTitle(%q) = %q，想要 %q", c.in, got, c.want)
		}
	}

	// 超长截断：18 个字符 + 省略号
	long := AutoTitle("把这份两万字的年度总结压缩成五百字以内的要点清单并列出来", 18)
	if n := len([]rune(long)); n > 19 {
		t.Errorf("截断后长度 %d 超了：%q", n, long)
	}
	if !strings.HasSuffix(long, "…") {
		t.Errorf("超长应该加省略号：%q", long)
	}
	// 中英混排不该切坏代理对 / 出乱码
	mixed := AutoTitle("请把 RemindAI 的这篇英文 README 翻译成中文并保持格式", 18)
	if mixed == "" || strings.ContainsRune(mixed, '\uFFFD') {
		t.Errorf("中英混排截断坏了：%q", mixed)
	}
}

// 第一句话进来就自动起名；之后的第二句话不再覆盖（标题已经有人管了）。
func TestSessionAutoTitleOnFirstMessage(t *testing.T) {
	e, _ := newTestEngine(t, nil)
	sid := "s-auto-1"
	e.EnsureSession(sid)
	e.SetCurrentSession(sid)

	e.SendMessage(sid, "帮我写一份会议通知")
	se, err := e.st.GetSession(sid)
	if err != nil || se == nil {
		t.Fatalf("会话没落库: %v", err)
	}
	if se.Title != "写一份会议通知" {
		t.Fatalf("第一句话后标题应为「写一份会议通知」，实际 %q", se.Title)
	}

	// 第二句话不能把标题顶掉
	e.SendMessage(sid, "再画个柱状图")
	se2, _ := e.st.GetSession(sid)
	if se2.Title != se.Title {
		t.Fatalf("第二句话不该改标题：%q → %q", se.Title, se2.Title)
	}
}

// 用户手改过的标题，不能被自动起名覆盖。
func TestSessionAutoTitleDoesNotOverrideManualRename(t *testing.T) {
	e, _ := newTestEngine(t, nil)
	sid := "s-auto-2"
	e.EnsureSession(sid)
	if err := e.RenameSession(sid, "我自己起的名字"); err != nil {
		t.Fatal(err)
	}
	e.SendMessage(sid, "帮我写一份会议通知")
	se, _ := e.st.GetSession(sid)
	if se.Title != "我自己起的名字" {
		t.Fatalf("手改的标题被覆盖了：%q", se.Title)
	}
}

// 标题没了信息量（「你好」）时不会把默认标题改成空/一坨垃圾。
func TestSessionAutoTitleKeepsDefaultOnNoise(t *testing.T) {
	e, _ := newTestEngine(t, nil)
	sid := "s-auto-3"
	e.EnsureSession(sid)
	e.SendMessage(sid, "嗯")
	se, _ := e.st.GetSession(sid)
	if se.Title != DefaultSessionTitle {
		t.Fatalf("没信息量的话不该改标题，实际 %q", se.Title)
	}
}

// 改名：落库 + 广播 session.updated；空标题回落默认值。
func TestRenameSession(t *testing.T) {
	e, _ := newTestEngine(t, nil)
	sid := "s-rename-1"
	e.EnsureSession(sid)

	if err := e.RenameSession(sid, "  新名字  "); err != nil {
		t.Fatal(err)
	}
	se, _ := e.st.GetSession(sid)
	if se.Title != "新名字" {
		t.Fatalf("改名没生效：%q", se.Title)
	}

	// 空标题 → 回落默认标题（不能让列表里出现空行）
	if err := e.RenameSession(sid, "   "); err != nil {
		t.Fatal(err)
	}
	se, _ = e.st.GetSession(sid)
	if se.Title != DefaultSessionTitle {
		t.Fatalf("空标题应回落默认值，实际 %q", se.Title)
	}

	// 事件里要带 sessionId + title（左侧列表靠它就地更新）
	evs := e.bus.Replay(sid, 0)
	found := false
	for _, ev := range evs {
		if ev.Type != protocol.EvSessionUpdated {
			continue
		}
		found = true
		var p map[string]any
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			t.Fatalf("载荷不是对象: %v", err)
		}
		if p["title"] != "新名字" && p["title"] != DefaultSessionTitle {
			t.Fatalf("事件标题不对: %v", p["title"])
		}
		if p["sessionId"] != sid {
			t.Fatalf("事件没带 sessionId: %v", p)
		}
	}
	if !found {
		t.Fatal("改名应该广播 session.updated")
	}

	// 空 sessionId 必须报错
	if err := e.RenameSession("", "x"); err == nil {
		t.Fatal("空 sessionId 应该报错")
	}
}

// 删除：会话连同消息 / Run / 事件一起清掉；别的会话不受影响。
func TestDeleteSessionCascades(t *testing.T) {
	e, _ := newTestEngine(t, nil)
	keep, drop := "s-keep", "s-drop"
	e.EnsureSession(keep)
	e.EnsureSession(drop)
	e.SetCurrentSession(drop)

	e.SendMessage(drop, "帮我写一份会议通知")
	e.SendMessage(keep, "查杭州天气")

	if rows, _ := e.st.ListMessages(drop); len(rows) == 0 {
		t.Fatal("删除前 drop 应该有消息")
	}
	if rows, _ := e.st.ListSessions(); len(rows) < 2 {
		t.Fatalf("删除前应该有 2 个会话，实际 %d", len(rows))
	}

	if err := e.DeleteSession(drop); err != nil {
		t.Fatal(err)
	}

	if se, _ := e.st.GetSession(drop); se != nil {
		t.Fatalf("会话行还在: %+v", se)
	}
	if rows, _ := e.st.ListMessages(drop); len(rows) != 0 {
		t.Fatalf("drop 的消息没清干净: %d", len(rows))
	}
	if rows, _ := e.st.ListEventsAfter(drop, 0, 100); len(rows) != 0 {
		t.Fatalf("drop 的事件没清干净: %d", len(rows))
	}
	if e.sessionOf(drop) != nil {
		t.Fatal("内存里的会话运行时没清掉")
	}

	// 另一个会话必须完好
	if se, _ := e.st.GetSession(keep); se == nil {
		t.Fatal("别的会话被误删了")
	}
	if rows, _ := e.st.ListMessages(keep); len(rows) == 0 {
		t.Fatal("别的会话的消息被误删了")
	}
	if e.SessionID() == drop {
		t.Fatalf("删掉当前会话后 currentSession 还指着它: %q", e.SessionID())
	}

	// 空 id 必须报错（不能默默删）
	if err := e.DeleteSession("  "); err == nil {
		t.Fatal("空 sessionId 应该报错")
	}
}

// 删除的会话不能靠 last_session 之类的东西复活：再 ListSessions 也没有它。
func TestDeleteSessionNotResurrected(t *testing.T) {
	e, _ := newTestEngine(t, nil)
	sid := "s-gone"
	e.EnsureSession(sid)
	if err := e.st.TouchSession(sid, "临时"); err != nil {
		t.Fatal(err)
	}
	if err := e.DeleteSession(sid); err != nil {
		t.Fatal(err)
	}
	rows, err := e.st.ListSessions()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.ID == sid {
			t.Fatalf("删掉的会话又出现了: %+v", r)
		}
	}
	if se, _ := e.st.GetSession(sid); se != nil {
		t.Fatalf("GetSession 还能取到已删的会话: %+v", se)
	}
	// 删一个不存在的也不能崩 / 不能报错（幂等）
	if err := e.DeleteSession("s-nonexistent"); err != nil {
		t.Fatalf("删不存在的会话不该报错: %v", err)
	}
}

// 多会话：A 的对话不能落到 B 的头上（对话轨 runID 是 "chat:<sid>"）。
func TestChatEventsStayInTheirSession(t *testing.T) {
	e, _ := newTestEngine(t, nil)
	a, b := "s-a", "s-b"
	e.EnsureSession(a)
	e.EnsureSession(b)
	e.SetCurrentSession(b)

	// 当前会话是 b，但事件该记到 a 上（runID 里带着 a 的 id）
	e.emit(protocol.LaneChat, "chat:"+a, protocol.EvMessageCompleted, map[string]any{"role": "assistant", "content": "hi"})
	rows, err := e.st.ListEventsAfter(a, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatal("对话轨事件没落到 a 上")
	}
	if rowsB, _ := e.st.ListEventsAfter(b, 0, 50); len(rowsB) != 0 {
		t.Fatalf("a 的事件漏到 b 上了: %d 条", len(rowsB))
	}
}

// 对话轨的最终回复必须落库，否则重启后历史里只剩用户的话。
func TestChatFinalReplyPersisted(t *testing.T) {
	e, _ := newTestEngine(t, nil)
	sid := "s-hist"
	e.EnsureSession(sid)
	rt := &runtimeImpl{e: e, role: protocol.RoleChat, runID: "chat:" + sid}
	rt.Emit(protocol.LaneChat, "chat:"+sid, protocol.EvMessageCompleted,
		map[string]any{"role": "assistant", "content": "这是回答", "final": true})

	rows, err := e.st.ListMessages(sid)
	if err != nil {
		t.Fatal(err)
	}
	hit := false
	for _, r := range rows {
		if r.Role == "assistant" && r.Content == "这是回答" {
			hit = true
		}
	}
	if !hit {
		t.Fatalf("对话轨最终回复没落库: %+v", rows)
	}
}

// 会话列表要按更新时间倒序（最新的在最上面）。
func TestListSessionsOrder(t *testing.T) {
	e, _ := newTestEngine(t, nil)
	for _, id := range []string{"s-1", "s-2", "s-3"} {
		e.EnsureSession(id)
	}
	if err := e.RenameSession("s-2", "第二个"); err != nil {
		t.Fatal(err)
	}
	rows, err := e.st.ListSessions()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("应该有 3 个会话，实际 %d", len(rows))
	}
	if rows[0].ID != "s-2" {
		t.Fatalf("最近改动的 s-2 应该排第一，实际 %s", rows[0].ID)
	}
}

// 新建会话的默认标题是「新会话」（后端常量与前端提示要对得上）。
func TestDefaultSessionTitle(t *testing.T) {
	if DefaultSessionTitle != "新会话" {
		t.Fatalf("默认标题变了: %q", DefaultSessionTitle)
	}
	if store.DefaultSessionTitle != DefaultSessionTitle {
		t.Fatal("engine 与 store 的默认标题不一致")
	}
	e, _ := newTestEngine(t, nil)
	e.EnsureSession("s-new")
	se, _ := e.st.GetSession("s-new")
	if se.Title != DefaultSessionTitle {
		t.Fatalf("新会话标题应为默认值，实际 %q", se.Title)
	}
}

// 老工作区补标题：标题是默认值、但有第一句用户消息的会话，打开时按那句话补一个标题。
// 已经手改过的标题不许被覆盖。
func TestBackfillSessionTitles(t *testing.T) {
	e, _ := newTestEngine(t, nil)

	// 模拟「做自动起名之前建的老会话」：直接落库，标题停在默认值
	old := "s-legacy-1"
	if _, err := e.st.EnsureSession(old, e.ws.ID); err != nil {
		t.Fatal(err)
	}
	_ = e.st.AddMessage(store.Message{
		ID: "m-legacy-1", SessionID: old, Lane: string(protocol.LaneChat),
		Role: "user", Content: "帮我写一份会议通知",
	})
	// 已经手改过的会话不能被覆盖
	named := "s-legacy-2"
	if _, err := e.st.EnsureSession(named, e.ws.ID); err != nil {
		t.Fatal(err)
	}
	_ = e.st.AddMessage(store.Message{
		ID: "m-legacy-2", SessionID: named, Lane: string(protocol.LaneChat),
		Role: "user", Content: "查杭州天气",
	})
	if err := e.st.RenameSession(named, "我自己起的"); err != nil {
		t.Fatal(err)
	}
	// 没有用户消息的会话不该被动（没内容可起名）
	empty := "s-legacy-3"
	if _, err := e.st.EnsureSession(empty, e.ws.ID); err != nil {
		t.Fatal(err)
	}

	n := e.BackfillSessionTitles()
	if n != 1 {
		t.Fatalf("应该补 1 个标题，实际 %d", n)
	}
	se, _ := e.st.GetSession(old)
	if se.Title != "写一份会议通知" {
		t.Fatalf("老会话标题没补上：%q", se.Title)
	}
	se2, _ := e.st.GetSession(named)
	if se2.Title != "我自己起的" {
		t.Fatalf("手改的标题被覆盖了：%q", se2.Title)
	}
	se3, _ := e.st.GetSession(empty)
	if se3.Title != DefaultSessionTitle {
		t.Fatalf("没消息的会话不该被改名：%q", se3.Title)
	}
	// 幂等：再跑一次不该有任何变化
	if n2 := e.BackfillSessionTitles(); n2 != 0 {
		t.Fatalf("第二次补标题应该 0 个，实际 %d", n2)
	}
}
