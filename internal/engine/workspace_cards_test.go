package engine

import (
	"path/filepath"
	"strings"
	"testing"

	"polo-agent/internal/agent"
	"polo-agent/internal/llm"
)

func TestWorkspaceOverviewIntent(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		match      bool
	}{
		{"XXX", "了解一下xxx", true},
		{"Polo Agent", "分析 Polo Agent 的目录结构", true},
		{"天然气管网", "看看天然气管网", true},
		{"abc", "了解一下当前项目", true},
		{"XXX", "请上网了解一下XXX", false},
		{"XXX", "介绍 XXX 官网", false},
		{"a", "分析 ChatGPT", false},
		{"foo", "了解一下foobar", false},
		{"foo", "请问几点了", false},
	} {
		if got := isWorkspaceOverview(tc.text, filepath.Join("work", tc.name)); got != tc.match {
			t.Errorf("%q / %q = %v", tc.name, tc.text, got)
		}
	}
}

func TestWorkspaceOverviewUsesSelectedDirectory(t *testing.T) {
	e, dir := newTestEngine(t, map[string]string{"README.md": "本地项目", "src/main.go": "package main", ".env": "hidden"})
	sc := e.EnsureSession("local")
	fake := llm.NewFake(llm.Text("了解了")...)
	e.SetProvider(fake)
	goal := "了解一下" + filepath.Base(dir)
	e.SendMessage(sc.ID, goal)
	waitChatCondition(t, func() bool { return len(fake.AllRequests()) > 0 && !e.HasActiveRuns(sc.ID) })
	req := fake.AllRequests()[0]
	if req.Purpose == "chat" || !strings.Contains(req.System, dir) || !strings.Contains(req.System, "fs_list") {
		t.Fatal("同名工作区没有直接进入本地任务")
	}
	if len(req.Messages) == 0 || !strings.Contains(req.Messages[0].Content, "README.md") || strings.Contains(req.Messages[0].Content, ".env") || !strings.Contains(req.Messages[0].Content, goal) {
		t.Fatalf("缺少工作区上下文或原始指令 %v", req.Messages)
	}
	for _, prompt := range []string{agent.BuildChatPrompt(agent.PromptEnv{WorkspaceRoot: dir}), agent.BuildSubPrompt("", "", "", "", "", dir)} {
		if !strings.Contains(prompt, dir) || !strings.Contains(prompt, filepath.Base(dir)) || !strings.Contains(prompt, "网络搜索") {
			t.Fatal("缺少工作区身份或本地优先说明")
		}
	}
}

func TestCardCustomRepliesReachNextModelRequest(t *testing.T) {
	for _, kind := range []string{"ask_user", "raise_objection"} {
		t.Run(kind, func(t *testing.T) {
			e, _ := newTestEngine(t, nil)
			sc := e.EnsureSession("cards")
			args := map[string]any{
				"question": "选哪个", "understanding": "A 或 B", "blocking": true, "default": "a",
				"options": []map[string]string{{"id": "a", "label": "A"}, {"id": "b", "label": "B"}},
				"stance":  "block", "problem": "后果不可逆", "goal": "清理磁盘", "alternative": []string{"备份"}, "evidence": []string{"任务日志"},
			}
			fake := llm.NewFake(llm.Tool(kind, args), llm.FakeTurn{Content: "已收到"})
			e.SetProvider(fake)
			e.SendMessageAsync(sc.ID, "你好")
			var id string
			waitChatCondition(t, func() bool {
				e.pendMu.Lock()
				defer e.pendMu.Unlock()
				for k := range e.clarifies {
					id = k
				}
				for k := range e.objections {
					id = k
				}
				return id != ""
			})
			questions, _ := e.st.ListClarifications(sc.ID)
			objections, _ := e.st.ListObjections(sc.ID)
			if !e.PendingCardIDs(questions, objections)[id] {
				t.Fatal("切回会话无法找到阻塞卡片")
			}
			answer := "请只列出清单，暂时保留所有文件"
			reply := func(text string) error {
				if kind == "ask_user" {
					return e.AnswerClarification(id, "", text)
				}
				return e.ReplyObjection(id, text)
			}
			if reply("  ") == nil {
				t.Fatal("接受了空回复")
			}
			if err := reply("  " + answer + "  "); err != nil {
				t.Fatal(err)
			}
			if reply("重复回复") == nil {
				t.Fatal("接受了重复回复")
			}
			waitChatCondition(t, func() bool {
				sc.mu.Lock()
				defer sc.mu.Unlock()
				return !sc.chatBusy
			})
			reqs := fake.RequestsOf("chat")
			if len(reqs) < 2 {
				t.Fatal("未恢复对话")
			}
			ms := reqs[1].Messages
			last := ms[len(ms)-1]
			if last.Role != "tool" || !strings.Contains(last.Content, answer) || strings.Contains(last.Content, "立刻执行") || strings.Contains(last.Content, "按 a 执行") {
				t.Fatalf("自定义回答处理异常 %v", last)
			}
			if kind == "ask_user" {
				rows, err := e.st.ListClarifications(sc.ID)
				if err != nil || len(rows) != 1 || rows[0].AnswerText != answer || rows[0].AnswerOption != "" {
					t.Fatalf("回答记录异常 %v %v", rows, err)
				}
			} else {
				rows, err := e.st.ListObjections(sc.ID)
				if err != nil || len(rows) != 1 || rows[0].Choice != "custom" || !strings.Contains(rows[0].Payload, answer) {
					t.Fatalf("方案记录异常 %v %v", rows, err)
				}
			}
		})
	}
}
