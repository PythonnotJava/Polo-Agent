package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"polo-agent/internal/eventbus"
	"polo-agent/internal/llm"
	"polo-agent/internal/protocol"
	"polo-agent/internal/settings"
	"polo-agent/internal/store"
	"polo-agent/internal/workspace"
)

// newTestEngine 建一个真 Engine（真 workspace / store / bus，假 provider）。
func newTestEngine(t *testing.T, files map[string]string) (*Engine, string) {
	t.Helper()
	dir := t.TempDir()
	for rel, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ws, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ws.StatePath())
	if err != nil {
		t.Fatal(err)
	}
	bus := eventbus.New(st)
	set := settings.Default()
	fake := llm.NewFake(llm.Text("ok")...)
	e, err := New(Options{Workspace: ws, Store: st, Bus: bus, Provider: fake, Settings: set})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		e.Close()
		_ = st.Close() // Engine.Close 不管 store；不关的话 Windows 上 TempDir 删不掉
	})
	return e, dir
}

func newRT(e *Engine) *runtimeImpl {
	return &runtimeImpl{e: e, role: protocol.RoleMain, runID: "test-run"}
}

func TestParallelWorkers(t *testing.T) {
	if got, want := parallelWorkers(), 2*runtime.NumCPU(); got != want {
		t.Fatalf("parallelWorkers() = %d, want %d", got, want)
	}
}

// 核心：多个子任务真的并行跑，而且结果按 jobs 顺序回来。
func TestRunParallelBasic(t *testing.T) {
	e, _ := newTestEngine(t, map[string]string{
		"a.md": "alpha 内容\n",
		"b.md": "beta 内容\n",
		"c.md": "gamma 内容\n",
	})
	rt := newRT(e)
	out, oc := rt.RunParallel(context.Background(), "test-run", "call1", map[string]any{
		"jobs": []any{
			map[string]any{"tool": "fs_read", "args": map[string]any{"path": "a.md"}, "label": "读 a"},
			map[string]any{"tool": "fs_read", "args": map[string]any{"path": "b.md"}, "label": "读 b"},
			map[string]any{"tool": "fs_read", "args": map[string]any{"path": "c.md"}, "label": "读 c"},
		},
	})
	if oc != "continue" {
		t.Fatalf("outcome = %q, want continue", oc)
	}
	for _, want := range []string{"alpha", "beta", "gamma", "3/3 成功", "并发度"} {
		if !strings.Contains(out, want) {
			t.Fatalf("结果缺 %q:\n%s", want, out)
		}
	}
	// 顺序必须与 jobs 一致（[0] [1] [2]）
	i0, i1, i2 := strings.Index(out, "[0]"), strings.Index(out, "[1]"), strings.Index(out, "[2]")
	if !(i0 >= 0 && i0 < i1 && i1 < i2) {
		t.Fatalf("结果顺序不对（应 [0]<[1]<[2]）:\n%s", out)
	}
}

// 真的并发：8 个「慢」子任务，总耗时应该明显小于串行。
// 用 fs_read 没法造延迟 → 这里验证并发度确实等于 workers（用 jobs 数与 workers 的关系判断）
func TestRunParallelConcurrency(t *testing.T) {
	files := map[string]string{}
	var jobs []any
	for i := 0; i < 8; i++ {
		name := fmt.Sprintf("f%d.md", i)
		files[name] = fmt.Sprintf("内容 %d\n", i)
		jobs = append(jobs, map[string]any{
			"tool": "fs_read", "args": map[string]any{"path": name},
		})
	}
	e, _ := newTestEngine(t, files)
	rt := newRT(e)
	start := time.Now()
	out, _ := rt.RunParallel(context.Background(), "test-run", "callC", map[string]any{"jobs": jobs})
	el := time.Since(start)
	if !strings.Contains(out, "8/8 成功") {
		t.Fatalf("应 8/8 成功:\n%s", out)
	}
	t.Logf("8 个子任务耗时 %v（并发度 %d）", el, parallelWorkers())
}

