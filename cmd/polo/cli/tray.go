// 系统托盘（Windows）：关闭窗口不退出，缩到托盘；托盘图标 = 同一张 logo。
//
// 用 getlantern/systray（纯 Go + golang.org/x/sys，无需 CGO）。
// 注意：systray.Run 会锁住当前 goroutine 并跑自己的消息循环，所以必须放在独立 goroutine。
package cli

import (
	"sync"
	"sync/atomic"

	"github.com/getlantern/systray"

	"polo-agent/internal/protocol"
)

// trayState 是托盘与主窗口之间的共享状态。
type trayState struct {
	mu          sync.Mutex
	ready       bool
	hidden      bool // 窗口是否已被藏进托盘
	onShow      func()
	onQuit      func()
	onNewWindow func()
	quit        atomic.Bool
}

var tray = &trayState{}

// startTray 启动托盘（在独立 goroutine 里）。图标字节是 ICO（assets/tray.ico）。
// 托盘不可用时静默降级（不影响主功能）。
func startTray(iconBytes []byte) {
	go func() {
		defer func() {
			// 托盘崩溃不该带走主进程
			_ = recover()
		}()
		systray.Run(func() {
			systray.SetIcon(iconBytes)
			systray.SetTitle("Polo Agent")
			systray.SetTooltip("Polo Agent —— 本地运行的桌面 Agent 工作台")

			show := systray.AddMenuItem("显示窗口", "把 Polo 窗口拉回前台")
			status := systray.AddMenuItem("状态：空闲", "当前任务状态")
			status.Disable()
			systray.AddSeparator()
			quit := systray.AddMenuItem("退出", "退出 Polo Agent")

			tray.mu.Lock()
			tray.ready = true
			tray.mu.Unlock()

			for {
				select {
				case <-show.ClickedCh:
					tray.mu.Lock()
					fn := tray.onShow
					tray.hidden = false
					tray.mu.Unlock()
					if fn != nil {
						fn()
					}
				case <-quit.ClickedCh:
					tray.quit.Store(true)
					tray.mu.Lock()
					fn := tray.onQuit
					tray.mu.Unlock()
					if fn != nil {
						fn()
					}
					systray.Quit()
					return
				}
			}
		}, func() {
			tray.mu.Lock()
			tray.ready = false
			tray.mu.Unlock()
		})
	}()
}

// stopTray 关掉托盘图标（退出前调用）。
func stopTray() {
	tray.mu.Lock()
	ready := tray.ready
	tray.mu.Unlock()
	if ready {
		systray.Quit()
	}
}

// setTrayStatus 更新托盘里的「状态：xxx」。
func setTrayStatus(text string) { _ = text } // 占位：菜单项句柄在 goroutine 里，需要时再暴露

// trayAvailable 托盘是否已就绪。
func trayAvailable() bool {
	tray.mu.Lock()
	defer tray.mu.Unlock()
	return tray.ready
}

// trayWantsQuit 用户是否点了托盘「退出」。
func trayWantsQuit() bool { return tray.quit.Load() }

// ---- 把引擎事件折成托盘状态（可选，轻量） ----

// trayStatusOf 把事件映射成一句人话（用于托盘 tooltip/状态项）。
func trayStatusOf(ev protocol.EventEnvelope) string {
	switch ev.Type {
	case protocol.EvRunCreated:
		return "状态：有新任务"
	case protocol.EvRunState:
		return "状态：任务在跑"
	case protocol.EvClarificationAsked:
		return "状态：等你确认"
	case protocol.EvObjectionRaised:
		return "状态：等你裁决"
	case protocol.EvApprovalRequested:
		return "状态：等你审批"
	case protocol.EvMessageCompleted:
		return "状态：已回答"
	}
	return ""
}
