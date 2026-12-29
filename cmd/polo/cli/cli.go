// Package cli 实现 polo 的命令行子命令：run（headless）/ serve / version。
package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"polo-agent/internal/buildinfo"
	"polo-agent/internal/engine"
	"polo-agent/internal/eval3r"
	"polo-agent/internal/eventbus"
	"polo-agent/internal/llm"
	"polo-agent/internal/protocol"
	"polo-agent/internal/settings"
	"polo-agent/internal/store"
	"polo-agent/internal/workspace"
)

// Version 是构建时写入的版本号。
var Version = buildinfo.Version

// Main 是 CLI 入口。
func Main(args []string) int {
	if len(args) == 0 {
		printUsage()
		return 1
	}
	switch args[0] {
	case "version", "--version", "-v":
		fmt.Printf("polo-agent %s\n", Version)
		return 0
	case "run":
		return runHeadless(args[1:])
	case "eval3r":
		return eval3r.Run(args[1:])
	case "serve":
		return serve(args[1:])
	case "help", "--help", "-h":
		printUsage()
		return 0
	default:
		printUsage()
		return 1
	}
}

func printUsage() {
	fmt.Println(`polo —— Polo Agent

用法：
  polo serve                                      启动桌面壳（Wails）
  polo run --workspace <dir> --message "..." [--json]
  polo run --workspace <dir> --script <file.jsonl> [--json]
  polo eval3r [--dry-run | --live]                 3R 黄金集评测
  polo version

--json 会输出 NDJSON 事件（每行一个 EventEnvelope，带 seq，可重放）。`)
}

// ---- headless run ----

type scriptStep struct {
	// Message 发一条消息（走完整对话轨/路由）
	Message string `json:"message"`
	// WaitMs 等多久再发下一条（测并发）
	WaitMs int `json:"waitMs"`
	// WaitIdle 等全部 Run 结束
	WaitIdle bool `json:"waitIdle"`
}

func runHeadless(args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	wsDir := fs.String("workspace", "", "工作区目录")
	msg := fs.String("message", "", "要发送的一条消息")
	script := fs.String("script", "", "多消息脚本（JSONL，每行 {message,waitMs,waitIdle}）")
	asJSON := fs.Bool("json", false, "输出 NDJSON 事件")
	maxWait := fs.Int("max-wait-ms", 60000, "最长等待时间")
	quiet := fs.Bool("quiet", false, "不打印事件（只报结论）")
	autoApprove := fs.Bool("approve", false, "headless 无人值守：自动同意所有审批/反问/异议（默认自动拒绝审批、选默认选项）")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	if *wsDir == "" {
		fmt.Fprintln(os.Stderr, "polo run: 需要 --workspace <dir>")
		return 1
	}
	if *msg == "" && *script == "" {
		fmt.Fprintln(os.Stderr, "polo run: 需要 --message 或 --script")
		return 1
	}

	set, err := settings.Load()
	if err != nil || set == nil {
		set = settings.Default()
	}
	ws, err := workspace.Open(*wsDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "polo run:", err)
		return 1
	}
	_ = ws.TryLock()
	defer ws.Unlock()
	st, err := store.Open(ws.StatePath())
	if err != nil {
		fmt.Fprintln(os.Stderr, "polo run:", err)
		return 1
	}
	defer st.Close()
	bus := eventbus.New(st)

	// provider：默认 fake（不联网）；有 API key 且配置了模型卡就用真模型
	prov := buildProvider(set)

	eng, err := engine.New(engine.Options{Workspace: ws, Store: st, Bus: bus, Provider: prov, Settings: set})
	if err != nil {
		fmt.Fprintln(os.Stderr, "polo run:", err)
		return 1
	}
	defer eng.Close()
	_, _, _ = eng.RecoverInterrupted()

	sessionID := "s-headless"
	eng.EnsureSession(sessionID)

	// 事件输出
	done := make(chan struct{})
	ch, unsub := bus.SubscribeAll()
	defer unsub()
	var lastSeq int64
	go func() {
		for ev := range ch {
			lastSeq = ev.Seq
			// headless 无人值守：审批/反问/异议卡片自动应答（否则会一直等）
			handleHeadlessCard(eng, ev, *autoApprove)
			if *asJSON && !*quiet {
				b, _ := json.Marshal(ev)
				fmt.Println(string(b))
			} else if !*quiet {
				printHumanEvent(ev)
			}
		}
		close(done)
	}()

	// 事件订阅建好之后再发 workspace.opened（保证被捕获）
	eng.Emit(protocol.LaneChat, sessionID, "", protocol.EvWorkspaceOpened, map[string]any{
		"root": ws.Root, "id": ws.ID, "agentDir": ws.AgentDir, "statePath": ws.StatePath(),
	})
	time.Sleep(20 * time.Millisecond)

	// 发消息（可能多步）
	send := func(text string) {
		eng.SendMessage(sessionID, text)
	}
	if *msg != "" {
		send(*msg)
		if !waitIdle(eng, sessionID, time.Duration(*maxWait)*time.Millisecond) {
			fmt.Fprintln(os.Stderr, "polo run: 等待 Run 结束超时")
		}
	}
	if *script != "" {
		steps, err := readScript(*script)
		if err != nil {
			fmt.Fprintln(os.Stderr, "polo run: 读脚本失败:", err)
			return 1
		}
		for _, s := range steps {
			if s.Message != "" {
				send(s.Message)
			}
			if s.WaitMs > 0 {
				time.Sleep(time.Duration(s.WaitMs) * time.Millisecond)
			}
			if s.WaitIdle {
				waitIdle(eng, sessionID, time.Duration(*maxWait)*time.Millisecond)
			}
		}
		waitIdle(eng, sessionID, time.Duration(*maxWait)*time.Millisecond)
	}

	// 收尾：发一个真实的 turn.finished（经总线分配真实 seq，避免伪造 seq），再等事件泵刷完
	eng.Emit(protocol.LaneChat, sessionID, "", protocol.EvTurnFinished, map[string]any{"done": true})
	time.Sleep(120 * time.Millisecond)
	_ = lastSeq
	return 0
}

