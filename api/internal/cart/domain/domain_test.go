// spec: UC-CART-001
package domain

import "testing"

func TestQuantityMergeAndValidation(t *testing.T) {
	if !ValidQuantity(1) || !ValidQuantity(MaxQuantity) {
		t.Fatal("valid quantity rejected")
	}
	for _, q := range []int{0, -1, MaxQuantity + 1} {
		if ValidQuantity(q) {
			t.Fatalf("invalid quantity accepted: %d", q)
		}
	}
	if got := MergeQuantity(2, 1); got != 3 {
		t.Fatalf("merge = %d", got)
	}
	// 合并结果不超过 MaxQuantity（不丢行、不溢出）
	if got := MergeQuantity(900, 500); got != MaxQuantity {
		t.Fatalf("merge cap = %d", got)
	}
	if got := MergeQuantity(0, 0); got != 0 {
		t.Fatalf("merge zero = %d", got)
	}
	// 行键包含 SKU 与选项规范化键（同 SKU 不同选项不合并）
	if LineKey("sku1", "aaa") == LineKey("sku1", "bbb") || LineKey("sku1", "aaa") != LineKey("sku1", "aaa") {
		t.Fatal("line key must distinguish option snapshots")
	}
}
