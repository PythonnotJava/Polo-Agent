package store

import "testing"

// 监听轨的观察记录：能存、能按会话列、能单删、能清空。
func TestObservationsCRUD(t *testing.T) {
	st, err := Open(t.TempDir() + "/t.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	for _, id := range []string{"o1", "o2", "o3"} {
		if err := st.AddObservation(ObservationRow{
			ID: id, SessionID: "s1", WatcherID: "w-1", Type: "file",
			Summary: "改了 1 个文件", Events: 1, PathsJSON: `["a.go"]`, Sink: "notify",
		}); err != nil {
			t.Fatalf("AddObservation %s: %v", id, err)
		}
	}
	// 另一个会话的记录，不应混进 s1 的列表
	if err := st.AddObservation(ObservationRow{ID: "o4", SessionID: "s2", WatcherID: "w-2"}); err != nil {
		t.Fatal(err)
	}

	rows, err := st.ListObservations("s1", 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("s1 应该有 3 条观察，实际 %d", len(rows))
	}

	if err := st.DeleteObservation("o1"); err != nil {
		t.Fatal(err)
	}
	rows, _ = st.ListObservations("s1", 50)
	if len(rows) != 2 {
		t.Fatalf("删掉一条后应该剩 2 条，实际 %d", len(rows))
	}

	n, err := st.ClearObservations("s1")
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("清空应该删 2 条，实际 %d", n)
	}
	rows, _ = st.ListObservations("s1", 50)
	if len(rows) != 0 {
		t.Fatalf("清空后 s1 应为空，实际 %d", len(rows))
	}
	// s2 的记录不受影响
	rows2, _ := st.ListObservations("s2", 50)
	if len(rows2) != 1 {
		t.Fatalf("清空 s1 不该动 s2，s2 实际 %d 条", len(rows2))
	}
}
