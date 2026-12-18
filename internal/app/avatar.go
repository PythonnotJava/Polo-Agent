package app

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	_ "golang.org/x/image/bmp"
	"golang.org/x/image/draw"
)

// avatarSize 是头像落盘尺寸（正方形，px）。头像存进 config.json，越小越省。
const avatarSize = 100

// avatarMaxBytes 是允许读进来的原图上限（防止一张 500MB 的图把内存吃爆）。
const avatarMaxBytes = 20 << 20

// ImageEntry 是图片选择器里的一行文件。
type ImageEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
	// Size 是字节数（UI 上显示，方便判断原图多大）
	Size int64 `json:"size"`
}

// ImageListing 是一次「选图片」的枚举结果：当前目录的子目录 + 图片文件。
type ImageListing struct {
	Path   string       `json:"path"`
	Parent string       `json:"parent"`
	Drives []DirEntry   `json:"drives,omitempty"`
	Dirs   []DirEntry   `json:"dirs"`
	Files  []ImageEntry `json:"files"`
	IsRoot bool         `json:"isRoot"`
}

// ListImages 列某个目录下的子目录 + 图片文件（png/jpg/jpeg/gif/bmp）。
// 为什么不用系统文件对话框：WebView2 里唤起原生对话框会让 Wails 消息循环崩
// （[WebView2 Error] The parameter is incorrect → os.Exit(1)），所以选图也走自绘。
func (a *App) ListImages(path string) (*ImageListing, error) {
	path = strings.TrimSpace(path)

	if path == "" {
		out := &ImageListing{IsRoot: true, Dirs: []DirEntry{}, Files: []ImageEntry{}}
		for _, d := range listDrives() {
			out.Drives = append(out.Drives, d)
		}
		return out, nil
	}

	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("路径不合法: %w", err)
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return nil, fmt.Errorf("目录不存在: %s", abs)
	}
	if !fi.IsDir() {
		// 允许直接传一张图的路径 → 退到它所在的目录（选择器还能用）
		abs = filepath.Dir(abs)
	}

	out := &ImageListing{Path: abs, Dirs: []DirEntry{}, Files: []ImageEntry{}}
	parent := filepath.Dir(abs)
	if parent != abs {
		out.Parent = parent
	}
	if runtime.GOOS == "windows" && len(abs) <= 3 {
		for _, d := range listDrives() {
			out.Drives = append(out.Drives, d)
		}
		out.IsRoot = true
	}

	entries, err := os.ReadDir(abs)
	if err != nil {
		return nil, fmt.Errorf("读目录失败: %w", err)
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue // 隐藏项不列
		}
		full := filepath.Join(abs, name)
		if e.IsDir() {
			out.Dirs = append(out.Dirs, DirEntry{Name: name, Path: full})
			continue
		}
		if !isImageFile(name) {
			continue
		}
		var size int64
		if info, err := e.Info(); err == nil {
			size = info.Size()
		}
		out.Files = append(out.Files, ImageEntry{Name: name, Path: full, Size: size})
	}
	sort.Slice(out.Dirs, func(i, j int) bool {
		return strings.ToLower(out.Dirs[i].Name) < strings.ToLower(out.Dirs[j].Name)
	})
	sort.Slice(out.Files, func(i, j int) bool {
		return strings.ToLower(out.Files[i].Name) < strings.ToLower(out.Files[j].Name)
	})
	return out, nil
}

// isImageFile 判断扩展名是不是我们认识的图片。
func isImageFile(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".bmp":
		return true
	}
	return false
}

// MakeAvatar 把本地图片做成 100×100 的头像 data URL（居中裁方 + cover 缩放 + PNG 编码）。
// 前端拿到的是 data URL，直接塞进 <img src>；纯 Go 侧做，不经浏览器（避免原生对话框）。
func (a *App) MakeAvatar(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", fmt.Errorf("没选图片")
	}
	fi, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("找不到图片: %w", err)
	}
	if fi.IsDir() {
		return "", fmt.Errorf("这是个目录，不是图片: %s", path)
	}
	if fi.Size() > avatarMaxBytes {
		return "", fmt.Errorf("图片太大了（%.1fMB > 20MB），换一张小点的", float64(fi.Size())/(1<<20))
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("打不开图片: %w", err)
	}
	defer f.Close()
	src, _, err := image.Decode(f)
	if err != nil {
		return "", fmt.Errorf("不认识的图片格式（支持 png / jpg / gif / bmp）: %w", err)
	}
	return avatarDataURL(src)
}

// ShrinkAvatarDataURL 把已有的 data URL 头像重新做成 100×100。
// 用途：老配置里可能存着用户直接传上来的原图（几百 KB），载入 / 保存时顺手压小。
func ShrinkAvatarDataURL(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	i := strings.Index(s, "base64,")
	if i < 0 {
		return "", fmt.Errorf("头像不是 data URL")
	}
	raw, err := base64.StdEncoding.DecodeString(s[i+len("base64,"):])
	if err != nil {
		return "", fmt.Errorf("头像解码失败: %w", err)
	}
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return "", fmt.Errorf("头像不是认识的图片: %w", err)
	}
	return avatarDataURL(src)
}

// avatarDataURL 把 img 居中裁成正方形、缩到 100×100、编成 PNG data URL。
func avatarDataURL(src image.Image) (string, error) {
	b := src.Bounds()
	if b.Dx() <= 0 || b.Dy() <= 0 {
		return "", fmt.Errorf("图片尺寸不对")
	}
	// 居中裁正方形（cover）：横向长的裁左右，纵向长的裁上下
	side := b.Dx()
	if b.Dy() < side {
		side = b.Dy()
	}
	ox := b.Min.X + (b.Dx()-side)/2
	oy := b.Min.Y + (b.Dy()-side)/2
	crop := image.Rect(ox, oy, ox+side, oy+side)

	dst := image.NewRGBA(image.Rect(0, 0, avatarSize, avatarSize))
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, crop, draw.Over, nil)

	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(&buf, dst); err != nil {
		return "", err
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}
