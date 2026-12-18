package app

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 真实照片会有大量细节 → PNG 压不小。这里造一张噪声图 + 存成 jpeg，验两件事：
//   1) jpeg 解码路径能走通
//   2) 输出仍是 100×100，且大小仍可接受（照片类头像最坏情况）
func TestAvatarFromNoisyJPEG(t *testing.T) {
	dir := t.TempDir()
	const w, h = 1200, 900
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	rng := rand.New(rand.NewSource(42))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			// 平滑渐变 + 噪声：模拟照片里的细节
			v := uint8((x*255/w + y*255/h) / 2)
			n := uint8(rng.Intn(40))
			img.Set(x, y, color.RGBA{v + n, v, 255 - v, 255})
		}
	}
	p := filepath.Join(dir, "photo.jpg")
	f, _ := os.Create(p)
	if err := jpeg.Encode(f, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	f.Close()

	fi, _ := os.Stat(p)
	got, err := (&App{}).MakeAvatar(p)
	if err != nil {
		t.Fatalf("jpeg 头像失败: %v", err)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(got, "data:image/png;base64,"))
	if err != nil {
		t.Fatalf("base64 解码失败: %v", err)
	}
	// 输入是 JPEG，输出必须统一是 PNG（前端只认 data URL，格式无所谓但得能解）
	img2, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("输出不是 PNG: %v", err)
	}
	if b := img2.Bounds(); b.Dx() != 100 || b.Dy() != 100 {
		t.Fatalf("尺寸应为 100x100，实际 %dx%d", b.Dx(), b.Dy())
	}
	t.Logf("jpeg 原图 %d bytes → 头像 data URL %d bytes", fi.Size(), len(got))
	if len(got) > 40*1024 {
		t.Fatalf("噪点照片头像过大: %d bytes", len(got))
	}
}
