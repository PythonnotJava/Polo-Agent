package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// MCP 配置可以中途写进来：.agent/.mcp/<name>.json 一旦落盘，
// 同一个会话里就该能 activate（m.configs 原来只在 NewManager 时扫一次，
// 中途写的配置会报「没有名为 … 的 MCP 配置」，等于写了也用不了）。
func TestMCPConfigWrittenMidSessionIsActivatable(t *testing.T) {
	e, _ := newTestEngine(t, nil)

	dir := e.ws.MCPDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := `{"name":"late-demo","transport":"stdio","command":"polo-no-such-cmd-xyz","enabled":true,"description":"刚写进来的 server"}`
	if err := os.WriteFile(filepath.Join(dir, "late-demo.json"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1) 系统提示里的 MCP 目录要立刻能看到它（否则模型不知道有这台 server）
	if sec := e.mcp.PromptSection(); !strings.Contains(sec, "late-demo") {
		t.Fatalf("MCP 目录里看不到刚写的 server：\n%s", sec)
	}

	// 2) activate 不该再说「没有名为 late-demo 的 MCP 配置」；
	//    它应该进入真正的连接流程（这里 command 不存在 → 启动进程失败）。
	_, err := e.activateMCP(context.Background(), "late-demo")
	if err == nil {
		t.Fatal("命令不存在时 activate 应该失败")
	}
	if strings.Contains(err.Error(), "MCP 配置") {
		t.Fatalf("配置没被重读，activate 仍找不到它：%v", err)
	}
}

// Remove 之后重读同样要生效：删掉配置的 server 不该还能 activate。
func TestMCPConfigRemovedMidSessionIsGone(t *testing.T) {
	e, _ := newTestEngine(t, nil)

	dir := e.ws.MCPDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "gone-demo.json")
	cfg := `{"name":"gone-demo","transport":"stdio","command":"polo-no-such-cmd-xyz","enabled":true}`
	if err := os.WriteFile(p, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.mcp.PromptSection(), "gone-demo") {
		t.Fatal("写完的 server 应该出现在 MCP 目录里")
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if _, err := e.activateMCP(context.Background(), "gone-demo"); err == nil ||
		!strings.Contains(err.Error(), "MCP 配置") {
		t.Fatalf("删掉的配置不该还能 activate，实际 err=%v", err)
	}
	if strings.Contains(e.mcp.PromptSection(), "gone-demo") {
		t.Fatal("删掉的 server 不该还在 MCP 目录里")
	}
}