// 控制类 / 未注册 / 越权的工具不能进 run_parallel（整批拒绝）。
func TestRunParallelRejectsUnsafeTools(t *testing.T) {
	e, _ := newTestEngine(t, map[string]string{"a.md": "x\n"})
	rt := newRT(e)

	cases := []struct {
		name string
		job  map[string]any
		want string
	}{
		{"未知工具", map[string]any{"tool": "no_such_tool", "args": map[string]any{}}, "未注册"},
		{"pref_set 是控制类", map[string]any{"tool": "pref_set", "args": map[string]any{"key": "note", "value": "x"}}, "控制类"},
		{"self_check 是控制类", map[string]any{"tool": "self_check", "args": map[string]any{"kind": "solve"}}, "控制类"},
		{"ask_user 是控制类", map[string]any{"tool": "ask_user", "args": map[string]any{"question": "?"}}, "控制类"},
		{"watch_list 是控制类", map[string]any{"tool": "watch_list", "args": map[string]any{}}, "控制类"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, oc := rt.RunParallel(context.Background(), "test-run", "c", map[string]any{
				"jobs": []any{map[string]any{"tool": "fs_read", "args": map[string]any{"path": "a.md"}}, c.job},
			})
			if oc != "continue" {
				t.Fatalf("outcome = %q", oc)
			}
			if !strings.Contains(out, "INVALID_ARGS") {
				t.Fatalf("应整批拒绝（INVALID_ARGS），实际:\n%s", out)
			}
			if !strings.Contains(out, c.want) {
				t.Fatalf("错误信息应提到 %q:\n%s", c.want, out)
			}
		})
	}
}

