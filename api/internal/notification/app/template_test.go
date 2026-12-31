package app

import (
	"strings"
	"testing"
)

func TestFormatMoney(t *testing.T) {
	cases := []struct {
		minor    int64
		currency string
		want     string
	}{
		{4498, "USD", "44.98 USD"},
		{0, "USD", "0.00 USD"},
		{100, "EUR", "1.00 EUR"},
		{123456, "JPY", "123456 JPY"},
		{-500, "USD", "-5.00 USD"},
		{5, "", "0.05"},
		{7, "usd", "0.07 USD"},
		{100005, "CNY", "1000.05 CNY"},
	}
	for _, c := range cases {
		if got := formatMoney(c.minor, c.currency); got != c.want {
			t.Errorf("formatMoney(%d, %q) = %q, want %q", c.minor, c.currency, got, c.want)
		}
	}
}

func TestFormatMoneyFromMoneyObject(t *testing.T) {
	m := map[string]any{"amount_minor": float64(4498), "currency": "USD"}
	if got := formatMoneyFromMoney(m); got != "44.98 USD" {
		t.Fatalf("formatMoneyFromMoney() = %q", got)
	}
	if got := formatMoneyFromMoney(nil); got != "" {
		t.Fatalf("formatMoneyFromMoney(nil) = %q, want empty", got)
	}
}

func TestTemplateForEvent(t *testing.T) {
	cases := map[string]string{
		"order.created":             "order_confirmation",
		"order.paid":                "payment_confirmation",
		"order.fulfillment_shipped": "shipment_confirmation",
		"refund.succeeded":          "refund_confirmation",
	}
	for ev, want := range cases {
		if got := templateForEvent(ev); got != want {
			t.Errorf("templateForEvent(%q) = %q, want %q", ev, got, want)
		}
	}
	if got := templateForEvent("payment.succeeded"); got != "" {
		t.Errorf("templateForEvent(payment.succeeded) = %q, want empty (not consumed)", got)
	}
	if got := templateForEvent("unknown.event"); got != "" {
		t.Errorf("templateForEvent(unknown.event) = %q, want empty", got)
	}
}

func TestRenderTemplatesEscapeUserData(t *testing.T) {
	payload := map[string]any{
		"order_id":     "order-1",
		"order_number": "<script>alert(1)</script>",
		"total":        map[string]any{"amount_minor": float64(100), "currency": "USD"},
	}
	subject, body, err := render("order.created", payload)
	if err != nil {
		t.Fatalf("render() error: %v", err)
	}
	if strings.Contains(body, "<script>") {
		t.Errorf("body contains unescaped HTML: %q", body)
	}
	if !strings.Contains(body, "&lt;script&gt;") {
		t.Errorf("body should HTML-escape script, got %q", body)
	}
	if strings.ContainsAny(subject, "\r\n") {
		t.Errorf("subject contains CR/LF: %q", subject)
	}
	if !strings.Contains(body, "1.00 USD") {
		t.Errorf("body should contain formatted amount, got %q", body)
	}
}

func TestRenderShipmentSanitizesSubjectAndIncludesTracking(t *testing.T) {
	payload := map[string]any{
		"order_id":        "order-9",
		"carrier":         "UPS",
		"tracking_number": "1Z999\r\nBcc: evil@example.com",
	}
	subject, body, err := render("order.fulfillment_shipped", payload)
	if err != nil {
		t.Fatalf("render() error: %v", err)
	}
	if strings.ContainsAny(subject, "\r\n") {
		t.Errorf("subject contains CR/LF (header injection): %q", subject)
	}
	if !strings.Contains(body, "1Z999") {
		t.Errorf("body should include tracking number, got %q", body)
	}
}

func TestRenderRefundFallsBackToOrderID(t *testing.T) {
	payload := map[string]any{
		"refund_id": "ref-1",
		"order_id":  "order-5",
		"amount":    map[string]any{"amount_minor": float64(2500), "currency": "EUR"},
	}
	subject, body, err := render("refund.succeeded", payload)
	if err != nil {
		t.Fatalf("render() error: %v", err)
	}
	if !strings.Contains(subject, "order-5") {
		t.Errorf("subject should fall back to order_id, got %q", subject)
	}
	if !strings.Contains(body, "25.00 EUR") {
		t.Errorf("body should contain amount, got %q", body)
	}
}

func TestBuildTemplateDataReferenceFallsBackToOrderID(t *testing.T) {
	d := buildTemplateData("order.fulfillment_shipped", map[string]any{
		"order_id":        "order-7",
		"carrier":         "FedEx",
		"tracking_number": "T1",
	})
	if d.Reference != "order-7" {
		t.Fatalf("Reference = %q, want order-7", d.Reference)
	}
	if d.Carrier != "FedEx" || d.TrackingNumber != "T1" {
		t.Fatalf("unexpected data: %+v", d)
	}
}

func TestSanitizeHeader(t *testing.T) {
	if got := sanitizeHeader("a\r\nb"); strings.ContainsAny(got, "\r\n") {
		t.Fatalf("sanitizeHeader leaked CR/LF: %q", got)
	}
}
