// Command sandbox-pay 模拟支付沙箱网关发起回调（仅开发/测试）：
//
//	sandbox-pay -payment <paymentId> [-status succeeded|failed|expired] [-api http://localhost:8080]
//
// 从数据库读取支付单，构造回调事件体，按 Webhook v1 算法用 PAYMENT_SANDBOX_SECRET 签名后
// POST 到 /api/v1/payments/callbacks/sandbox。
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"niceshoply/api/internal/platform/config"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/secure"
	"niceshoply/api/internal/platform/tenant"
	"niceshoply/api/internal/platform/webhook"
)

func main() {
	paymentID := flag.String("payment", "", "payment id (UUID)")
	status := flag.String("status", "succeeded", "callback status: succeeded|failed|expired")
	apiBase := flag.String("api", "", "API base URL (default PUBLIC_BASE_URL)")
	failureReason := flag.String("reason", "sandbox_declined", "failure reason when status=failed")
	flag.Parse()
	if *paymentID == "" {
		fmt.Fprintln(os.Stderr, "usage: sandbox-pay -payment <paymentId> [-status succeeded|failed|expired]")
		os.Exit(2)
	}
	cfg := config.Load()
	base := strings.TrimRight(*apiBase, "/")
	if base == "" {
		base = cfg.PublicBaseURL
	}
	ctx := tenant.WithTenant(context.Background(), cfg.DefaultTenantID)
	d, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		fmt.Fprintln(os.Stderr, "database_unavailable:", err)
		os.Exit(1)
	}
	defer d.Close()
	var orderID, currency string
	var amount int64
	err = d.Q(ctx).QueryRow(ctx, `
		SELECT order_id::text, amount_minor, currency FROM payment.payments
		WHERE tenant_id = $1::uuid AND id = $2::uuid`, cfg.DefaultTenantID, *paymentID).Scan(&orderID, &amount, &currency)
	if err != nil {
		fmt.Fprintln(os.Stderr, "payment not found:", err)
		os.Exit(1)
	}
	now := time.Now().UTC()
	payload := map[string]any{
		"event_id":        ids.New(),
		"payment_id":      *paymentID,
		"order_id":        orderID,
		"status":          *status,
		"amount_minor":    amount,
		"currency":        currency,
		"provider_txn_id": "sbx_" + secure.HashToken(ids.New())[:16],
		"occurred_at":     now.Format(time.RFC3339),
	}
	if *status == "failed" {
		payload["failure_reason"] = *failureReason
	}
	body, _ := json.Marshal(payload)
	ts := time.Now().Unix()
	sig := webhook.Sign(cfg.SandboxSecret, ts, body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/v1/payments/callbacks/sandbox", bytes.NewReader(body))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Sandbox-Timestamp", fmt.Sprintf("%d", ts))
	req.Header.Set("X-Sandbox-Signature", sig)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, "request failed:", err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	fmt.Printf("HTTP %d %s\n", resp.StatusCode, strings.TrimSpace(string(respBody)))
	if resp.StatusCode >= 300 {
		os.Exit(1)
	}
}
