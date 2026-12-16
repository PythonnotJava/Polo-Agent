package agent

// 黄金集评测的阈值（脚本 scripts/eval-3r 会用同一组数字）。
const (
	// GoldenNegFalsePositiveMax 是负例误触发率上限（不该问却问了）。
	GoldenNegFalsePositiveMax = 0.10
	// GoldenPosMissMax 是正例漏触发率上限（该问却没问）。
	GoldenPosMissMax = 0.20
)
