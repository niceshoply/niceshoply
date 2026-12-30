// Package domain 定义订单域纯状态机：order_status / payment_status / fulfillment_status / refund_status 合法迁移。
package domain

// 订单主状态（严格 6 值，不含任何退款态）。
const (
	OrderPendingPayment = "pending_payment"
	OrderPaid           = "paid"
	OrderProcessing     = "processing"
	OrderFulfilled      = "fulfilled"
	OrderCompleted      = "completed"
	OrderCancelled      = "cancelled"
)

// 支付状态。
const (
	PayUnpaid            = "unpaid"
	PayPending           = "pending"
	PaySucceeded         = "succeeded"
	PayFailed            = "failed"
	PayExpired           = "expired"
	PayPartiallyRefunded = "partially_refunded"
	PayRefunded          = "refunded"
)

// 履约状态。
const (
	FulUnfulfilled        = "unfulfilled"
	FulPartiallyFulfilled = "partially_fulfilled"
	FulFulfilled          = "fulfilled"
)

// 订单退款汇总状态。
const (
	RefundNone              = "none"
	RefundRequested         = "requested"
	RefundProcessing        = "processing"
	RefundPartiallyRefunded = "partially_refunded"
	RefundRefunded          = "refunded"
	RefundFailed            = "failed"
)

// 订单主状态迁移表（文档 4.1）。
//
//	pending_payment → paid | cancelled
//	paid → processing | fulfilled
//	processing → fulfilled
//	fulfilled → completed
func CanTransitionOrder(from, to string) bool {
	switch from {
	case OrderPendingPayment:
		return to == OrderPaid || to == OrderCancelled
	case OrderPaid:
		return to == OrderProcessing || to == OrderFulfilled
	case OrderProcessing:
		return to == OrderFulfilled
	case OrderFulfilled:
		return to == OrderCompleted
	}
	return false
}

// CanTransitionPaymentStatus 支付状态迁移表（文档 4.2）。
func CanTransitionPaymentStatus(from, to string) bool {
	switch from {
	case PayUnpaid:
		return to == PayPending || to == PaySucceeded
	case PayPending:
		return to == PaySucceeded || to == PayFailed || to == PayExpired
	case PaySucceeded:
		return to == PayPartiallyRefunded || to == PayRefunded
	case PayPartiallyRefunded:
		return to == PayPartiallyRefunded || to == PayRefunded
	}
	return false
}

// CanCancelOrder 只有待支付订单可直接取消（已支付需走退款流程）。
func CanCancelOrder(status string) bool { return status == OrderPendingPayment }

// CanConfirmReceipt 仅已履约（发货）订单可确认收货。
func CanConfirmReceipt(status string) bool { return status == OrderFulfilled }

// CanShip 已支付或处理中的订单可发货。
func CanShip(status string) bool { return status == OrderPaid || status == OrderProcessing }

// NextFulfillmentStatus 根据已发货订单项数与总项数计算履约状态。
func NextFulfillmentStatus(shippedItems, totalItems int) string {
	if totalItems > 0 && shippedItems >= totalItems {
		return FulFulfilled
	}
	if shippedItems > 0 {
		return FulPartiallyFulfilled
	}
	return FulUnfulfilled
}

// NextRefundSummary 根据累计成功退款金额计算支付/退款汇总状态。
func NextRefundSummary(totalMinor, refundedMinor int64) string {
	if refundedMinor <= 0 {
		return ""
	}
	if refundedMinor >= totalMinor {
		return "refunded"
	}
	return "partially_refunded"
}
