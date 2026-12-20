package app

import (
	"strings"
	"testing"
	"time"

	"polo-agent/internal/store"
)

// openTestApp 打开一个临时工作区（走真实 App 路径：workspace.Open + store + engine）。
func openTestApp(t *testing.T, dir string) *App {
	t.Helper()
	t.Setenv("POLO_CONFIG_DIR", t.TempDir())
	a := New()
	if _, err := a.OpenWorkspace(dir); err != nil {
		t.Fatalf("OpenWorkspace: %v", err)
	}
	t.Cleanup(a.Shutdown)
	return a
}

// 新建会话：列表里能查到、标题是默认值、session.created 事件带上它。
func TestCreateSessionAppearsInList(t *testing.T) {
	a := openTestApp(t, t.TempDir())

	id, err := a.CreateSession()
	if err != nil {
		t.Fatal(err)
	}
	list, err := a.ListSessions()
	if err != nil {
		t.Fatal(err)
	}
	var hit bool
	for _, s := range list {
		if s.ID == id {
			hit = true
			if s.Title != "新会话" {
				t.Fatalf("新会话标题应为「新会话」，实际 %q", s.Title)
			}
		}
	}
	if !hit {
		t.Fatalf("新建的会话不在列表里: %+v", list)
	}
	if a.GetStatus().SessionID != id {
		t.Fatalf("新建后应成为当前会话: %q vs %q", a.GetStatus().SessionID, id)
	}
}

// 切换会话：当前会话跟着换，last_session 也写下去（重启能回来）。
func TestSwitchSession(t *testing.T) {
	a := openTestApp(t, t.TempDir())
	id1, _ := a.CreateSession()
	id2, _ := a.CreateSession()

	if err := a.SwitchSession(id1); err != nil {
		t.Fatal(err)
	}
	if a.GetStatus().SessionID != id1 {
		t.Fatalf("切会话没生效: %q", a.GetStatus().SessionID)
	}
	if last, ok, _ := a.Store().GetKV("last_session"); !ok || last != id1 {
		t.Fatalf("last_session 没更新: %q", last)
	}
	if err := a.SwitchSession("  "); err == nil {
		t.Fatal("空 sessionId 应该报错")
	}
	_ = id2
}

// 重命名 / 删除会话要能从 App 层直接调（UI 走的就是这两个绑定方法）。
func TestRenameAndDeleteSession(t *testing.T) {
	a := openTestApp(t, t.TempDir())
	id, _ := a.CreateSession()

	if err := a.RenameSession(id, "我的会话"); err != nil {
		t.Fatal(err)
	}
	list, _ := a.ListSessions()
	for _, s := range list {
		if s.ID == id && s.Title != "我的会话" {
			t.Fatalf("改名没生效: %q", s.Title)
		}
	}

	if err := a.DeleteSession(id); err != nil {
		t.Fatal(err)
	}
	list, _ = a.ListSessions()
	for _, s := range list {
		if s.ID == id {
			t.Fatalf("删掉的会话还在列表里: %+v", s)
		}
	}
	// 删的是当前会话 → 界面上必须还有一个可用会话（不能留空 sessionId）
	if a.GetStatus().SessionID == "" {
		t.Fatal("删掉当前会话后 sessionId 变成空了（UI 就发不了消息了）")
	}
}

// 重启恢复：关掉再开同一个工作区，上一次的会话和它的对话都要回来。
func TestReopenRestoresSessionAndHistory(t *testing.T) {
	dir := t.TempDir()
	a := openTestApp(t, dir)
	id, _ := a.CreateSession()
	if err := a.RenameSession(id, "上次那个会话"); err != nil {
		t.Fatal(err)
	}
	// 走 headless 的发送路径：用户消息 + 一条助手回复都要落库
	if err := a.SendMessage(id, "帮我写一份会议通知"); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	// 发送是异步的：等引擎把这一轮跑完，且助手回复也落库了
	var msgs []store.Message
	for i := 0; i < 400; i++ {
		rows, err := a.Store().ListMessages(id)
		if err != nil {
			t.Fatal(err)
		}
		assistant := 0
		user := 0
		for _, m := range rows {
			switch m.Role {
			case "user":
				user++
			case "assistant":
				assistant++
			}
		}
		if user > 0 && assistant > 0 {
			msgs = rows
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if len(msgs) == 0 {
		t.Fatal("对话没落库（用户消息或助手回复缺一条）")
	}

	// 重开（模拟重启应用）
	a2 := openTestApp(t, dir)
	if got := a2.GetStatus().SessionID; got != id {
		t.Fatalf("重开应该回到上次的会话 %q，实际 %q", id, got)
	}
	if _, err := a2.History(""); err != nil {
		t.Fatal(err)
	}
	rows2, err := a2.Store().ListMessages(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows2) < len(msgs) {
		t.Fatalf("重开后历史短了：%d → %d", len(msgs), len(rows2))
	}
	if len(rows2) == 0 {
		t.Fatal("重开后历史空了（「上次的对话看不见了」那个 bug）")
	}
	list, _ := a2.ListSessions()
	if len(list) == 0 || list[0].ID != id || list[0].Title != "上次那个会话" {
		t.Fatalf("重开后最近动过的会话应排第一且标题还在: %+v", list)
	}
}

// 换工作区后不能还拿着上一个工作区的会话 id（否则新工作区打开就是别的会话的对话）。
func TestOpenWorkspaceUsesItsOwnSession(t *testing.T) {
	a := openTestApp(t, t.TempDir())
	first := a.GetStatus().SessionID
	if first == "" {
		t.Fatal("打开后应该有会话")
	}

	// 另开一个全新工作区
	if _, err := a.OpenWorkspace(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	second := a.GetStatus().SessionID
	if second == "" {
		t.Fatal("新工作区应该有自己的会话")
	}
	if second == first {
		t.Fatalf("换工作区后还拿着上一个工作区的会话 id: %q", second)
	}
	// 它自己那个会话必须真的存在（不然历史拉不出来）
	ok := false
	list, _ := a.ListSessions()
	for _, s := range list {
		if s.ID == second {
			ok = true
		}
	}
	if !ok {
		t.Fatalf("新工作区的会话不在它自己的库里: %q（列表 %+v）", second, list)
	}
}

// 会话 id 里不能塞奇怪的东西进来（老 KV / 手输）。
func TestSwitchSessionRejectsNothingButAcceptsReal(t *testing.T) {
	a := openTestApp(t, t.TempDir())
	if err := a.SwitchSession("s-不存在"); err != nil {
		t.Fatalf("切到未知会话不应该误报错: %v", err)
	}
	if a.GetStatus().SessionID != "s-不存在" {
		t.Fatal("未知会话应该被建出来当当前会话")
	}
	list, _ := a.ListSessions()
	found := false
	for _, s := range list {
		if s.ID == "s-不存在" {
			found = true
			if strings.TrimSpace(s.Title) == "" {
				t.Fatal("会话标题不能是空串（列表里会出现空行）")
			}
		}
	}
	if !found {
		t.Fatal("切到未知会话后它应该被建出来")
	}
}
