// iconres 把 assets/icon.ico 与版本信息写进 Windows 资源（.syso），
// 让 exe 在资源管理器 / 任务栏 / 窗口标题栏都带上 Polo 的图标。
//
//	go run ./tools/iconres -ico assets/icon.ico -out cmd/polo-gui/rsrc_windows.syso
//	go run ./tools/iconres -ico assets/icon.ico -out cmd/polo/rsrc_windows.syso -product "Polo Agent CLI"
//
// Wails 从 exe 资源里读 ID=3 的图标（winc.AppIconID），所以这里固定把 RT_GROUP_ICON 写到 ID=3。
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"polo-agent/internal/buildinfo"

	"github.com/tc-hib/winres"
	"github.com/tc-hib/winres/version"
)

// appIconID 必须等于 Wails 的 winc.AppIconID（=3），否则窗口/任务栏图标不会生效。
const appIconID = 3

func main() {
	ico := flag.String("ico", "assets/icon.ico", "图标文件（.ico，含多尺寸）")
	out := flag.String("out", "", "输出的 .syso 路径")
	ver := flag.String("version", buildinfo.Version, "文件/产品版本")
	product := flag.String("product", "Polo Agent", "产品名")
	desc := flag.String("desc", "Polo Agent —— 本地运行的桌面 Agent 工作台", "文件描述")
	flag.Parse()
	if *out == "" {
		fmt.Fprintln(os.Stderr, "iconres: 需要 -out <path.syso>")
		os.Exit(1)
	}

	f, err := os.Open(*ico)
	if err != nil {
		fmt.Fprintln(os.Stderr, "iconres:", err)
		os.Exit(1)
	}
	defer f.Close()
	icon, err := winres.LoadICO(f)
	if err != nil {
		fmt.Fprintln(os.Stderr, "iconres: 解析 ICO 失败:", err)
		os.Exit(1)
	}

	rs := winres.ResourceSet{}
	if err := rs.SetIcon(winres.ID(appIconID), icon); err != nil {
		fmt.Fprintln(os.Stderr, "iconres: SetIcon:", err)
		os.Exit(1)
	}

	// 版本信息（资源管理器「属性 → 详细信息」可见）
	vi := version.Info{}
	vi.SetFileVersion(*ver)
	vi.SetProductVersion(*ver)
	set := func(k, v string) { _ = vi.Set(version.LangDefault, k, v) }
	set(version.ProductName, *product)
	set(version.FileDescription, *desc)
	set(version.CompanyName, "Polo")
	set(version.OriginalFilename, filepath.Base(*out))
	set(version.InternalName, "PoloAgent")
	rs.SetVersionInfo(vi)

	// manifest：高 DPI 感知（WebView2 不糊）+ 长路径 + Common Controls v6
	rs.SetManifest(winres.AppManifest{
		Description:         *desc,
		DPIAwareness:        winres.DPIPerMonitorV2,
		LongPathAware:       true,
		UseCommonControlsV6: true,
		Compatibility:       winres.Win10AndAbove,
	})

	tmp := *out + ".tmp"
	w, err := os.Create(tmp)
	if err != nil {
		fmt.Fprintln(os.Stderr, "iconres:", err)
		os.Exit(1)
	}
	if err := rs.WriteObject(w, winres.ArchAMD64); err != nil {
		w.Close()
		os.Remove(tmp)
		fmt.Fprintln(os.Stderr, "iconres: WriteObject:", err)
		os.Exit(1)
	}
	if err := w.Close(); err != nil {
		os.Remove(tmp)
		fmt.Fprintln(os.Stderr, "iconres:", err)
		os.Exit(1)
	}
	if err := os.Rename(tmp, *out); err != nil {
		fmt.Fprintln(os.Stderr, "iconres:", err)
		os.Exit(1)
	}
	st, _ := os.Stat(*out)
	fmt.Printf("iconres: 已写 %s（%.1f KB，图标 ID=%d，版本 %s）\n", *out, float64(st.Size())/1024, appIconID, *ver)
}