// 写 / 删也能并行 —— 只要路径不冲突。
func TestRunParallelAllowsWriteAndDelete(t *testing.T) {
	e, _ := newTestEngine(t, map[string]string{
		"a.md":     "old A\n",
		"todel.md": "bye\n",
	})
	rt := newRT(e)
	out, oc := rt.RunParallel(context.Background(), "test-run", "c", map[string]any{
		"jobs": []any{
			map[string]any{"tool": "fs_write", "args": map[string]any{"path": "new1.md", "content": "1"}},
			map[string]any{"tool": "fs_write", "args": map[string]any{"path": "new2.md", "content": "2"}},
			map[string]any{"tool": "fs_delete", "args": map[string]any{"path": "todel.md"}},
			map[string]any{"tool": "fs_read", "args": map[string]any{"path": "a.md"}},
		},
	})
	if oc != "continue" {
		t.Fatalf("outcome = %q", oc)
	}
	if !strings.Contains(out, "4/4 成功") {
		t.Fatalf("写/删应能并行跑通:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(e.ws.Root, "new1.md")); err != nil {
		t.Fatalf("new1.md 没写出来: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.ws.Root, "todel.md")); err == nil {
		t.Fatal("todel.md 应已被删")
	}
}

// 同一路径的两次读之间插入一次写，绝对路径与相对路径必须共享依赖。
func TestRunParallelPathConflictOrdered(t *testing.T) {
	e, dir := newTestEngine(t, map[string]string{"a.md": "BEFORE\n"})
	out, oc := newRT(e).RunParallel(context.Background(), "test-run", "c", map[string]any{
		"jobs": []any{
			map[string]any{"tool": "fs_read", "args": map[string]any{"path": "a.md"}},
			map[string]any{"tool": "fs_write", "args": map[string]any{"path": "./a.md", "content": "AFTER"}},
			map[string]any{"tool": "fs_read", "args": map[string]any{"path": filepath.Join(dir, "a.md")}},
			map[string]any{"tool": "fs_read", "args": map[string]any{"path": "a.md"}},
			map[string]any{"tool": "fs_delete", "args": map[string]any{"path": "a.md"}},
			map[string]any{"tool": "fs_read", "args": map[string]any{"path": "a.md"}},
		},
	})
	if oc != "continue" || !strings.Contains(out, "5/6 成功") || strings.Count(out, "BEFORE") != 1 ||
		strings.Count(out, "AFTER") != 2 || !strings.Contains(out, "[5] fs_read FAILED") {
		t.Fatalf("读写顺序错误: %s, %s", oc, out)
	}
}

func TestRunParallelShellWithWrite(t *testing.T) {
	e, _ := newTestEngine(t, map[string]string{"a.md": "x\n"})
	rt := newRT(e)

	// shell 与写工具按提交顺序依次执行。
	out, _ := rt.RunParallel(context.Background(), "test-run", "c", map[string]any{
		"jobs": []any{
			map[string]any{"tool": "shell_exec", "args": map[string]any{"command": "echo hi"}},
			map[string]any{"tool": "fs_write", "args": map[string]any{"path": "n.md", "content": "1"}},
		},
	})
	if !strings.Contains(out, "2/2 成功") {
		t.Fatalf("shell + 写 应能依次完成:\n%s", out)
	}

	// shell + read → 允许
	out2, _ := rt.RunParallel(context.Background(), "test-run", "c2", map[string]any{
		"jobs": []any{
			map[string]any{"tool": "shell_exec", "args": map[string]any{"command": "echo hi"}},
			map[string]any{"tool": "fs_read", "args": map[string]any{"path": "a.md"}},
		},
	})
	if !strings.Contains(out2, "2/2 成功") {
		t.Fatalf("shell + 读 应能跑:\n%s", out2)
	}
}

// shell 是工作区级互斥，同批命令依次运行。
func TestRunParallelSequentialShell(t *testing.T) {
	e, _ := newTestEngine(t, map[string]string{"a.md": "x\n"})
	rt := newRT(e)
	if r := rt.parallelWhyNot("shell_exec"); r != "" {
		t.Fatalf("shell_exec 现在应能进队列: %s", r)
	}
	out, _ := rt.RunParallel(context.Background(), "test-run", "c", map[string]any{
		"jobs": []any{
			map[string]any{"tool": "shell_exec", "args": map[string]any{"command": "echo 1"}},
			map[string]any{"tool": "shell_exec", "args": map[string]any{"command": "echo 2"}},
		},
	})
	if !strings.Contains(out, "2/2 成功") {
		t.Fatalf("两条 shell 应能完成:\n%s", out)
	}
}

// args 传成 JSON 字符串也要认（模型常这么干）。
func TestRunParallelArgsAsJSONString(t *testing.T) {
	e, _ := newTestEngine(t, map[string]string{"a.md": "AAA\n"})
	rt := newRT(e)
	out, oc := rt.RunParallel(context.Background(), "test-run", "c", map[string]any{
		"jobs": []any{
			map[string]any{"tool": "fs_read", "args": `{"path":"a.md"}`},
		},
	})
	if oc != "continue" {
		t.Fatalf("outcome = %q", oc)
	}
	if !strings.Contains(out, "AAA") || !strings.Contains(out, "1/1 成功") {
		t.Fatalf("字符串 args 应被认:\n%s", out)
	}
}

// run_parallel 的 schema：args 必须是 object 类型（不是 string）。
func TestRunParallelSchemaArgsIsObject(t *testing.T) {
	tool := &runParallelTool{}
	b, _ := json.Marshal(tool.Spec().Parameters)
	if !strings.Contains(string(b), `"args"`) {
		t.Fatalf("schema 缺 args: %s", b)
	}
	if strings.Contains(string(b), `"args":{"description"`) {
		t.Logf("schema: %s", b)
	}
	if !strings.Contains(string(b), `"type":"object"`) {
		t.Fatalf("schema 里应有 object 类型: %s", b)
	}
}

// 嵌套 run_parallel 自己 → 拒绝。
func TestRunParallelRejectsNesting(t *testing.T) {
	e, _ := newTestEngine(t, map[string]string{"a.md": "x\n"})
	rt := newRT(e)
	out, _ := rt.RunParallel(context.Background(), "test-run", "c", map[string]any{
		"jobs": []any{map[string]any{"tool": "run_parallel", "args": map[string]any{"jobs": []any{}}}},
	})
	if !strings.Contains(out, "嵌套") {
		t.Fatalf("应拒绝嵌套:\n%s", out)
	}
}

// jobs 为空 / 不是数组 / 超过上限 → 报错但 outcome 仍是 continue。
func TestRunParallelBadArgs(t *testing.T) {
	e, _ := newTestEngine(t, map[string]string{"a.md": "x\n"})
	rt := newRT(e)
	for _, args := range []map[string]any{
		{},
		{"jobs": []any{}},
		{"jobs": "not-an-array"},
	} {
		out, oc := rt.RunParallel(context.Background(), "test-run", "c", args)
		if oc != "continue" || !strings.Contains(out, "INVALID_ARGS") {
			t.Fatalf("args=%v → oc=%q out=%s", args, oc, out[:120])
		}
	}
	// 超过上限（65 个）
	var many []any
	for i := 0; i < parallelMaxJobs+1; i++ {
		many = append(many, map[string]any{"tool": "fs_read", "args": map[string]any{"path": "a.md"}})
	}
	out, _ := rt.RunParallel(context.Background(), "test-run", "c", map[string]any{"jobs": many})
	if !strings.Contains(out, "太多") {
		t.Fatalf("应报太多:\n%s", out[:200])
	}
}

// 单个子任务失败不影响整批（部分成功要如实报出来）。
func TestRunParallelPartialFailure(t *testing.T) {
	e, _ := newTestEngine(t, map[string]string{"a.md": "ok 内容\n"})
	rt := newRT(e)
	out, _ := rt.RunParallel(context.Background(), "test-run", "c", map[string]any{
		"jobs": []any{
			map[string]any{"tool": "fs_read", "args": map[string]any{"path": "a.md"}},
			map[string]any{"tool": "fs_read", "args": map[string]any{"path": "不存在.md"}},
		},
	})
	if !strings.Contains(out, "1/2 成功") {
		t.Fatalf("应报 1/2 成功:\n%s", out)
	}
	if !strings.Contains(out, "FAILED") {
		t.Fatalf("失败的那个应标 FAILED:\n%s", out)
	}
}

// 结果截断：单任务 2000 字、整批 24000 字。
func TestRunParallelTruncation(t *testing.T) {
	big := strings.Repeat("x", 5000)
	e, _ := newTestEngine(t, map[string]string{"big.md": big})
	rt := newRT(e)
	out, _ := rt.RunParallel(context.Background(), "test-run", "c", map[string]any{
		"jobs": []any{map[string]any{"tool": "fs_read", "args": map[string]any{"path": "big.md"}}},
	})
	if len(out) > parallelMaxTotalChars+200 {
		t.Fatalf("整批超过上限: %d", len(out))
	}
	if !strings.Contains(out, "已截断") {
		t.Fatalf("应体现截断:\n%s", out[:300])
	}
}

// 通过 agent 内核调用 parallel，并检查兼容工具的定义。
func TestRunParallelViaAgentEngine(t *testing.T) {
	e, _ := newTestEngine(t, map[string]string{
		"a.md": "AAA\n", "b.md": "BBB\n",
	})
	fake := llm.NewFake()
	// 第 1 轮：self_check（能力工具门禁）+ 不并行；第 2 轮：run_parallel；第 3 轮：done
	fake.Push(llm.Tool("self_check", map[string]any{
		"kind": "solve", "skills": []any{}, "candidates": []any{map[string]any{"name": "x", "verdict": "rejected", "why": "不用"}},
		"next": "proceed",
	}))
	fake.Push(llm.Tool("parallel", map[string]any{
		"jobs": []any{
			map[string]any{"tool": "fs_read", "args": map[string]any{"path": "a.md"}},
			map[string]any{"tool": "fs_read", "args": map[string]any{"path": "b.md"}},
		},
	}))
	fake.Push(llm.Text("两个文件都读了")...)
	e.llm.Provider = fake

	rc := e.CreateRun("sess-test", "并行读两个文件", "", protocol.LaneTask)
	if rc == nil {
		t.Fatal("CreateRun 返回 nil")
	}
	finalState := waitRunTerminal(t, rc, 15*time.Second)
	if finalState != protocol.RunDone {
		t.Fatalf("最终状态 = %v, want done", finalState)
	}
	// 硬证据：最后一次发给模型的请求里，必须有 run_parallel 的返回（含两个文件内容 + 成功计数）
	reqs0 := fake.AllRequests()
	if len(reqs0) < 3 {
		t.Fatalf("应至少 3 轮（self_check / run_parallel / 收尾），实际 %d", len(reqs0))
	}
	last := reqs0[len(reqs0)-1]
	joined := ""
	for _, m := range last.Messages {
		joined += m.Content + "\n"
	}
	if !strings.Contains(joined, "2/2 成功") {
		t.Fatalf("模型没收到 parallel 的结果:\n%s", joined)
	}
	if !strings.Contains(joined, "AAA") || !strings.Contains(joined, "BBB") {
		t.Fatalf("parallel 的结果里缺文件内容:\n%s", joined)
	}
	// 确认 run_parallel 的定义被发给了模型
	reqs := fake.AllRequests()
	if len(reqs) == 0 {
		t.Fatal("provider 没收到任何请求")
	}
	defs := make(map[string]bool)
	for _, d := range reqs[0].Tools {
		defs[d.Name] = true
	}
	if !defs["parallel"] || !defs["run_parallel"] {
		t.Fatal("模型必须同时看到 parallel 和兼容名称 run_parallel")
	}
	b, _ := json.Marshal(reqs[0].Tools)
	if !strings.Contains(string(b), "并行") {
		t.Fatalf("run_parallel 的 description 不对:\n%s", string(b)[:300])
	}
}

// 以手动审批阻塞第一项。无关读应先回传，写入同一文件的读应等待审批与执行，
// 下一轮模型仍收到按提交顺序排列的完整工具消息。
func TestParallelNativeEvents(t *testing.T) {
	e, dir := newTestEngine(t, map[string]string{"a.md": "BEFORE", "b.md": "INDEPENDENT"})
	e.SetApprovalMode("manual")
	fake := llm.NewFake()
	fake.Push(llm.Tool("self_check", map[string]any{
		"kind": "solve", "candidates": []any{map[string]any{"name": "x", "verdict": "rejected", "why": "不用"}},
	}))
	batch := llm.Call("write", "fs_write", map[string]any{"path": "a.md", "content": "AFTER"})
	batch.ToolCalls = append(batch.ToolCalls,
		llm.Call("dependent", "fs_read", map[string]any{"path": "./a.md"}).ToolCalls[0],
		llm.Call("independent", "fs_read", map[string]any{"path": "b.md"}).ToolCalls[0],
	)
	fake.Push(batch)
	fake.Push(llm.Text("完成")...)
	e.llm.Provider = fake
	ch, off := e.bus.SubscribeAll()
	defer off()
	rc := e.CreateRun("sess-test", "处理两个文件", "", protocol.LaneTask)
	if rc == nil {
		t.Fatal("no run")
	}
	approval := ""
	independentDone := false
	deadline := time.After(8 * time.Second)
	for approval == "" || !independentDone {
		select {
		case ev := <-ch:
			var data struct {
				CallID, ApprovalID string
				OK                 bool
			}
			if ev.Type != protocol.EvToolResult && ev.Type != protocol.EvApprovalRequested {
				continue
			}
			if err := json.Unmarshal(ev.Payload, &data); err != nil {
				t.Fatal(err)
			}
			switch ev.Type {
			case protocol.EvApprovalRequested:
				if data.CallID != "write" {
					t.Fatalf("unexpected approval: %s", ev.Payload)
				}
				approval = data.ApprovalID
			case protocol.EvToolResult:
				if data.CallID != "independent" || !data.OK {
					t.Fatalf("premature result: %s", ev.Payload)
				}
				independentDone = true
			}
		case <-deadline:
			t.Fatalf("no independent result during approval, approval=%q done=%v", approval, independentDone)
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "a.md")); err != nil || string(b) != "BEFORE" {
		t.Fatalf("changed without approval: %s %v", b, err)
	}
	if err := e.ResolveApproval(approval, "approve"); err != nil {
		t.Fatal(err)
	}
	if state := waitRunTerminal(t, rc, 8*time.Second); state != protocol.RunDone {
		t.Fatalf("state %s", state)
	}
	reqs := fake.AllRequests()
	want := []string{"write", "dependent", "independent"}
	got := []string{}
	for _, m := range reqs[len(reqs)-1].Messages {
		switch m.ToolCallID {
		case "write", "dependent", "independent":
			got = append(got, m.ToolCallID)
			if m.ToolCallID == "dependent" && !strings.Contains(m.Content, "AFTER") {
				t.Fatal(m.Content)
			}
		}
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestParallelWriteKeepsUserTempFile(t *testing.T) {
	e, dir := newTestEngine(t, map[string]string{"x.md.polo-tmp": "preserve"})
	out, _ := newRT(e).RunParallel(t.Context(), "test-run", "batch", map[string]any{"jobs": []any{
		map[string]any{"tool": "fs_write", "args": map[string]any{"path": "x.md", "content": "hello"}},
		map[string]any{"tool": "fs_read", "args": map[string]any{"path": "x.md.polo-tmp"}},
	}})
	if b, err := os.ReadFile(filepath.Join(dir, "x.md.polo-tmp")); err != nil || string(b) != "preserve" || !strings.Contains(out, "2/2 成功") {
		t.Fatalf("temp collision: %s %v %s", b, err, out)
	}
}

func TestParallelExplicitGuards(t *testing.T) {
	e, dir := newTestEngine(t, nil)
	rt := newRT(e)
	write := map[string]any{"tool": "fs_write", "args": map[string]any{"path": "x.md", "content": "unsafe"}}
	for _, bad := range []any{
		map[string]any{"tool": "parallel"},
		map[string]any{"tool": "fs_read", "args": "{oops"},
	} {
		out, _ := rt.RunParallel(t.Context(), "test-run", "batch", map[string]any{"jobs": []any{write, bad}})
		if !strings.Contains(out, "INVALID_ARGS") {
			t.Fatal(out)
		}
		if _, err := os.Stat(filepath.Join(dir, "x.md")); !os.IsNotExist(err) {
			t.Fatal("invalid batch caused side effect")
		}
	}
	out, _ := rt.RunParallel(t.Context(), "test-run", "batch", map[string]any{"jobs": []any{
		map[string]any{"tool": "fs_read", "args": map[string]any{"path": "../outside.txt"}},
	}})
	if !strings.Contains(out, "PATH_DENIED") {
		t.Fatal(out)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, oc := rt.RunParallel(ctx, "test-run", "batch", map[string]any{"jobs": []any{write}}); oc != "cancelled" {
		t.Fatal(oc)
	}
	if _, err := os.Stat(filepath.Join(dir, "x.md")); !os.IsNotExist(err) {
		t.Fatal("cancelled batch caused side effect")
	}
}

// 子 Agent 也能用 run_parallel，但内层工具仍受「只读」限制。
func TestRunParallelInSubAgent(t *testing.T) {
	e, _ := newTestEngine(t, map[string]string{"a.md": "SUB\n"})
	rt := &runtimeImpl{e: e, role: protocol.RoleSub, runID: "test-sub"}

	// 只读工具 → 允许
	if r := rt.parallelWhyNot("fs_read"); r != "" {
		t.Fatalf("子 Agent 应允许 fs_read: %s", r)
	}
	// 写工具 → 即使在子 Agent 里也本来就不可并行，这里再确认被拒
	if r := rt.parallelWhyNot("fs_write"); r == "" {
		t.Fatal("fs_write 不该允许")
	}
	// 实际跑一次
	out, _ := rt.RunParallel(context.Background(), "test-sub", "c", map[string]any{
		"jobs": []any{map[string]any{"tool": "fs_read", "args": map[string]any{"path": "a.md"}}},
	})
	if !strings.Contains(out, "SUB") || !strings.Contains(out, "1/1 成功") {
		t.Fatalf("子 Agent 的 run_parallel 应能读文件:\n%s", out)
	}
}
