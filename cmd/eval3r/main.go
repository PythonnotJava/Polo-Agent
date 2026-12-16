// eval3r 是 3R 黄金集评测的独立入口（等价于 `polo eval3r`）。
package main

import (
	"os"

	"polo-agent/internal/eval3r"
)

func main() { os.Exit(eval3r.Run(os.Args[1:])) }
