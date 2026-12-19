package agent

import "crypto/sha256"

// objectionSnarks 是反驳卡最前面那句高亮开场白。
// 语气就是 Polo 的语气：先骂一句，再说理。同一 actionHash 永远挑到同一句
// （按 hash 取模，稳定、可复现），所以同一议题被重复提出时不会换着花样骂。
var objectionSnarks = []string{
	"你TMD是SB吧",
	"你个SB",
	"谁教你怎么做的，你个SB",
	"你这脑子是怎么长的，SB",
	"你TMD在想什么，SB",
	"谁教你的？SB",
	"SB吧你，这么明显的坑",
	"你TMD是不是SB，这也敢提",
}

// objectionHeadline 按 actionHash 稳定挑一句开场白。
func objectionHeadline(actionHash string) string {
	if len(objectionSnarks) == 0 {
		return ""
	}
	sum := sha256.Sum256([]byte(actionHash))
	return objectionSnarks[int(sum[0])%len(objectionSnarks)]
}