// handleHeadlessCard 在 headless 模式下自动应答卡片。
//   - approval：--approve 时同意，否则拒绝（并打印一行说明）
//   - clarification（blocking）：选 default（或第一个选项）
//   - objection（block）：选 accept（按建议改，保守但安全）
func handleHeadlessCard(eng *engine.Engine, ev protocol.EventEnvelope, autoApprove bool) {
	var p map[string]any
	if err := json.Unmarshal(ev.Payload, &p); err != nil {
		return
	}
	switch ev.Type {
	case protocol.EvApprovalRequested:
		id, _ := p["approvalId"].(string)
		tool, _ := p["tool"].(string)
		decision := "reject"
		if autoApprove {
			decision = "approve"
		}
		fmt.Fprintf(os.Stderr, "polo: 自动%s审批 %s（--approve=%v）\n", map[bool]string{true: "同意", false: "拒绝"}[autoApprove], tool, autoApprove)
		_ = eng.ResolveApproval(id, decision)
	case protocol.EvClarificationAsked:
		if blocking, _ := p["blocking"].(bool); !blocking {
			return
		}
		id, _ := p["clarificationId"].(string)
		choice, _ := p["default"].(string)
		if choice == "" {
			if opts, ok := p["options"].([]any); ok && len(opts) > 0 {
				if m, ok := opts[0].(map[string]any); ok {
					choice, _ = m["id"].(string)
				}
			}
		}
		if choice == "" {
			return
		}
		fmt.Fprintf(os.Stderr, "polo: 自动回答反问卡（选默认 %s）\n", choice)
		_ = eng.AnswerClarification(id, choice, "(headless 自动选默认)")
	case protocol.EvObjectionRaised:
		if stance, _ := p["stance"].(string); stance != "block" {
			return
		}
		id, _ := p["objectionId"].(string)
		fmt.Fprintln(os.Stderr, "polo: 自动裁决异议卡（按建议改）")
		_ = eng.ResolveObjection(id, "accept")
	}
}

func readScript(path string) ([]scriptStep, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	steps := []scriptStep{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "//") || strings.HasPrefix(line, "#") {
			continue
		}
		var s scriptStep
		if err := json.Unmarshal([]byte(line), &s); err != nil {
			return nil, fmt.Errorf("脚本第 %d 行不是合法 JSON: %w", len(steps)+1, err)
		}
		steps = append(steps, s)
	}
	return steps, sc.Err()
}

// waitIdle 等到会话里没有 running/queued Run。
func waitIdle(eng *engine.Engine, sessionID string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if !eng.HasActiveRuns(sessionID) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(40 * time.Millisecond)
	}
}

func printHumanEvent(ev protocol.EventEnvelope) {
	switch ev.Type {
	case protocol.EvMessageCompleted, protocol.EvMessageDelta, protocol.EvToolCall, protocol.EvToolResult,
		protocol.EvSelfCheckRecorded, protocol.EvRouteDecided, protocol.EvRunState,
		protocol.EvClarificationAsked, protocol.EvObjectionRaised, protocol.EvApprovalRequested:
		fmt.Printf("[%s] %s %s\n", ev.Lane, ev.Type, string(ev.Payload))
	}
}

func buildProvider(set *settings.Settings) llm.Provider {
	card, ok := set.MainModel()
	if !ok {
		return llm.NewFake()
	}
	if settings.NormalizeProtocol(card.Protocol) == settings.ProtoFake {
		return llm.NewFake()
	}
	// key 优先取模型卡里填的明文，其次才看 apiKeyEnv 环境变量
	key := card.ResolveKey()
	if key == "" {
		// 没有 key：退回 fake（不联网），并提示怎么解决
		if card.APIKeyEnv != "" {
			fmt.Fprintf(os.Stderr, "polo: 模型卡「%s」没有 key（环境变量 %s 也没设）→ 用 fake provider（不联网）\n", card.Name, card.APIKeyEnv)
		} else {
			fmt.Fprintf(os.Stderr, "polo: 模型卡「%s」没有填 API key → 用 fake provider（不联网）\n", card.Name)
		}
		return llm.NewFake()
	}
	p := llm.FromCard(card.Protocol, card.BaseURL, key, card.Model)
	if p == nil {
		return llm.NewFake()
	}
	return p
}

// ---- serve（Wails 壳）----

func serve(args []string) int {
	// 由 cmd/polo/desktop 提供（Wails 需要 main 包里的 wails.Run）。
	return serveDesktop(args)
}

var serveDesktop = func(args []string) int {
	fmt.Fprintln(os.Stderr, "polo serve: 本构建未包含 Wails 桌面壳（用 -tags desktop 构建）")
	return 1
}

var _ = context.Background
var _ = filepath.Base
