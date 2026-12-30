// spec: UC-ORD-004, UC-RF-002
package domain

import "testing"

func TestOrderStateMachine(t *testing.T) {
	allowed := [][2]string{
		{OrderPendingPayment, OrderPaid},
		{OrderPendingPayment, OrderCancelled},
		{OrderPaid, OrderProcessing},
		{OrderPaid, OrderFulfilled},
		{OrderProcessing, OrderFulfilled},
		{OrderFulfilled, OrderCompleted},
	}
	for _, p := range allowed {
		if !CanTransitionOrder(p[0], p[1]) {
			t.Fatalf("transition %s→%s should be allowed", p[0], p[1])
		}
	}
	forbidden := [][2]string{
		{OrderPendingPayment, OrderFulfilled},
		{OrderPendingPayment, OrderCompleted},
		{OrderPaid, OrderCancelled}, // 已支付不能直接取消，需走退款
		{OrderPaid, OrderCompleted},
		{OrderProcessing, OrderCancelled},
		{OrderFulfilled, OrderCancelled},
		{OrderCompleted, OrderCancelled},
		{OrderCancelled, OrderPaid},
	}
	for _, p := range forbidden {
		if CanTransitionOrder(p[0], p[1]) {
			t.Fatalf("transition %s→%s must be forbidden", p[0], p[1])
		}
	}
	if !CanCancelOrder(OrderPendingPayment) || CanCancelOrder(OrderPaid) || CanCancelOrder(OrderFulfilled) {
		t.Fatal("only pending_payment orders may be cancelled directly")
	}
	if !CanConfirmReceipt(OrderFulfilled) || CanConfirmReceipt(OrderPaid) {
		t.Fatal("only fulfilled orders may be confirmed")
	}
	if !CanShip(OrderPaid) || !CanShip(OrderProcessing) || CanShip(OrderPendingPayment) || CanShip(OrderCompleted) {
		t.Fatal("ship eligibility wrong")
	}
}

func TestPaymentStatusAndRefundSummary(t *testing.T) {
	if !CanTransitionPaymentStatus(PayUnpaid, PayPending) || !CanTransitionPaymentStatus(PayPending, PaySucceeded) ||
		!CanTransitionPaymentStatus(PaySucceeded, PayPartiallyRefunded) || !CanTransitionPaymentStatus(PayPartiallyRefunded, PayRefunded) {
		t.Fatal("valid payment status transition rejected")
	}
	if CanTransitionPaymentStatus(PayRefunded, PaySucceeded) || CanTransitionPaymentStatus(PayFailed, PaySucceeded) || CanTransitionPaymentStatus(PayUnpaid, PayRefunded) {
		t.Fatal("invalid payment status transition accepted")
	}
	if got := NextFulfillmentStatus(0, 3); got != FulUnfulfilled {
		t.Fatalf("got %s", got)
	}
	if got := NextFulfillmentStatus(1, 3); got != FulPartiallyFulfilled {
		t.Fatalf("got %s", got)
	}
	if got := NextFulfillmentStatus(3, 3); got != FulFulfilled {
		t.Fatalf("got %s", got)
	}
	if got := NextRefundSummary(6497, 500); got != "partially_refunded" {
		t.Fatalf("got %s", got)
	}
	if got := NextRefundSummary(6497, 6497); got != "refunded" {
		t.Fatalf("got %s", got)
	}
	if got := NextRefundSummary(6497, 0); got != "" {
		t.Fatalf("got %q", got)
	}
}
