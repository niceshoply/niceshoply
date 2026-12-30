// spec: UC-RF-003, UC-RF-004
package domain

import (
	"testing"

	"niceshoply/api/internal/platform/apperr"
)

func TestCheckRefundablePreventsOverRefund(t *testing.T) {
	if err := CheckRefundable(6497, 0, 0, 500); err != nil {
		t.Fatalf("valid partial refund rejected: %v", err)
	}
	// 已退 500，再退 5997 = 6497 合法（恰好全额）
	if err := CheckRefundable(6497, 500, 0, 5997); err != nil {
		t.Fatalf("exact full refund rejected: %v", err)
	}
	// 已退 500 + 处理中 1000，再退 5000 → 6500 > 6497 超额
	err := CheckRefundable(6497, 500, 1000, 5000)
	if ae := apperr.As(err); ae == nil || ae.Code != apperr.CodeOutOfRange {
		t.Fatalf("expected VALIDATION_OUT_OF_RANGE for over-refund, got %v", err)
	}
	if err := CheckRefundable(6497, 0, 0, 0); err == nil {
		t.Fatal("zero refund accepted")
	}
	if err := CheckRefundable(6497, 0, 0, -10); err == nil {
		t.Fatal("negative refund accepted")
	}
}

func TestAllocateRefundProportional(t *testing.T) {
	items := []ItemShare{{OrderItemID: "i1", LineTotal: 2000}, {OrderItemID: "i2", LineTotal: 6000}}
	allocs := Allocate(500, 8000, items)
	if len(allocs) != 2 {
		t.Fatalf("unexpected allocations: %+v", allocs)
	}
	var sum int64
	for _, a := range allocs {
		sum += a.AmountMinor
	}
	if sum != 500 {
		t.Fatalf("allocations must sum exactly to refund amount: %+v", allocs)
	}
	if allocs[0].AmountMinor != 125 || allocs[1].AmountMinor != 375 {
		t.Fatalf("unexpected proportional split: %+v", allocs)
	}
	// 除不尽时最后一项承担余数
	allocs2 := Allocate(100, 3000, []ItemShare{{OrderItemID: "a", LineTotal: 1000}, {OrderItemID: "b", LineTotal: 1000}, {OrderItemID: "c", LineTotal: 1000}})
	if allocs2[0].AmountMinor+allocs2[1].AmountMinor+allocs2[2].AmountMinor != 100 {
		t.Fatalf("remainder lost: %+v", allocs2)
	}
	if got := Allocate(100, 100, nil); len(got) != 0 {
		t.Fatal("no items must produce no allocations")
	}
}

func TestPaymentAndRefundStateMachines(t *testing.T) {
	if !CanTransitionPayment(PaymentCreated, PaymentPending) || !CanTransitionPayment(PaymentPending, PaymentSucceeded) ||
		!CanTransitionPayment(PaymentPending, PaymentFailed) || !CanTransitionPayment(PaymentPending, PaymentExpired) {
		t.Fatal("valid payment transition rejected")
	}
	if CanTransitionPayment(PaymentSucceeded, PaymentFailed) || CanTransitionPayment(PaymentExpired, PaymentSucceeded) || CanTransitionPayment(PaymentFailed, PaymentPending) {
		t.Fatal("invalid payment transition accepted")
	}
	if !CanTransitionRefund(RefundRequested, RefundProcessing) || !CanTransitionRefund(RefundProcessing, RefundSucceeded) ||
		!CanTransitionRefund(RefundProcessing, RefundFailed) || !CanTransitionRefund(RefundRequested, RefundRejected) {
		t.Fatal("valid refund transition rejected")
	}
	if CanTransitionRefund(RefundSucceeded, RefundFailed) || CanTransitionRefund(RefundFailed, RefundSucceeded) {
		t.Fatal("terminal refund state must not transition")
	}
}
