// spec: UC-CART-004
package money

import "testing"

func TestMoneyArithmeticRejectsCurrencyMismatch(t *testing.T) {
	usd := New(1000, "USD")
	eur := New(500, "EUR")
	if _, err := usd.Add(eur); err == nil {
		t.Fatal("expected currency mismatch error on Add")
	}
	if _, err := usd.Sub(eur); err == nil {
		t.Fatal("expected currency mismatch error on Sub")
	}
	sum, err := usd.Add(New(250, "USD"))
	if err != nil || sum.AmountMinor != 1250 || sum.Currency != "USD" {
		t.Fatalf("add failed: %+v %v", sum, err)
	}
	diff, err := usd.Sub(New(250, "USD"))
	if err != nil || diff.AmountMinor != 750 {
		t.Fatalf("sub failed: %+v %v", diff, err)
	}
}

func TestMoneyMulPercentAndCurrencyValidation(t *testing.T) {
	m := New(1999, "USD")
	if got := m.Mul(3); got.AmountMinor != 5997 || got.Currency != "USD" {
		t.Fatalf("mul = %+v", got)
	}
	if got := m.Mul(-2); got.AmountMinor != 0 {
		t.Fatalf("negative quantity must clamp to zero: %+v", got)
	}
	if got := m.PercentBps(500); got.AmountMinor != 100 { // 1999 * 5% = 99.95 → 100
		t.Fatalf("percent = %+v", got)
	}
	if got := m.PercentBps(0); got.AmountMinor != 0 || got.Currency != "USD" {
		t.Fatalf("zero bps must keep currency: %+v", got)
	}
	if !ValidCurrency("USD") || !ValidCurrency("CNY") || ValidCurrency("XYZ") || ValidCurrency("usd") {
		t.Fatal("currency validation unexpected")
	}
}
