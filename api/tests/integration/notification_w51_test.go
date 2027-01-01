//go:build integration

// spec: UC-NOTIF-006
package integration

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	notificationapp "niceshoply/api/internal/notification/app"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
	"niceshoply/api/internal/worker"
)

// w51FailSender 始终返回固定错误（用于失败/重试路径）。
type w51FailSender struct{ err error }

func (s *w51FailSender) Send(ctx context.Context, msg notificationapp.Message) error { return s.err }

func w51SQLText(t *testing.T, query string, args ...any) string {
	t.Helper()
	var v string
	if err := env.db.Pool.QueryRow(context.Background(), query, args...).Scan(&v); err != nil {
		t.Fatalf("sql text query failed: %v\n%s", err, query)
	}
	return v
}

// w51InsertNotification 直接插入一条指定状态与 updated_at 的通知记录（保留清理测试用）。
func w51InsertNotification(t *testing.T, tenantID, status string, updatedAt time.Time) string {
	t.Helper()
	id := ids.New()
	sqlExec(t, `INSERT INTO notification.notifications
		(tenant_id, id, channel, template_key, recipient, subject, body_text, status, attempts,
		 source_event_id, source_event_type, dedupe_key, created_at, updated_at)
		VALUES ($1::uuid, $2::uuid, 'email', 'order_confirmation', 'w51@example.test', 'subj', 'body', $3, 0,
		        $4::uuid, 'order.created', $5, $6, $6)`,
		tenantID, id, status, ids.New(), "w51:"+id+":order_confirmation", updatedAt)
	return id
}

func w51NotifExists(t *testing.T, tenantID, id string) bool {
	t.Helper()
	return sqlInt(t, `SELECT count(*) FROM notification.notifications WHERE tenant_id = $1::uuid AND id = $2::uuid`,
		tenantID, id) > 0
}

