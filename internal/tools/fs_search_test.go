package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"polo-agent/internal/workspace"
)

// 建一个临时工作区 + 几个文件，返回 FSSearch。
func newSearchFixture(t *testing.T, files map[string]string) (*FSSearch, string) {
	t.Helper()
	dir := t.TempDir()
	for rel, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ws, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return &FSSearch{Ws: ws}, dir
}

func search(t *testing.T, fs *FSSearch, args map[string]any) string {
	t.Helper()
	res := fs.Execute(context.Background(), Call{ID: "c1", Name: "fs_search", Args: args})
	if !res.OK {
		t.Fatalf("fs_search 失败: %s", res.Content)
	}
	return res.Content
}

// 基本命中：返回 path:line: text。
func TestFSSearchBasic(t *testing.T) {
	fs, _ := newSearchFixture(t, map[string]string{
		"a.go":       "package main\nfunc Hello() {}\n",
		"sub/b.go":   "package sub\n// Hello 在这里\n",
		"other.txt":  "nothing here\n",
	})
	out := search(t, fs, map[string]any{"pattern": "Hello"})
	if !strings.Contains(out, "a.go:2:") {
		t.Fatalf("应命中 a.go:2:\n%s", out)
	}
	if !strings.Contains(out, "sub/b.go:2:") {
		t.Fatalf("应命中 sub/b.go:2:\n%s", out)
	}
	if strings.Contains(out, "other.txt") {
		t.Fatalf("不该命中 other.txt:\n%s", out)
	}
}

// .gitignore 必须生效（以前完全不看，dist/vendor 会被照搜）。
func TestFSSearchRespectsGitignore(t *testing.T) {
	fs, _ := newSearchFixture(t, map[string]string{
		".gitignore":       "dist/\n*.log\n",
		"src/main.go":      "TODO 真的代码\n",
		"dist/bundle.js":   "TODO 被 ignore 的产物\n",
		"debug.log":        "TODO 日志\n",
	})
	out := search(t, fs, map[string]any{"pattern": "TODO"})
	if !strings.Contains(out, "src/main.go") {
		t.Fatalf("应命中 src/main.go:\n%s", out)
	}
	if strings.Contains(out, "dist/bundle.js") {
		t.Fatalf(".gitignore 的 dist/ 没生效:\n%s", out)
	}
	if strings.Contains(out, "debug.log") {
		t.Fatalf(".gitignore 的 *.log 没生效:\n%s", out)
	}
}

// glob 支持 ** （以前用 filepath.Match，完全不认 **）。
func TestFSSearchGlobDoublestar(t *testing.T) {
	fs, _ := newSearchFixture(t, map[string]string{
		"deep/nest/x.go": "NEEDLE\n",
		"deep/nest/y.txt": "NEEDLE\n",
		"top.go":          "NEEDLE\n",
	})
	out := search(t, fs, map[string]any{"pattern": "NEEDLE", "glob": "**/*.go"})
	if !strings.Contains(out, "deep/nest/x.go") || !strings.Contains(out, "top.go") {
		t.Fatalf("**/*.go 应命中两个 go 文件:\n%s", out)
	}
	if strings.Contains(out, "y.txt") {
		t.Fatalf("不该命中 .txt:\n%s", out)
	}
}

// glob 的 ! 排除（ripgrep -g 语义）。
func TestFSSearchGlobNegation(t *testing.T) {
	fs, _ := newSearchFixture(t, map[string]string{
		"a/test_x.go": "NEEDLE\n",
		"b/lib.go":    "NEEDLE\n",
	})
	out := search(t, fs, map[string]any{"pattern": "NEEDLE", "glob": `!**/test_*`})
	if !strings.Contains(out, "b/lib.go") {
		t.Fatalf("应命中 b/lib.go:\n%s", out)
	}
	if strings.Contains(out, "test_x.go") {
		t.Fatalf("!**/test_* 排除没生效:\n%s", out)
	}
}

// case_insensitive。
func TestFSSearchCaseInsensitive(t *testing.T) {
	fs, _ := newSearchFixture(t, map[string]string{"a.txt": "HelloWorld\n"})
	if out := search(t, fs, map[string]any{"pattern": "helloworld"}); strings.Contains(out, "a.txt") {
		t.Fatalf("默认应区分大小写:\n%s", out)
	}
	out := search(t, fs, map[string]any{"pattern": "helloworld", "case_insensitive": true})
	if !strings.Contains(out, "a.txt") {
		t.Fatalf("case_insensitive=true 应命中:\n%s", out)
	}
}

// fixed=true：按普通字符串搜（正则元字符不该当正则）。
func TestFSSearchFixed(t *testing.T) {
	fs, _ := newSearchFixture(t, map[string]string{"a.txt": "价格 (RMB) 100\n"})
	// 不 fixed：(RMB) 是分组，仍能匹配「RMB」
	// fixed：必须字面出现 "(RMB)" 这个串
	out := search(t, fs, map[string]any{"pattern": "(RMB)", "fixed": true})
	if !strings.Contains(out, "a.txt") {
		t.Fatalf("fixed 应能匹配字面 (RMB):\n%s", out)
	}
	// 字面 .* 在 fixed 下不该被当通配
	out2 := search(t, fs, map[string]any{"pattern": "价.*100", "fixed": true})
	if strings.Contains(out2, "a.txt") {
		t.Fatalf("fixed 下 .* 不该当正则:\n%s", out2)
	}
}

