package engine

import (
	"os"
	"path/filepath"
	"testing"

	"polo-agent/internal/agent"
)

// 装配 Engine 时必须把 snarks.json 读进来（进程内只一次）。
// 可观测副作用：配置目录里没有 snarks.json 时，启动会写一份默认的出来。
func TestEngineLoadsSnarksAtStartup(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("POLO_CONFIG_DIR", dir)
	// 同一个进程里别的测试可能已经触发过「只读一次」的门闩，先复位
	agent.ResetObjectionSnarksForTest()
	t.Cleanup(agent.ResetObjectionSnarksForTest)

	e, _ := newTestEngine(t, nil)
	_ = e

	p := filepath.Join(dir, "snarks.json")
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("启动时应该生成 snarks.json（说明走了 EnsureObjectionSnarks）：%v", err)
	}
	t.Logf("生成 %d 字节", len(raw))
}