// TestNotificationAuditTrail（UC-NOTIF-006）：通知发送终态（sent / failed / skipped）写 platform.audit_logs：
// actor_type=system、resource_type=notification、resource_id=通知 id、after 含 template_key/event_id/attempts
// （失败附 error 摘要、跳过附 reason），不含邮箱/主题/正文等 PII；非终态 pending 不写审计。
func TestNotificationAuditTrail(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "notif-audit-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "Audit Tee", "审计通知商品", 2100, 6, "USD")
	c := registerCustomer(t, "notif-audit")
	order := placeOrder(t, p, p.SKUs[0].Code, 1, "", &c)
	oid := s(order["id"])
	email := c.Email

	svc := env.srv.Notifications
	prevSender, prevMax := svc.Sender, svc.MaxAttempts
	t.Cleanup(func() { svc.Sender = prevSender; svc.MaxAttempts = prevMax })

	f := startFakeSMTP(t)
	useSMTP(t, f)
	runNotifications(t)

	// ---- 1) sent 终态 ----
	srcID := outflowID(t, "order.created", oid)
	row := notifRowFor(t, srcID)
	if row.status != "sent" {
		t.Fatalf("order.created notification status = %q, want sent", row.status)
	}
	sentID := w51SQLText(t, `SELECT id::text FROM notification.notifications WHERE tenant_id = $1::uuid AND source_event_id = $2::uuid`, tid(), srcID)

	if got := sqlInt(t, `SELECT count(*) FROM platform.audit_logs
		WHERE tenant_id = $1::uuid AND action = 'notification.sent' AND resource_type = 'notification'
		  AND resource_id = $2 AND actor_type = 'system' AND actor_id IS NULL
		  AND (after_summary->>'template_key') = 'order_confirmation'
		  AND (after_summary->>'event_id') = $3
		  AND (after_summary->>'attempts') = '1'`, tid(), sentID, srcID); got != 1 {
		t.Fatalf("notification.sent 审计行不满足预期（got %d, want 1）", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id <> $1::uuid AND resource_id = $2`, tid(), sentID); got != 0 {
		t.Fatalf("通知审计串租户: 其它租户有 %d 行", got)
	}
	// PII：after_summary 不得包含收件人邮箱、主题或正文原文。
	var recipient, subject, bodyText string
	if err := env.db.Pool.QueryRow(context.Background(),
		`SELECT recipient, subject, body_text FROM notification.notifications WHERE tenant_id = $1::uuid AND id = $2::uuid`,
		tid(), sentID).Scan(&recipient, &subject, &bodyText); err != nil {
		t.Fatalf("read notification row: %v", err)
	}
	if recipient != email {
		t.Fatalf("recipient = %q, want %q", recipient, email)
	}
	for name, pii := range map[string]string{"recipient": recipient, "subject": subject, "body": bodyText} {
		if pii == "" {
			continue
		}
		if got := sqlInt(t, `SELECT count(*) FROM platform.audit_logs
			WHERE tenant_id = $1::uuid AND resource_id = $2 AND strpos(after_summary::text, $3) > 0`, tid(), sentID, pii); got != 0 {
			t.Fatalf("notification.sent 审计 after_summary 含 %s PII（%d 行）", name, got)
		}
	}

	// ---- 2) pending（非终态，不写审计）----
	failErr := errors.New("simulated smtp failure\n  with   spacing")
	svc.MaxAttempts = 3
	svc.Sender = &w51FailSender{err: failErr}
	pendingEvt := insertOutboxEvent(t, "order.created", map[string]any{
		"order_id": oid, "order_number": s(order["order_number"]),
		"total": map[string]any{"amount_minor": 2100, "currency": "USD"},
	})
	runNotifications(t)
	if row := notifRowFor(t, pendingEvt); row.status != "pending" || row.attempts != 1 {
		t.Fatalf("首次失败应为 pending/attempts=1, got %+v", row)
	}
	pendingID := w51SQLText(t, `SELECT id::text FROM notification.notifications WHERE tenant_id = $1::uuid AND source_event_id = $2::uuid`, tid(), pendingEvt)
	if got := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND resource_id = $2`, tid(), pendingID); got != 0 {
		t.Fatalf("非终态 pending 不应写审计（got %d 行）", got)
	}

	// ---- 3) failed 终态（attempts 达上限）----
	svc.MaxAttempts = 1
	failEvt := insertOutboxEvent(t, "order.created", map[string]any{
		"order_id": oid, "order_number": s(order["order_number"]),
		"total": map[string]any{"amount_minor": 2100, "currency": "USD"},
	})
	runNotifications(t)
	failRow := notifRowFor(t, failEvt)
	if failRow.status != "failed" || failRow.attempts != 1 {
		t.Fatalf("达上限应为 failed/attempts=1, got %+v", failRow)
	}
	failID := w51SQLText(t, `SELECT id::text FROM notification.notifications WHERE tenant_id = $1::uuid AND source_event_id = $2::uuid`, tid(), failEvt)
	if got := sqlInt(t, `SELECT count(*) FROM platform.audit_logs
		WHERE tenant_id = $1::uuid AND action = 'notification.failed' AND resource_type = 'notification'
		  AND resource_id = $2 AND actor_type = 'system' AND actor_id IS NULL
		  AND (after_summary->>'template_key') = 'order_confirmation'
		  AND (after_summary->>'event_id') = $3
		  AND (after_summary->>'attempts') = '1'
		  AND (after_summary->>'error') = 'simulated smtp failure with spacing'`, tid(), failID, failEvt); got != 1 {
		t.Fatalf("notification.failed 审计行不满足预期（got %d, want 1）", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM platform.audit_logs
		WHERE tenant_id = $1::uuid AND resource_id = $2 AND strpos(after_summary::text, $3) > 0`, tid(), failID, email); got != 0 {
		t.Fatalf("notification.failed 审计 after_summary 含邮箱 PII")
	}

	// ---- 4) skipped 终态（无收件人）----
	skipEvt := insertOutboxEvent(t, "order.created", map[string]any{"order_id": ids.New(), "order_number": "ORD-NORECIP-W51"})
	runNotifications(t)
	if row := notifRowFor(t, skipEvt); row.status != "skipped" || row.recipient != "" {
		t.Fatalf("无收件人应为 skipped/recipient 空, got %+v", row)
	}
	skipID := w51SQLText(t, `SELECT id::text FROM notification.notifications WHERE tenant_id = $1::uuid AND source_event_id = $2::uuid`, tid(), skipEvt)
	if got := sqlInt(t, `SELECT count(*) FROM platform.audit_logs
		WHERE tenant_id = $1::uuid AND action = 'notification.skipped' AND resource_type = 'notification'
		  AND resource_id = $2 AND actor_type = 'system' AND actor_id IS NULL
		  AND (after_summary->>'template_key') = 'order_confirmation'
		  AND (after_summary->>'event_id') = $3
		  AND (after_summary->>'attempts') = '0'
		  AND (after_summary->>'reason') = 'no_recipient'`, tid(), skipID, skipEvt); got != 1 {
		t.Fatalf("notification.skipped 审计行不满足预期（got %d, want 1）", got)
	}
}

// TestNotificationRetentionCleanup（UC-NOTIF-006）：保留清理只删除当前租户超过保留期的终态通知
// （sent/failed/skipped），永不删除 pending、保留期内记录与其它租户记录；<=0 禁用；分批删除可重复（幂等）；
// worker.RunOnce 调用清理并把计数加入 Result 与日志字段（SMTP 未配置时清理仍执行）。
func TestNotificationRetentionCleanup(t *testing.T) {
	ctx := tenant.WithTenant(context.Background(), tid())
	otherTenant := "00000000-0000-7000-8000-000000000098"
	now := time.Now().UTC()
	old := now.Add(-100 * 24 * time.Hour)   // 超过默认 90 天
	recent := now.Add(-10 * 24 * time.Hour) // 保留期内

	// tid() 的过期终态 ×3 + 过期 pending ×1 + 保留期内 sent ×1；另一租户过期 sent ×1。
	oldSent := w51InsertNotification(t, tid(), "sent", old)
	oldFailed := w51InsertNotification(t, tid(), "failed", old)
	oldSkipped := w51InsertNotification(t, tid(), "skipped", old)
	oldPending := w51InsertNotification(t, tid(), "pending", old)
	recentSent := w51InsertNotification(t, tid(), "sent", recent)
	otherOldSent := w51InsertNotification(t, otherTenant, "sent", old)

	svc := env.srv.Notifications
	prevRetention, prevBatch, prevSender := svc.RetentionDays, svc.RetentionBatch, svc.Sender
	t.Cleanup(func() {
		svc.RetentionDays = prevRetention
		svc.RetentionBatch = prevBatch
		svc.Sender = prevSender
	})

	// 1) <=0 表示禁用清理：不删除任何记录。
	for _, days := range []int{0, -30} {
		svc.RetentionDays = days
		n, err := svc.CleanupExpired(ctx)
		if err != nil {
			t.Fatalf("RetentionDays=%d CleanupExpired: %v", days, err)
		}
		if n != 0 {
			t.Fatalf("RetentionDays=%d 禁用清理应删除 0 行, got %d", days, n)
		}
		for _, id := range []string{oldSent, oldFailed, oldSkipped, oldPending} {
			if !w51NotifExists(t, tid(), id) {
				t.Fatalf("RetentionDays=%d 禁用时不应删除记录 %s", days, id)
			}
		}
	}

	// 2) 启用清理（RetentionBatch=2 → 3 条过期终态分 2 批删除）。
	svc.RetentionDays = 90
	svc.RetentionBatch = 2
	n, err := svc.CleanupExpired(ctx)
	if err != nil {
		t.Fatalf("CleanupExpired: %v", err)
	}
	if n != 3 {
		t.Fatalf("CleanupExpired 删除 %d 行, want 3（old sent/failed/skipped）", n)
	}
	for name, id := range map[string]string{"old sent": oldSent, "old failed": oldFailed, "old skipped": oldSkipped} {
		if w51NotifExists(t, tid(), id) {
			t.Fatalf("过期终态记录 %s 应被删除", name)
		}
	}
	if !w51NotifExists(t, tid(), oldPending) {
		t.Fatal("过期 pending 记录不得被删除（未终态）")
	}
	if !w51NotifExists(t, tid(), recentSent) {
		t.Fatal("保留期内的 sent 记录不得被删除")
	}
	if !w51NotifExists(t, otherTenant, otherOldSent) {
		t.Fatal("其它租户的过期记录不得被当前租户清理删除（租户隔离）")
	}

	// 3) 重复调用幂等：无可删记录时返回 0。
	if n2, err := svc.CleanupExpired(ctx); err != nil || n2 != 0 {
		t.Fatalf("重复 CleanupExpired = (%d, %v), want (0, nil)", n2, err)
	}

	// 4) 以其它租户上下文清理：只删除该租户的过期记录（不碰当前租户）。
	otherN, err := svc.CleanupExpired(tenant.WithTenant(context.Background(), otherTenant))
	if err != nil || otherN != 1 {
		t.Fatalf("其它租户 CleanupExpired = (%d, %v), want (1, nil)", otherN, err)
	}
	if w51NotifExists(t, otherTenant, otherOldSent) {
		t.Fatal("其它租户过期记录应被其自身清理删除")
	}
	if !w51NotifExists(t, tid(), oldPending) || !w51NotifExists(t, tid(), recentSent) {
		t.Fatal("其它租户清理不应影响当前租户记录")
	}

	// 5) worker.RunOnce 调用 CleanupExpired：计数进入 Result，并输出日志字段；SMTP 未配置时清理仍执行。
	workerOld := w51InsertNotification(t, tid(), "failed", old)
	svc.RetentionDays = 90
	svc.RetentionBatch = 500
	svc.Sender = nil // ProcessOnce 在 SMTP 未配置时跳过
	var logBuf strings.Builder
	w := &worker.Worker{
		Orders: env.srv.Orders, Payment: env.srv.Payment, Dispatcher: env.srv.Webhooks,
		Notifications: svc, Log: slog.New(slog.NewTextHandler(&logBuf, nil)),
	}
	res, err := w.RunOnce(ctx)
	if err != nil {
		t.Fatalf("worker RunOnce: %v", err)
	}
	if res.NotificationsCleaned < 1 {
		t.Fatalf("Result.NotificationsCleaned = %d, want >= 1", res.NotificationsCleaned)
	}
	if w51NotifExists(t, tid(), workerOld) {
		t.Fatal("worker.RunOnce 应清理过期终态通知")
	}
	logs := logBuf.String()
	if !strings.Contains(logs, "notifications_cleaned="+strconv.Itoa(res.NotificationsCleaned)) {
		t.Fatalf("worker 日志缺少 notifications_cleaned 字段: %q", logs)
	}
	if !strings.Contains(logs, "notifications_sent=0") || !strings.Contains(logs, "notifications_failed=0") || !strings.Contains(logs, "notifications_skipped=0") {
		t.Fatalf("worker 日志缺少通知计数日志字段: %q", logs)
	}
}
