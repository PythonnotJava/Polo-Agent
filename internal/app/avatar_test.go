package app

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 造一张 w×h 的纯色测试图（中间画个不同颜色的方块，方便看裁剪位置）。
func writeTestPNG(t *testing.T, dir string, name string, w, h int) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{200, 30, 30, 255})
		}
	}
	// 正中间 1/3 涂蓝，居中裁剪的话它一定在中心
	cx, cy := w/2, h/2
	r := w / 6
	if h/6 < r {
		r = h / 6
	}
	for y := cy - r; y < cy+r; y++ {
		for x := cx - r; x < cx+r; x++ {
			img.Set(x, y, color.RGBA{30, 30, 200, 255})
		}
	}
	p := filepath.Join(dir, name)
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	return p
}

// 核心断言：不管原图多大、是不是方形，产出必须是 100×100 的 PNG data URL。
func TestMakeAvatarProduces100x100PNG(t *testing.T) {
	dir := t.TempDir()
	a := &App{}
	cases := []struct {
		name string
		w, h int
	}{
		{"wide.png", 1600, 400},  // 横向长条 → 居中裁方
		{"tall.png", 300, 1200},  // 纵向长条
		{"square.png", 512, 512}, // 正方
		{"huge.png", 3000, 2000}, // 超大图
		{"tiny.png", 24, 24},     // 比头像还小（放大）
		{"odd.png", 101, 77},     // 奇数尺寸
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := writeTestPNG(t, dir, c.name, c.w, c.h)
			got, err := a.MakeAvatar(p)
			if err != nil {
				t.Fatalf("MakeAvatar: %v", err)
			}
			if !strings.HasPrefix(got, "data:image/png;base64,") {
				t.Fatalf("不是 PNG data URL: %.60s", got)
			}
			raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(got, "data:image/png;base64,"))
			if err != nil {
				t.Fatalf("base64 解码失败: %v", err)
			}
			img, err := png.Decode(bytes.NewReader(raw))
			if err != nil {
				t.Fatalf("PNG 解码失败: %v", err)
			}
			if b := img.Bounds(); b.Dx() != 100 || b.Dy() != 100 {
				t.Fatalf("尺寸应为 100x100，实际 %dx%d", b.Dx(), b.Dy())
			}
			// 居中裁剪：中心像素应是蓝色（说明裁的是中间那块，不是左上角）
			r, g, bl, _ := img.At(50, 50).RGBA()
			if !(bl > r && bl > g) {
				t.Fatalf("中心像素不是蓝色，裁剪可能没居中: r=%d g=%d b=%d", r>>8, g>>8, bl>>8)
			}
			t.Logf("%s: %d bytes", c.name, len(raw))
		})
	}
}

// 头像要省占用：一张 3000×2000 的图（原 PNG 可能几百 KB）压完必须很小。
func TestAvatarIsSmall(t *testing.T) {
	dir := t.TempDir()
	p := writeTestPNG(t, dir, "big.png", 3000, 2000)
	fi, _ := os.Stat(p)
	got, err := (&App{}).MakeAvatar(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("原图 %d bytes → 头像 data URL %d bytes", fi.Size(), len(got))
	if len(got) > 24*1024 {
		t.Fatalf("头像太大了（%d bytes），100×100 PNG 不该超过 24KB", len(got))
	}
}

// 老配置里的原图 data URL，保存时也要被压成 100×100。
func TestShrinkAvatarDataURL(t *testing.T) {
	dir := t.TempDir()
	p := writeTestPNG(t, dir, "old.png", 800, 600)
	raw, _ := os.ReadFile(p)
	old := "data:image/png;base64," + base64.StdEncoding.EncodeToString(raw)

	got, err := ShrinkAvatarDataURL(old)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) >= len(old) {
		t.Fatalf("没变小: %d → %d", len(old), len(got))
	}
	t.Logf("%d → %d bytes", len(old), len(got))
}

// 空头像 / 坏输入的行为。
func TestAvatarEdgeCases(t *testing.T) {
	a := &App{}
	if got, err := ShrinkAvatarDataURL(""); err != nil || got != "" {
		t.Fatalf("空串应原样返回: %q %v", got, err)
	}
	if _, err := a.MakeAvatar(""); err == nil {
		t.Fatal("空路径应报错")
	}
	if _, err := a.MakeAvatar(filepath.Join(t.TempDir(), "不存在.png")); err == nil {
		t.Fatal("不存在的文件应报错")
	}
	if _, err := a.MakeAvatar(t.TempDir()); err == nil {
		t.Fatal("传目录应报错")
	}
	// 不是图片的文件（扩展名对但内容是文本）
	dir := t.TempDir()
	bad := filepath.Join(dir, "fake.png")
	os.WriteFile(bad, []byte("this is not a png"), 0o644)
	if _, err := a.MakeAvatar(bad); err == nil {
		t.Fatal("坏图片应报错")
	}
	if _, err := ShrinkAvatarDataURL("not-a-data-url"); err == nil {
		t.Fatal("非 data URL 应报错")
	}
}
