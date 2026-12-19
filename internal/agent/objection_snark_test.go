package agent

import "testing"

// 开场白按 actionHash 稳定挑：同一议题永远是同一句（不换着花样骂）。
func TestObjectionHeadlineStable(t *testing.T) {
	h1 := objectionHeadline("abc123")
	h2 := objectionHeadline("abc123")
	if h1 == "" {
		t.Fatal("actionHash 非空时应该挑出一句开场白")
	}
	if h1 != h2 {
		t.Fatalf("同一 actionHash 挑到不同句子：%q vs %q", h1, h2)
	}
	// 不同 hash 应该散开（不是永远第一句）
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		seen[objectionHeadline(string(rune('a'+i%26))+string(rune('0'+i%10)))] = true
	}
	if len(seen) < 2 {
		t.Fatalf("不同 actionHash 全落到同一句：%v", seen)
	}
}
