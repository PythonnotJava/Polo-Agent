package store

import "testing"

// 监听/观察是工作区级的：跨会话都能看到，单删一条，清空是全清。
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
	// 另一个会话触发的观察：工作区级共享，必须也能列出来
	if err := st.AddObservation(ObservationRow{ID: "o4", SessionID: "s2", WatcherID: "w-2"}); err != nil {
		t.Fatal(err)
	}

	rows, err := st.ListObservations(50)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 4 {
		t.Fatalf("工作区级应该看到全部 4 条观察（含别的会话的），实际 %d", len(rows))
	}

	if err := st.DeleteObservation("o1"); err != nil {
		t.Fatal(err)
	}
	rows, _ = st.ListObservations(50)
	if len(rows) != 3 {
		t.Fatalf("删掉一条后应该剩 3 条，实际 %d", len(rows))
	}

	n, err := st.ClearObservations()
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("清空应该删 3 条（不分会话），实际 %d", n)
	}
	rows, _ = st.ListObservations(50)
	if len(rows) != 0 {
		t.Fatalf("清空后应为空，实际 %d", len(rows))
	}
}
