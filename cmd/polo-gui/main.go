// polo-gui 是双击启动的桌面版（无控制台窗口）：内嵌前端产物，Wails 拉起原生窗口。
// 与 CLI 共享同一套后端（internal/app + internal/engine）。
package main

import (
	"os"

	"polo-agent/cmd/polo/cli"
)

func main() {
	os.Exit(cli.RunDesktop())
}
