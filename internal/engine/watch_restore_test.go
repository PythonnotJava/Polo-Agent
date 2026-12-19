package engine

import (
	"testing"

	"polo-agent/internal/eventbus"
	"polo-agent/internal/llm"
	"polo-agent/internal/settings"
	"polo-agent/internal/store"
	"polo-agent/internal/watch"
	"polo-agent/internal/workspace"
)

// reopenEngine 在同一个工作区目录上再开一个引擎（模拟重启 / 切走再切回）。
// 必须关掉它的 store，否则 Windows 上 TempDir 删不掉。
func reopenEngine(t *testing.T, dir string) (*Engine, error) {
	t.Helper()
	ws, err := workspace.Open(dir)
	if err != nil {
		return nil, err
	}
	st, err := store.Open(ws.StatePath())
	if err != nil {
		return nil, err
	}
	bus := eventbus.New(st)
	e, err := New(Options{
		Workspace: ws, Store: st, Bus: bus,
		Provider: llm.NewFake(llm.Text("ok")...), Settings: settings.Default(),
	})
	if err != nil {
		st.Close()
		return nil, err
	}
	t.Cleanup(func() { _ = st.Close() })
	return e, nil
}

// watcher 是工作区级的：写进 .agent/config.json 后，重开引擎必须读回来。
// 否则「工作区级共享」只是句空话 —— 重启就丢。
func TestWatchersRestoredOnReopen(t *testing.T) {
	e, dir := newTestEngine(t, nil)

	if err := e.AddWatcher(watch.Watcher{
		ID: "w-keep", Type: "schedule", EveryMs: 60000, Sink: "notify", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if len(e.WatchManager().List()) != 1 {
		t.Fatalf("加完应该有 1 条监听")
	}
	e.Close()

	// 同一个工作区重开一个引擎（模拟重启 / 切走再切回）
	e2, err := reopenEngine(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer e2.Close()

	list := e2.WatchManager().List()
	if len(list) != 1 || list[0].ID != "w-keep" {
		t.Fatalf("重开后应该读回 1 条监听（w-keep），实际 %+v", list)
	}

	// 删掉后重开，不该再回来
	e2.RemoveWatcher("w-keep")
	e2.Close()
	e3, err := reopenEngine(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer e3.Close()
	if got := e3.WatchManager().List(); len(got) != 0 {
		t.Fatalf("删掉的监听不该复活，实际 %+v", got)
	}
}

// AddWatcher 必须先给 watcher 分配 id，否则落库的 watchers 行 id 是空串
// （watch.Manager.Add 按值收参，它内部的 id 传不回来）。
func TestAddWatcherAssignsID(t *testing.T) {
	e, _ := newTestEngine(t, nil)

	if err := e.AddWatcher(watch.Watcher{Type: "file", Path: "**/*", Sink: "notify", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	list := e.WatchManager().List()
	if len(list) != 1 || list[0].ID == "" {
		t.Fatalf("watcher 必须有 id，实际 %+v", list)
	}
	rows, err := e.st.ListWatchers()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID == "" || rows[0].ID != list[0].ID {
		t.Fatalf("落库的 watcher id 必须和内存里的一致，实际 %+v（内存 %s）", rows, list[0].ID)
	}
	// 移除后 DB 行也要跟着走（id 对得上才删得掉）
	e.RemoveWatcher(list[0].ID)
	if rows, _ = e.st.ListWatchers(); len(rows) != 0 {
		t.Fatalf("移除后 DB 不该还有 watcher 行，实际 %+v", rows)
	}
}