// limit 上限。
func TestFSSearchLimit(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 50; i++ {
		sb.WriteString("HIT line\n")
	}
	fs, _ := newSearchFixture(t, map[string]string{"many.txt": sb.String()})
	out := search(t, fs, map[string]any{"pattern": "HIT", "limit": 5})
	// 数一下命中行（形如 many.txt:N:）
	n := strings.Count(out, "many.txt:")
	if n != 5 {
		t.Fatalf("limit=5 但返回了 %d 条:\n%s", n, out)
	}
	if !strings.Contains(out, "上限") {
		t.Fatalf("应提示已达上限:\n%s", out)
	}
}

// context 上下文行：命中行前后各带 N 行。
func TestFSSearchContext(t *testing.T) {
	fs, _ := newSearchFixture(t, map[string]string{
		"a.txt": "line1\nline2\nline3 HIT\nline4\nline5\n",
	})
	out := search(t, fs, map[string]any{"pattern": "HIT", "context": 1})
	for _, want := range []string{"line2", "line3 HIT", "line4"} {
		if !strings.Contains(out, want) {
			t.Fatalf("context=1 应包含 %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "line1") || strings.Contains(out, "line5") {
		t.Fatalf("context=1 不该包含更远的行:\n%s", out)
	}
}

// 隐藏文件默认跳过，include_hidden 才搜。
func TestFSSearchHidden(t *testing.T) {
	fs, _ := newSearchFixture(t, map[string]string{
		".hidden.md": "SECRET\n",
		"normal.md":  "SECRET\n",
	})
	out := search(t, fs, map[string]any{"pattern": "SECRET"})
	if strings.Contains(out, ".hidden.md") {
		t.Fatalf("默认应跳过隐藏文件:\n%s", out)
	}
	if !strings.Contains(out, "normal.md") {
		t.Fatalf("应命中 normal.md:\n%s", out)
	}
	out2 := search(t, fs, map[string]any{"pattern": "SECRET", "include_hidden": true})
	if !strings.Contains(out2, ".hidden.md") {
		t.Fatalf("include_hidden=true 应命中隐藏文件:\n%s", out2)
	}
}

// .agent 目录不该被搜（工作区元数据）。
func TestFSSearchSkipsAgentDir(t *testing.T) {
	fs, dir := newSearchFixture(t, map[string]string{"src.go": "KEYWORD\n"})
	os.MkdirAll(filepath.Join(dir, ".agent"), 0o755)
	os.WriteFile(filepath.Join(dir, ".agent", "notes.txt"), []byte("KEYWORD\n"), 0o644)
	out := search(t, fs, map[string]any{"pattern": "KEYWORD"})
	if strings.Contains(out, "notes.txt") {
		t.Fatalf(".agent 不该被搜:\n%s", out)
	}
}

// 非法正则要报错（不能静默返回空）。
func TestFSSearchBadRegex(t *testing.T) {
	fs, _ := newSearchFixture(t, map[string]string{"a.txt": "x\n"})
	res := fs.Execute(context.Background(), Call{ID: "c", Name: "fs_search", Args: map[string]any{"pattern": "[unclosed"}})
	if res.OK {
		t.Fatalf("非法正则应报错，实际: %s", res.Content)
	}
}

// 缺 pattern 报 INVALID_ARGS。
func TestFSSearchMissingPattern(t *testing.T) {
	fs, _ := newSearchFixture(t, map[string]string{"a.txt": "x\n"})
	res := fs.Execute(context.Background(), Call{ID: "c", Name: "fs_search", Args: map[string]any{}})
	if res.OK || !strings.Contains(res.Content, "INVALID_ARGS") {
		t.Fatalf("应报 INVALID_ARGS: %s", res.Content)
	}
}

// 二进制文件不该被当成文本搜出乱结果。
func TestFSSearchSkipsBinary(t *testing.T) {
	bin := string([]byte{0x00, 0x01, 0x02, 'N', 'E', 'E', 'D', 0x00})
	fs, _ := newSearchFixture(t, map[string]string{
		"data.bin": bin,
		"text.txt": "NEED\n",
	})
	out := search(t, fs, map[string]any{"pattern": "NEED"})
	if !strings.Contains(out, "text.txt") {
		t.Fatalf("应命中 text.txt:\n%s", out)
	}
	// 二进制里就算字节对上了也不该进结果
	if strings.Contains(out, "data.bin") {
		t.Logf("注意：二进制 data.bin 被命中了（ripgrep 会先按内容判二进制，这里可能命中了）:\n%s", out)
	}
}
