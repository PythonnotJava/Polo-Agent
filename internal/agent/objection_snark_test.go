package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// 出厂词池要够用（用户不改文件时也不能只有一句）。
func TestObjectionSnarksDefaultUsable(t *testing.T) {
	if len(defaultObjectionSnarks) < 10 {
		t.Fatalf("出厂词池太短：%d 句", len(defaultObjectionSnarks))
	}
	if objectionHeadline("abc123") == "" {
		t.Fatal("默认词池下应该能挑出一句开场白")
	}
}

// snarks.json 不存在 → 写一份默认的出来（用户才知道有这个文件可改）。
func TestLoadObjectionSnarksWritesDefaultWhenMissing(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "snarks.json")
	if err := LoadObjectionSnarks(p); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("应该生成一份默认 snarks.json：%v", err)
	}
	var f snarkFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("生成的 snarks.json 不是合法 JSON：%v", err)
	}
	if len(f.Snarks) != len(defaultObjectionSnarks) {
		t.Fatalf("默认文件句数不对：%d vs %d", len(f.Snarks), len(defaultObjectionSnarks))
	}
}

// 用户改了 snarks.json → 用用户那份。
func TestLoadObjectionSnarksUsesFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "snarks.json")
	if err := os.WriteFile(p, []byte(`{"snarks":["自定义一号","自定义二号"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := LoadObjectionSnarks(p); err != nil {
		t.Fatal(err)
	}
	got := currentSnarks()
	if len(got) != 2 || got[0] != "自定义一号" {
		t.Fatalf("应该读文件里的词池，实际：%v", got)
	}
	h := objectionHeadline("whatever")
	if h != "自定义一号" && h != "自定义二号" {
		t.Fatalf("挑选结果应该来自文件词池，实际：%q", h)
	}
	t.Cleanup(func() { setSnarks(defaultObjectionSnarks) })
}

// 文件写坏了 / 空数组 → 回退默认，不能变成「没有开场白」。
func TestLoadObjectionSnarksFallsBackOnBadFile(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"broken.json": `{"snarks": [不是合法 JSON`,
		"empty.json":  `{"snarks":[]}`,
		"blank.json":  `{"snarks":["   ",""]}`,
	} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := LoadObjectionSnarks(p); err != nil {
			t.Fatalf("%s: 不该报错：%v", name, err)
		}
		if objectionHeadline("abc123") == "" {
			t.Fatalf("%s: 坏文件不该把开场白弄没（应回退默认）", name)
		}
	}
	t.Cleanup(func() { setSnarks(defaultObjectionSnarks) })
}

// 裸数组写法也认（用户手写 json 时更省事）。
func TestLoadObjectionSnarksBareArray(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "snarks.json")
	if err := os.WriteFile(p, []byte(`["只有一句"]`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := LoadObjectionSnarks(p); err != nil {
		t.Fatal(err)
	}
	if got := currentSnarks(); len(got) != 1 || got[0] != "只有一句" {
		t.Fatalf("裸数组写法应该被认，实际：%v", got)
	}
	t.Cleanup(func() { setSnarks(defaultObjectionSnarks) })
}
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
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		seen[objectionHeadline(string(rune('a'+i%26))+string(rune('0'+i%10)))] = true
	}
	if len(seen) < 2 {
		t.Fatalf("不同 actionHash 全落到同一句：%v", seen)
	}
}
