// Package domain 定义库存域纯规则：预占/提交/释放状态与可售量约束。
package domain

// 预占状态。
const (
	ReservationReserved  = "reserved"
	ReservationCommitted = "committed"
	ReservationReleased  = "released"
)

// Available 可售量 = on_hand - reserved（下限 0）。
func Available(onHand, reserved int64) int64 {
	if onHand-reserved < 0 {
		return 0
	}
	return onHand - reserved
}

// CanReserve 是否可预占 quantity 件（并发安全由数据库原子条件更新最终裁决）。
func CanReserve(onHand, reserved, quantity int64) bool {
	if quantity <= 0 {
		return false
	}
	return Available(onHand, reserved) >= quantity
}

// CanAdjust 调整 on_hand 后是否仍满足 reserved <= on_hand >= 0。
func CanAdjust(onHand, reserved, delta int64) bool {
	next := onHand + delta
	return next >= 0 && next >= reserved
}

// ValidTransition 预占状态迁移是否合法：reserved → committed | released。
func ValidTransition(from, to string) bool {
	if from != ReservationReserved {
		return false
	}
	return to == ReservationCommitted || to == ReservationReleased
}
