package service

import "math"

// TTFT 绝对阈值分档（毫秒）：与方案第四节的 S/A/B/C 对齐。
// 阈值对应普通推理等级、常规上下文，深度推理模型不适用这组默认值。
const (
	openAITTFTTierS = 3000.0  // ≤3s：极速
	openAITTFTTierA = 6000.0  // ≤6s：优质
	openAITTFTTierB = 10000.0 // ≤10s：普通
	// >10s 为 C 级（慢速）
)

// openAITTFTAbsolutePenaltyFactor 返回绝对阈值惩罚系数（0.3～1.0）。
// 叠加在相对 min-max 归一化上，防止全池变慢时慢账号被归一化到接近正常的分数。
//
//	S（≤3s）  → 1.0（无惩罚）
//	A（≤6s）  → 0.85
//	B（≤10s） → 0.65
//	C（>10s）  → 0.40
func openAITTFTAbsolutePenaltyFactor(ttftMs float64) float64 {
	switch {
	case ttftMs <= openAITTFTTierS:
		return 1.0
	case ttftMs <= openAITTFTTierA:
		return 0.85
	case ttftMs <= openAITTFTTierB:
		return 0.65
	default:
		return 0.40
	}
}

// openAITTFTTierInt 返回 TTFT 对应的分档整数（0=S, 1=A, 2=B, 3=C, 4=Unknown）。
// 数值越小越优先。
func openAITTFTTierInt(ttftMs float64) int {
	switch {
	case ttftMs <= openAITTFTTierS:
		return 0
	case ttftMs <= openAITTFTTierA:
		return 1
	case ttftMs <= openAITTFTTierB:
		return 2
	default:
		return 3
	}
}

// openAILegacyTTFTTier 从进程内统计读取账号的 TTFT 分档，供传统路径排序使用。
// 无样本时返回 2（B 级中性值），不奖励也不惩罚未知账号。
func openAILegacyTTFTTier(stats *openAIAccountRuntimeStats, accountID int64) int {
	if stats == nil || accountID <= 0 {
		return 2
	}
	_, ttft, hasTTFT := stats.snapshot(accountID)
	if !hasTTFT || math.IsNaN(ttft) || ttft <= 0 {
		return 2
	}
	return openAITTFTTierInt(ttft)
}
