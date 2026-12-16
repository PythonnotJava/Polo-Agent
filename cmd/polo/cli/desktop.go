package cli

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"sync"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/runtime"

	"polo-agent/internal/app"
	"polo-agent/internal/protocol"
)

//go:embed all:webdist
var webAssets embed.FS

//go:embed assets/tray.ico
var trayIcon []byte

// webFS 返回 web/dist 的子树。
func webFS() fs.FS {
	sub, err := fs.Sub(webAssets, "webdist")
	if err != nil {
		return webAssets
	}
	return sub
}

// RunDesktop 启动 Wails 桌面壳。cmd/polo serve 与 cmd/polo-gui 共用这一份。
func RunDesktop() int {
	a := app.New()
	// 事件 → 前端
	a.OnEvent = func(ev protocol.EventEnvelope) {
		if a.Ctx != nil {
			runtime.EventsEmit(a.Ctx, "polo:event", ev)
		}
	}

	var once sync.Once
	var ctxRef context.Context
	var ctxMu sync.Mutex

	// 托盘回调：显示窗口 / 退出
	tray.onShow = func() {
		ctxMu.Lock()
		c := ctxRef
		ctxMu.Unlock()
		if c != nil {
			runtime.WindowShow(c)
			runtime.WindowUnminimise(c)
		}
	}
	tray.onQuit = func() {
		ctxMu.Lock()
		c := ctxRef
		ctxMu.Unlock()
		if c != nil {
			runtime.Quit(c)
		}
	}

	err := wails.Run(&options.App{
		Title:     "Polo Agent",
		Width:     1440,
		Height:    920,
		MinWidth:  1100,
		MinHeight: 720,
		AssetServer: &assetserver.Options{
			Assets: webFS(),
		},
		// 羊皮纸底（#f5e6d3），避免首帧白屏
		BackgroundColour: &options.RGBA{R: 245, G: 230, B: 211, A: 1},
		OnStartup: func(ctx context.Context) {
			a.Ctx = ctx
			ctxMu.Lock()
			ctxRef = ctx
			ctxMu.Unlock()
			// 系统托盘（独立 goroutine，失败不影响主窗口）
			once.Do(func() { startTray(trayIcon) })
			// 恢复上次打开的工作区
			if last := app.LastWorkspace(); last != "" {
				if _, err := a.OpenWorkspace(last); err != nil {
					fmt.Fprintln(os.Stderr, "polo: 恢复工作区失败:", err)
				}
			}
		},
		// 关窗口 → 缩到托盘（不退出）。托盘「退出」或进程结束才真退出。
		OnBeforeClose: func(ctx context.Context) (prevent bool) {
			if trayWantsQuit() {
				return false
			}
			if !trayAvailable() {
				return false // 没有托盘就别拦着用户
			}
			runtime.WindowHide(ctx)
			tray.mu.Lock()
			tray.hidden = true
			tray.mu.Unlock()
			return true
		},
		OnShutdown: func(ctx context.Context) {
			stopTray()
			a.Shutdown()
		},
		Bind: []interface{}{
			a,
		},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "polo serve:", err)
		return 1
	}
	return 0
}

func init() {
	serveDesktop = func(args []string) int { return RunDesktop() }
}
