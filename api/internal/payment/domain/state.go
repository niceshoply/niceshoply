// Package domain 定义支付与退款域纯规则：支付单状态机、退款状态机、退款金额校验与分摊。
package domain

import "niceshoply/api/internal/platform/apperr"

// 支付单状态。
const (
	PaymentCreated   = "created"
	PaymentPending   = "pending"
	PaymentSucceeded = "succeeded"
	PaymentFailed    = "failed"
	PaymentExpired   = "expired"
)

// 退款单状态。
const (
	RefundRequested  = "requested"
	RefundProcessing = "processing"
	RefundSucceeded  = "succeeded"
	RefundFailed     = "failed"
	RefundRejected   = "rejected"
)

// CanTransitionPayment 支付单状态机：created → pending → succeeded | failed | expired。
func CanTransitionPayment(from, to string) bool {
	switch from {
	case PaymentCreated:
		return to == PaymentPending || to == PaymentFailed || to == PaymentExpired
	case PaymentPending:
		return to == PaymentSucceeded || to == PaymentFailed || to == PaymentExpired
	}
	return false
}

// CanTransitionRefund 退款单状态机：requested → processing → succeeded | failed；requested → rejected。
func CanTransitionRefund(from, to string) bool {
	switch from {
	case RefundRequested:
		return to == RefundProcessing || to == RefundRejected || to == RefundSucceeded || to == RefundFailed
	case RefundProcessing:
		return to == RefundSucceeded || to == RefundFailed
	}
	return false
}

// CheckRefundable 校验退款金额：>0 且 已退 + 处理中 + 本次 ≤ 订单总额（防止超额退款）。
func CheckRefundable(orderTotalMinor, refundedMinor, pendingMinor, amountMinor int64) error {
	if amountMinor <= 0 {
		return apperr.New(apperr.CodeOutOfRange, "refund amount must be greater than zero")
	}
	if refundedMinor < 0 || pendingMinor < 0 {
		return apperr.New(apperr.CodeConflictState, "refund state inconsistent")
	}
	if refundedMinor+pendingMinor+amountMinor > orderTotalMinor {
		return apperr.New(apperr.CodeOutOfRange, "refund amount exceeds refundable balance")
	}
	return nil
}

// ItemShare 分摊输入项。
type ItemShare struct {
	OrderItemID string
	LineTotal   int64
}

// Allocation 分摊结果。
type Allocation struct {
	OrderItemID string `json:"order_item_id"`
	AmountMinor int64  `json:"amount_minor"`
}

// Allocate 按订单项金额占比分摊退款金额（最大余数法：最后一项承担舍入差额，保证合计精确等于退款金额）。
func Allocate(amountMinor int64, totalMinor int64, items []ItemShare) []Allocation {
	out := make([]Allocation, 0, len(items))
	if len(items) == 0 || amountMinor <= 0 {
		return out
	}
	if totalMinor <= 0 {
		totalMinor = 1
	}
	var allocated int64
	for i, it := range items {
		var share int64
		if i == len(items)-1 {
			share = amountMinor - allocated
		} else {
			share = amountMinor * it.LineTotal / totalMinor
		}
		if share < 0 {
			share = 0
		}
		allocated += share
		out = append(out, Allocation{OrderItemID: it.OrderItemID, AmountMinor: share})
	}
	return out
}
