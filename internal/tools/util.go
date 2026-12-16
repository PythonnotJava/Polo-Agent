package tools

import (
	"context"
	"encoding/json"
	"os/exec"
)

func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }

// killTree 在 Windows 上杀掉进程树。
func killTree(pid int) {
	cmd := exec.Command("taskkill", "/T", "/F", "/PID", itoa(pid))
	_ = cmd.Run()
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	neg := i < 0
	if neg {
		i = -i
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	if neg {
		b = append([]byte{'-'}, b...)
	}
	return string(b)
}

// noopCtx 只是为了满足某些实现不需要 ctx 的签名。
var _ = context.Background
