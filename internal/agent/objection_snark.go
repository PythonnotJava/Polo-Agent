package agent

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// defaultObjectionSnarks 是反驳卡最前面那句高亮开场白的出厂词池。
// 用户可以在应用级配置目录的 snarks.json 里改（见 LoadObjectionSnarks）。
var defaultObjectionSnarks = []string{
	"你TMD是SB吧",
	"你个SB",
	"谁教你怎么做的，你个SB",
	"你这脑子是怎么长的，SB",
	"你TMD在想什么，SB",
	"谁教你的？SB",
	"SB吧你，这么明显的坑",
	"你TMD是不是SB，这也敢提",
	"你是不是SB，这都想得出来",
	"SB，别搞了",
	"你TMD，这不明显是坑吗",
	"谁教你的，这么干要出事的，SB",
	"SB，动之前先看一眼行不行",
	"你TMD脑子呢，SB",
	"这也敢提？SB",
	"SB，你知道自己在干什么吗",
	"这就是你的想法？SB",
	"你TMD别闹了，SB",
	"SB，这不是找死吗",
	"谁教你这么用的？SB",
	"你个SB，改完再说不行吗",
	"SB，早就跟你说了别碰这个",
	"你TMD是不是没脑子，SB",
	"SB吧，这么低级的错也犯",
}

// snarkFile 是 snarks.json 的结构。未知字段（比如说明用的 _comment）会被忽略。
type snarkFile struct {
	Snarks []string `json:"snarks"`
}

var (
	snarkMu         sync.RWMutex
	objectionSnarks = append([]string(nil), defaultObjectionSnarks...)
)

var snarkOnce sync.Once

// EnsureObjectionSnarks 在进程启动时把 snarks.json 读进内存（整个进程只读一次）。
// 之后反驳卡用的一直是内存里这份，不再碰磁盘。
func EnsureObjectionSnarks(path string) {
	snarkOnce.Do(func() { _ = LoadObjectionSnarks(path) })
}

// ResetObjectionSnarksForTest 只给测试用：把「进程内只读一次」的门闩复位，
// 好让测试能以隔离的配置目录重新走一遍启动加载。
func ResetObjectionSnarksForTest() {
	snarkOnce = sync.Once{}
	setSnarks(defaultObjectionSnarks)
}

// LoadObjectionSnarks 把 snarks.json 读进内存（进程启动时调一次，之后一直用内存里这份）。
//
//   - 文件不存在：写一份默认的出来（方便用户改），内存里先用默认词池。
//   - 文件在但解析失败 / 一句都没有：回退默认，不静默变成「没有开场白」。
//   - 支持两种写法：{"snarks":["..."]} 或裸数组 ["..."]。
func LoadObjectionSnarks(path string) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			_ = writeSnarkFile(path, defaultObjectionSnarks)
			setSnarks(defaultObjectionSnarks)
			return nil
		}
		return err
	}
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}) // 记事本会写 BOM
	var list []string
	var f snarkFile
	if json.Unmarshal(raw, &f) == nil {
		list = f.Snarks
	} else if json.Unmarshal(raw, &list) != nil {
		// 两种写法都不对：保留默认，别把卡片变成空高亮
		setSnarks(defaultObjectionSnarks)
		return nil
	}
	list = cleanSnarks(list)
	if len(list) == 0 {
		setSnarks(defaultObjectionSnarks)
		return nil
	}
	setSnarks(list)
	return nil
}

// cleanSnarks 去掉空行与首尾空白（用户在文件里手写时容易带上）。
func cleanSnarks(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if t := strings.TrimSpace(s); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// writeSnarkFile 原子写一份默认 snarks.json（.tmp + rename）。
func writeSnarkFile(path string, list []string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(snarkFile{
		Snarks: list,
		}, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// setSnarks 换掉内存里那份词池。
func setSnarks(list []string) {
	snarkMu.Lock()
	objectionSnarks = append([]string(nil), list...)
	snarkMu.Unlock()
}

// currentSnarks 返回内存里的词池副本。
func currentSnarks() []string {
	snarkMu.RLock()
	defer snarkMu.RUnlock()
	out := make([]string, len(objectionSnarks))
	copy(out, objectionSnarks)
	return out
}

// objectionHeadline 按 actionHash 稳定挑一句开场白。
func objectionHeadline(actionHash string) string {
	list := currentSnarks()
	if len(list) == 0 {
		return ""
	}
	sum := sha256.Sum256([]byte(actionHash))
	return list[int(sum[0])%len(list)]
}
