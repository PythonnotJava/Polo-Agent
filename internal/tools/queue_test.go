package tools

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"testing/synctest"
)

func TestAccessConflict(t *testing.T) {
	root := t.TempDir()
	access := func(name, p string) Access {
		return ToolAccess(root, name, map[string]any{"path": p})
	}
	w := access("fs_write", "dir/a")
	for _, tt := range []struct {
		name string
		a, b Access
		want bool
	}{
		{"same file reads", access("fs_read", "dir/a"), access("fs_read", "dir/a"), false},
		{"absolute alias", w, access("fs_read", filepath.Join(root, "dir", "a")), true},
		{"relative alias", w, access("fs_delete", "dir/c/../a"), true},
		{"parent", w, access("fs_list", "dir"), true},
		{"root", w, access("fs_list", ""), true},
		{"distinct siblings", w, access("fs_write", "dir/a2"), false},
		{"different dir", w, access("fs_list", "dir2"), false},
		{"search before write", access("fs_search", ""), w, true},
		{"search before read", access("fs_search", ""), access("fs_read", "b"), false},
		{"unknown", w, access("custom_tool", "b"), true},
		{"shell", access("shell_exec", ""), access("fs_read", "a"), true},
		{"control", access("self_check", ""), access("fs_read", "a"), true},
		{"unsafe path", access("fs_write", "../a"), access("fs_read", "b"), true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.a.conflicts(tt.b) != tt.want || tt.b.conflicts(tt.a) != tt.want {
				t.Fatalf("conflicts(%+v,%+v) want %v", tt.a, tt.b, tt.want)
			}
		})
	}
}

func TestAccessSymlinkAlias(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "dir"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "dir"), filepath.Join(root, "alias")); err != nil {
		t.Skip(err)
	}
	a := ToolAccess(root, "fs_write", map[string]any{"path": "dir/new"})
	b := ToolAccess(root, "fs_read", map[string]any{"path": "alias/new"})
	if !a.conflicts(b) {
		t.Fatalf("missed alias: %+v %+v", a, b)
	}
}

func TestRunQueueRefillAndOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// R(a), W(a), R(a) must stay ordered; R(b), R(c) fill the other slot.
		a := Access{path: "a/"}
		calls := []Access{a, {path: "a/", write: true}, a, {path: "b/"}, {path: "c/"}, {}}
		gates := make([]chan struct{}, len(calls))
		started := make([]bool, len(calls))
		for i := range gates {
			gates[i] = make(chan struct{})
		}
		didFinish := make(chan string, 1)
		go func() {
			didFinish <- RunQueue(t.Context(), calls, 2, func(i int) string {
				started[i] = true
				<-gates[i]
				return "continue"
			})
		}()
		check := func(indices ...int) {
			t.Helper()
			synctest.Wait()
			want := make([]bool, len(calls))
			for _, i := range indices {
				want[i] = true
			}
			if !reflect.DeepEqual(started, want) {
				t.Fatalf("started %v, want %v", started, want)
			}
		}
		check(0, 3)
		close(gates[3])
		check(0, 3, 4)
		close(gates[0])
		check(0, 1, 3, 4)
		close(gates[1])
		check(0, 1, 2, 3, 4)
		close(gates[2])
		check(0, 1, 2, 3, 4)
		close(gates[4])
		check(0, 1, 2, 3, 4, 5)
		close(gates[5])
		if got := <-didFinish; got != "continue" {
			t.Fatal(got)
		}
	})
}

func TestRunQueueCancelStopsDispatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		started := make(chan int, 3)
		finished := make(chan string, 1)
		a := WorkspaceRead()
		go func() {
			finished <- RunQueue(ctx, []Access{a, a, a}, 2, func(i int) string {
				started <- i
				<-ctx.Done()
				return "continue"
			})
		}()
		synctest.Wait()
		cancel()
		if got := <-finished; got != "cancelled" || len(started) != 2 {
			t.Fatalf("outcome %s, started %d", got, len(started))
		}
	})
}
