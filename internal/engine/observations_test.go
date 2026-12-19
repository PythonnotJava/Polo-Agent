package engine

import (
	"testing"

	"polo-agent/internal/watch"
)

// 监听触发 → 观察落库 + 事件带 id；观察能被删除、能清空。
func TestObservationFireAndDelete(t *testing.T) {
	e, _ := newTestEngine(t, nil)
	if e.watch == nil || e.watch.OnFire == nil {
		t.Fatal("wireWatch 没装上 OnFire")
	}
	sid := e.SessionID()

	fire := watch.Fire{
		WatcherID: "w-1",
		Sink:      "notify",
		Observation: watch.Observation{
			WatcherID: "w-1", Type: "file", Sink: "notify",
			Summary: "w-1 触发：2 个事件", Events: 2,
			Paths: []string{"a.go", "b.go"},
		},
	}
	e.watch.OnFire(fire)
	e.watch.OnFire(fire) // 第二条

	obs := e.Observations(sid, 50)
	if len(obs) != 2 {
		t.Fatalf("应该有 2 条观察，实际 %d", len(obs))
	}
	id, _ := obs[0]["id"].(string)
	if id == "" {
		t.Fatalf("观察必须带 id（前端靠它删）：%v", obs[0])
	}

	// 单条删
	if err := e.DeleteObservation(id); err != nil {
		t.Fatal(err)
	}
	if got := e.Observations(sid, 50); len(got) != 1 {
		t.Fatalf("删一条后应该剩 1 条，实际 %d", len(got))
	}

	// 清空
	n, err := e.ClearObservations(sid)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("清空应该删 1 条，实际 %d", n)
	}
	if got := e.Observations(sid, 50); len(got) != 0 {
		t.Fatalf("清空后应该为 0，实际 %d", len(got))
	}

	// 空 id 必须报错（不能默默删或崩）
	if err := e.DeleteObservation("  "); err == nil {
		t.Fatal("空 id 应该报错")
	}
}
