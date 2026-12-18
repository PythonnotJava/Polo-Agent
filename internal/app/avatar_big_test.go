package app

import (
	"image"
	"image/color"
	"image/png"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 端到端：自己造一张 2400×1600 的满噪声图（最难压的那类），验最坏情况的体积和耗时。
func TestAvatarBigNoisyPNG(t *testing.T) {
	dir := t.TempDir()
	const w, h = 2400, 1600
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	rng := rand.New(rand.NewSource(7))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(rng.Intn(256)), uint8(rng.Intn(256)), uint8(rng.Intn(256)), 255})
		}
	}
	p := filepath.Join(dir, "noise.png")
	f, _ := os.Create(p)
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	f.Close()
	fi, _ := os.Stat(p)

	got, err := (&App{}).MakeAvatar(p)
	if err != nil {
		t.Fatalf("大图失败: %v", err)
	}
	t.Logf("原图 %.1fMB → data URL %d bytes（省 %.0f 倍）", float64(fi.Size())/(1<<20), len(got), float64(fi.Size())/float64(len(got)))
	if !strings.HasPrefix(got, "data:image/png;base64,") {
		t.Fatalf("不是 PNG data URL")
	}
	// 最坏情况（满噪声）也只能十几到二十几 KB —— 上限给 40KB 留余量
	if len(got) > 40*1024 {
		t.Fatalf("噪点图头像过大: %d bytes", len(got))
	}
}
