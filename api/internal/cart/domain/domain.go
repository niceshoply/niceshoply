// Package domain 定义购物车纯规则（数量上限、合并规则）。
package domain

// MaxQuantity 单行最大数量。
const MaxQuantity = 999

// ValidQuantity 数量是否合法（1..999）。
func ValidQuantity(q int) bool { return q >= 1 && q <= MaxQuantity }

// MergeQuantity 合并数量：相加后不超过上限，不丢失已有数量。
func MergeQuantity(existing, incoming int) int {
	if existing < 0 {
		existing = 0
	}
	if incoming < 0 {
		incoming = 0
	}
	sum := existing + incoming
	if sum > MaxQuantity {
		return MaxQuantity
	}
	return sum
}

// LineKey 合并键：SKU + 选项规范化键。
func LineKey(skuID, optionsKey string) string { return skuID + "|" + optionsKey }
