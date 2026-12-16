// polo 是 Polo Agent 的命令行入口：
//
//	polo serve                         启动桌面壳（Wails）
//	polo run --workspace <dir> --message "..." [--json]       headless 跑一条消息
//	polo run --workspace <dir> --script <file.jsonl> [--json]  headless 跑多消息脚本（测并发路由）
//	polo version
package main

import (
	"os"

	"polo-agent/cmd/polo/cli"
)

func main() {
	os.Exit(cli.Main(os.Args[1:]))
}
