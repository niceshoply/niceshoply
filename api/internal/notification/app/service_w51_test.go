// spec: UC-NOTIF-006
package app

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// TestNotificationAuditActionMapping：终态 → 审计 action 映射；非终态（pending/未知）不写审计（UC-NOTIF-006）。
func TestNotificationAuditActionMapping(t *testing.T) {
	cases := []struct {
		status, want string
	}{
		{StatusSent, "notification.sent"},
		{StatusFailed, "notification.failed"},
		{StatusSkipped, "notification.skipped"},
		{StatusPending, ""},
		{"", ""},
		{"unknown", ""},
	}
	for _, c := range cases {
		if got := auditActionForStatus(c.status); got != c.want {
			t.Fatalf("auditActionForStatus(%q) = %q, want %q", c.status, got, c.want)
		}
	}
	if AuditActionSent != "notification.sent" || AuditActionFailed != "notification.failed" || AuditActionSkipped != "notification.skipped" {
		t.Fatalf("审计 action 常量命名不符合约定: %q/%q/%q", AuditActionSent, AuditActionFailed, AuditActionSkipped)
	}
	if auditResourceTypeNotif != "notification" {
		t.Fatalf("审计 resource_type = %q, want notification", auditResourceTypeNotif)
	}
}

// TestNotificationErrorSummary：错误摘要折叠换行/连续空白并按 rune 截断，nil → 空串（UC-NOTIF-006）。
func TestNotificationErrorSummary(t *testing.T) {
	if got := errorSummary(nil); got != "" {
		t.Fatalf("errorSummary(nil) = %q, want empty", got)
	}
	if got := errorSummary(errors.New("550  mailbox\n\tunavailable  ")); got != "550 mailbox unavailable" {
		t.Fatalf("errorSummary collapse = %q", got)
	}
	long := errors.New(strings.Repeat("错", auditErrorSummaryMaxRune+50))
	got := errorSummary(long)
	if n := len([]rune(got)); n != auditErrorSummaryMaxRune {
		t.Fatalf("errorSummary 长错误截断 = %d runes, want %d", n, auditErrorSummaryMaxRune)
	}
	if strings.ContainsAny(got, "\r\n") {
		t.Fatalf("errorSummary 不应含换行: %q", got)
	}
}

// TestNotificationRetentionDefaults：保留清理默认配置与禁用语义（UC-NOTIF-006）——
// New 默认 90 天 / 每批 500；RetentionDays<=0 禁用（CleanupExpired 直接返回 0 且不访问 DB）。
func TestNotificationRetentionDefaults(t *testing.T) {
	s := New(nil, nil)
	if DefaultRetentionDays != 90 {
		t.Fatalf("DefaultRetentionDays = %d, want 90", DefaultRetentionDays)
	}
	if s.RetentionDays != DefaultRetentionDays {
		t.Fatalf("默认 RetentionDays = %d, want %d", s.RetentionDays, DefaultRetentionDays)
	}
	if defaultRetentionBatch != 500 {
		t.Fatalf("defaultRetentionBatch = %d, want 500", defaultRetentionBatch)
	}
	if s.RetentionBatch != defaultRetentionBatch {
		t.Fatalf("默认 RetentionBatch = %d, want %d", s.RetentionBatch, defaultRetentionBatch)
	}
	if (&Service{}).retentionBatchSize() != 500 {
		t.Fatalf("零值 RetentionBatch 应回退 500")
	}
	if (&Service{RetentionBatch: 7}).retentionBatchSize() != 7 {
		t.Fatalf("显式 RetentionBatch 未生效")
	}

	for _, days := range []int{0, -1, -90} {
		svc := &Service{RetentionDays: days}
		n, err := svc.CleanupExpired(context.Background())
		if err != nil {
			t.Fatalf("RetentionDays=%d 禁用时应返回 nil error, got %v", days, err)
		}
		if n != 0 {
			t.Fatalf("RetentionDays=%d 禁用时应删除 0 行, got %d", days, n)
		}
	}
}
