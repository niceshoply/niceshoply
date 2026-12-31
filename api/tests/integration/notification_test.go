//go:build integration

// spec: UC-NOTIF-001, UC-NOTIF-002, UC-NOTIF-003, UC-NOTIF-004, UC-NOTIF-005
package integration

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	notificationapp "niceshoply/api/internal/notification/app"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
)

// ---- 极简假 SMTP 服务器 ----

type capturedMail struct {
	rcpts []string
	body  string
}

type fakeSMTP struct {
	t        *testing.T
	listener net.Listener
	mu       sync.Mutex
	mails    []capturedMail
}

func startFakeSMTP(t *testing.T) *fakeSMTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("fake smtp listen: %v", err)
	}
	f := &fakeSMTP{t: t, listener: ln}
	go f.acceptLoop()
	t.Cleanup(func() { ln.Close() })
	return f
}

func (f *fakeSMTP) host() string {
	h, _, err := net.SplitHostPort(f.listener.Addr().String())
	if err != nil {
		f.t.Fatalf("fake smtp addr: %v", err)
	}
	return h
}

func (f *fakeSMTP) port() int {
	_, p, err := net.SplitHostPort(f.listener.Addr().String())
	if err != nil {
		f.t.Fatalf("fake smtp addr: %v", err)
	}
	n, _ := strconv.Atoi(p)
	return n
}

func (f *fakeSMTP) acceptLoop() {
	for {
		conn, err := f.listener.Accept()
		if err != nil {
			return
		}
		go f.handle(conn)
	}
}

func (f *fakeSMTP) handle(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	w := bufio.NewWriter(conn)
	write := func(s string) {
		w.WriteString(s + "\r\n")
		w.Flush()
	}
	write("220 fake ESMTP ready")
	var msg capturedMail
	inData := false
	var dataLines []string
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		if inData {
			if line == "." {
				inData = false
				msg.body = strings.Join(dataLines, "\n")
				f.mu.Lock()
				f.mails = append(f.mails, msg)
				f.mu.Unlock()
				write("250 queued")
				continue
			}
			dataLines = append(dataLines, line)
			continue
		}
		upper := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(upper, "EHLO") || strings.HasPrefix(upper, "HELO"):
			write("250-fake")
			write("250 OK")
		case strings.HasPrefix(upper, "MAIL FROM"):
			write("250 OK")
		case strings.HasPrefix(upper, "RCPT TO"):
			msg.rcpts = append(msg.rcpts, line)
			write("250 OK")
		case strings.HasPrefix(upper, "DATA"):
			inData = true
			dataLines = nil
			write("354 go ahead")
		case strings.HasPrefix(upper, "QUIT"):
			write("221 bye")
			return
		case line == "":
			// 忽略空行
		default:
			write("250 OK")
		}
	}
}

func (f *fakeSMTP) totalMessages() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.mails)
}

func (f *fakeSMTP) messagesTo(email string) []capturedMail {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []capturedMail
	for _, m := range f.mails {
		for _, r := range m.rcpts {
			if strings.Contains(r, email) {
				out = append(out, m)
				break
			}
		}
	}
	return out
}

// ---- 通知测试助手 ----

func useSMTP(t *testing.T, f *fakeSMTP) {
	t.Helper()
	env.srv.Notifications.Sender = notificationapp.NewSMTPSender(notificationapp.SMTPConfig{
		Host: f.host(), Port: f.port(),
	})
}

func runNotificationsAs(t *testing.T, tenantID string) notificationapp.Result {
	t.Helper()
	ctx := tenant.WithTenant(context.Background(), tenantID)
	res, err := env.srv.Notifications.ProcessOnce(ctx)
	if err != nil {
		t.Fatalf("notification ProcessOnce: %v", err)
	}
	return res
}

func runNotifications(t *testing.T) notificationapp.Result {
	t.Helper()
	return runNotificationsAs(t, tid())
}

func outflowID(t *testing.T, eventType, aggregateID string) string {
	t.Helper()
	var id string
	if err := env.db.Pool.QueryRow(context.Background(),
		`SELECT id::text FROM platform.outbox WHERE tenant_id = $1::uuid AND event_type = $2 AND aggregate_id = $3::uuid LIMIT 1`,
		tid(), eventType, aggregateID).Scan(&id); err != nil {
		t.Fatalf("outflowID(%s, %s): %v", eventType, aggregateID, err)
	}
	return id
}

type notifRow struct {
	status, tenantID, recipient, templateKey string
	attempts                                 int64
	lastError                                *string
}

func notifRowFor(t *testing.T, sourceEventID string) notifRow {
	t.Helper()
	var r notifRow
	if err := env.db.Pool.QueryRow(context.Background(), `
		SELECT status, tenant_id::text, recipient, template_key, attempts, last_error
		FROM notification.notifications WHERE tenant_id = $1::uuid AND source_event_id = $2::uuid`,
		tid(), sourceEventID).Scan(&r.status, &r.tenantID, &r.recipient, &r.templateKey, &r.attempts, &r.lastError); err != nil {
		t.Fatalf("notifRowFor(%s): %v", sourceEventID, err)
	}
	return r
}

// flakySender 前 N 次发送失败，之后转发给真实发送器（用于失败重试测试）。
type flakySender struct {
	base  notificationapp.Sender
	fails int
}

func (f *flakySender) Send(ctx context.Context, msg notificationapp.Message) error {
	if f.fails > 0 {
		f.fails--
		return errors.New("simulated smtp failure")
	}
	return f.base.Send(ctx, msg)
}

func insertOutboxEvent(t *testing.T, eventType string, payload map[string]any) string {
	t.Helper()
	id := ids.New()
	agg := s(payload["order_id"])
	if agg == "" {
		agg = ids.New()
	}
	b, _ := json.Marshal(payload)
	sqlExec(t, `INSERT INTO platform.outbox (id, tenant_id, aggregate_type, aggregate_id, event_type, payload)
		VALUES ($1::uuid, $2::uuid, 'order', $3::uuid, $4, $5::jsonb)`, id, tid(), agg, eventType, string(b))
	return id
}

// ---- UC 测试 ----

// UC-NOTIF-001：下单成功 → ProcessOnce → 收到订单确认邮件，通知记录 status=sent 且 tenant_id 正确。
func TestNotificationOrderConfirmationEmail(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "notif-ord-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "Notify Tee", "通知商品", 2200, 6, "USD")
	c := registerCustomer(t, "notif-ord")
	order := placeOrder(t, p, p.SKUs[0].Code, 1, "", &c)
	oid := s(order["id"])
	orderNumber := s(order["order_number"])
	email := c.Email

	f := startFakeSMTP(t)
	useSMTP(t, f)
	runNotifications(t)

	srcID := outflowID(t, "order.created", oid)
	row := notifRowFor(t, srcID)
	if row.status != "sent" {
		t.Fatalf("order.created notification status = %q, want sent", row.status)
	}
	if row.tenantID != tid() {
		t.Fatalf("notification tenant_id = %q, want %q", row.tenantID, tid())
	}
	if row.recipient != email {
		t.Fatalf("notification recipient = %q, want %q", row.recipient, email)
	}
	if row.templateKey != "order_confirmation" {
		t.Fatalf("template_key = %q, want order_confirmation", row.templateKey)
	}
	mails := f.messagesTo(email)
	if len(mails) == 0 {
		t.Fatalf("no email captured for %s", email)
	}
	mail := mails[len(mails)-1]
	if !strings.Contains(mail.body, orderNumber) {
		t.Fatalf("mail body does not contain order number %q:\n%s", orderNumber, mail.body)
	}
	if !strings.Contains(mail.body, "Subject: Order confirmation "+orderNumber) {
		t.Fatalf("mail subject does not contain order number:\n%s", mail.body)
	}
}

// UC-NOTIF-002：沙箱支付成功 → 支付成功邮件；再次 ProcessOnce 不重发（幂等）。
func TestNotificationPaymentConfirmationIdempotent(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "notif-pay-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "Pay Tee", "支付通知商品", 1500, 6, "USD")
	c := registerCustomer(t, "notif-pay")
	order := placeOrder(t, p, p.SKUs[0].Code, 2, "", &c)
	oid := s(order["id"])
	payOrder(t, c.Hdr, order)
	email := c.Email

	f := startFakeSMTP(t)
	useSMTP(t, f)
	runNotifications(t)

	srcID := outflowID(t, "order.paid", oid)
	row := notifRowFor(t, srcID)
	if row.status != "sent" {
		t.Fatalf("order.paid notification status = %q, want sent", row.status)
	}
	if row.recipient != email || row.templateKey != "payment_confirmation" {
		t.Fatalf("order.paid notification wrong: %+v", row)
	}
	if mails := f.messagesTo(email); len(mails) == 0 {
		t.Fatalf("no payment email captured for %s", email)
	}

	before := f.totalMessages()
	// 再次运行：已 sent 的事件不重发，pending 为空 → 不产生新邮件。
	runNotifications(t)
	if after := f.totalMessages(); after != before {
		t.Fatalf("idempotency violated: %d → %d messages", before, after)
	}
}

// UC-NOTIF-003：后台发货 → 已发货邮件含运单号；退款成功 → 退款邮件。
func TestNotificationShipmentAndRefundEmails(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "notif-ship-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "Ship Tee", "发货通知商品", 2000, 6, "USD")
	c := registerCustomer(t, "notif-ship")
	order := placeOrder(t, p, p.SKUs[0].Code, 2, "", &c)
	oid := s(order["id"])
	payOrder(t, c.Hdr, order)
	email := c.Email
	tracking := "1Z999AA10123456784"

	f := startFakeSMTP(t)
	useSMTP(t, f)

	// 发货
	st, ship := api(t, http.MethodPost, "/api/admin/v1/orders/"+oid+"/shipments", map[string]any{
		"carrier": "UPS", "tracking_number": tracking,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, ship, "admin ship")

	// 退款成功（全额，不回补库存）
	st, rf := api(t, http.MethodPost, "/api/admin/v1/orders/"+oid+"/refunds", map[string]any{
		"amount_minor": n(m(order["grand_total"])["amount_minor"]), "currency": "USD", "reason": "customer_return", "restock": false,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, rf, "admin refund")
	rfID := s(rf["id"])

	runNotifications(t)

	shipSrc := outflowID(t, "order.fulfillment_shipped", oid)
	if row := notifRowFor(t, shipSrc); row.status != "sent" || row.templateKey != "shipment_confirmation" {
		t.Fatalf("shipment notification wrong: %+v", row)
	}
	refSrc := outflowID(t, "refund.succeeded", rfID)
	if row := notifRowFor(t, refSrc); row.status != "sent" || row.templateKey != "refund_confirmation" {
		t.Fatalf("refund notification wrong: %+v", row)
	}

	mails := f.messagesTo(email)
	var shipMail, refundMail *capturedMail
	for i := range mails {
		m := &mails[i]
		if strings.Contains(m.body, "Tracking number: "+tracking) {
			shipMail = m
		}
		if strings.Contains(m.body, "processed a refund") {
			refundMail = m
		}
	}
	if shipMail == nil {
		t.Fatalf("shipment email (with tracking number) not captured; got %d mails", len(mails))
	}
	if refundMail == nil {
		t.Fatalf("refund email not captured; got %d mails", len(mails))
	}
}

// UC-NOTIF-004：发送失败重试（第一次失败第二次成功 → attempts 递增并最终 sent）；无收件人 → skipped；SMTP 禁用 → 不报错。
func TestNotificationRetryAndSkip(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "notif-retry-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "Retry Tee", "重试通知商品", 1800, 6, "USD")
	c := registerCustomer(t, "notif-retry")
	order := placeOrder(t, p, p.SKUs[0].Code, 1, "", &c)
	oid := s(order["id"])
	email := c.Email

	f := startFakeSMTP(t)
	base := notificationapp.NewSMTPSender(notificationapp.SMTPConfig{Host: f.host(), Port: f.port()})

	// 第一次发送失败
	env.srv.Notifications.Sender = &flakySender{base: base, fails: 1}
	runNotifications(t)
	srcID := outflowID(t, "order.created", oid)
	row := notifRowFor(t, srcID)
	if row.status != "pending" || row.attempts != 1 || row.lastError == nil {
		t.Fatalf("first failure should leave pending/attempts=1/last_error, got %+v", row)
	}
	if got := f.messagesTo(email); len(got) != 0 {
		t.Fatalf("failed send should not deliver, got %d mails", len(got))
	}

	// 第二次成功
	env.srv.Notifications.Sender = base
	runNotifications(t)
	row = notifRowFor(t, srcID)
	if row.status != "sent" || row.attempts != 2 {
		t.Fatalf("retry should send with attempts=2, got %+v", row)
	}
	if got := f.messagesTo(email); len(got) != 1 {
		t.Fatalf("expected 1 delivered mail after retry, got %d", len(got))
	}

	// 无收件人：order_id 不存在 → skipped（recipient 为空）
	f2 := startFakeSMTP(t)
	useSMTP(t, f2)
	evtID := insertOutboxEvent(t, "order.created", map[string]any{"order_id": ids.New(), "order_number": "ORD-NORECIP"})
	runNotifications(t)
	if row := notifRowFor(t, evtID); row.status != "skipped" || row.recipient != "" {
		t.Fatalf("no-recipient event should be skipped, got %+v", row)
	}

	// SMTP 禁用：Sender = nil → 不报错、直接跳过
	env.srv.Notifications.Sender = nil
	if res := runNotifications(t); res.Sent != 0 || res.Skipped != 0 || res.Failed != 0 {
		t.Fatalf("disabled SMTP should be a no-op, got %+v", res)
	}
}

// UC-NOTIF-004/005 健壮性补充：
// ① 单条事件收件人解析出错（order_id 非 UUID）只记录并跳过，不阻塞同批其它事件；
// ② dedupe_key 已存在（并发/重入）时 INSERT ... ON CONFLICT DO NOTHING 不触发发送（RowsAffected==0）。
func TestNotificationIngestRobustness(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "notif-rob-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "Robust Tee", "健壮性通知商品", 1900, 6, "USD")
	c := registerCustomer(t, "notif-rob")
	order := placeOrder(t, p, p.SKUs[0].Code, 1, "", &c)
	oid := s(order["id"])
	email := c.Email

	f := startFakeSMTP(t)
	useSMTP(t, f)

	// ① 病态事件（created_at 早于正常订单事件，排在同批最前）。
	badID := ids.New()
	badPayload, _ := json.Marshal(map[string]any{"order_id": "not-a-uuid", "order_number": "ORD-BAD"})
	sqlExec(t, `INSERT INTO platform.outbox (id, tenant_id, aggregate_type, aggregate_id, event_type, payload, created_at)
		VALUES ($1::uuid, $2::uuid, 'order', $3::uuid, 'order.created', $4::jsonb, now() - interval '5 seconds')`,
		badID, tid(), ids.New(), string(badPayload))

	runNotifications(t) // 不应因病态事件返回 error

	if mails := f.messagesTo(email); len(mails) != 1 {
		t.Fatalf("good event after bad event should still be sent: got %d mails", len(mails))
	}
	if n := sqlInt(t, `SELECT count(*) FROM notification.notifications WHERE tenant_id = $1::uuid AND source_event_id = $2::uuid`, tid(), badID); n != 0 {
		t.Fatalf("bad event should be skipped without a notification row, got %d rows", n)
	}

	// ② 同 dedupe_key 已存在（模拟并发重入：另一 source_event_id 先占用了 dedupe_key）。
	dupEvt := insertOutboxEvent(t, "order.created", map[string]any{
		"order_id": oid, "order_number": s(order["order_number"]),
		"total": map[string]any{"amount_minor": 1900, "currency": "USD"},
	})
	dedupe := dupEvt + ":order_confirmation"
	sqlExec(t, `INSERT INTO notification.notifications
		(tenant_id, id, template_key, recipient, subject, body_text, status, attempts,
		 source_event_id, source_event_type, dedupe_key)
		VALUES ($1::uuid, $2::uuid, 'order_confirmation', $3, 'dup', 'dup', 'sent', 0, $4::uuid, 'order.created', $5)`,
		tid(), ids.New(), email, ids.New(), dedupe)
	before := len(f.messagesTo(email))
	runNotifications(t)
	if after := len(f.messagesTo(email)); after != before {
		t.Fatalf("conflicting dedupe_key must not send: %d → %d mails", before, after)
	}
	if n := sqlInt(t, `SELECT count(*) FROM notification.notifications WHERE tenant_id = $1::uuid AND source_event_id = $2::uuid`, tid(), dupEvt); n != 0 {
		t.Fatalf("conflicting event should not insert a new row, got %d", n)
	}
}

// UC-NOTIF-005：租户隔离 —— 所有查询/写入带 tenant_id；其它租户上下文不串数据。
func TestNotificationTenantIsolation(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "notif-iso-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "Iso Tee", "隔离通知商品", 1600, 6, "USD")
	c := registerCustomer(t, "notif-iso")
	order := placeOrder(t, p, p.SKUs[0].Code, 1, "", &c)
	oid := s(order["id"])

	f := startFakeSMTP(t)
	useSMTP(t, f)
	runNotifications(t)

	srcID := outflowID(t, "order.created", oid)
	row := notifRowFor(t, srcID)
	if row.status != "sent" || row.tenantID != tid() {
		t.Fatalf("tenant A notification wrong: %+v", row)
	}
	before := f.totalMessages()

	otherTenant := "00000000-0000-7000-8000-000000000099"
	runNotificationsAs(t, otherTenant)
	if after := f.totalMessages(); after != before {
		t.Fatalf("other tenant triggered sends: %d → %d", before, after)
	}
	var n int64
	if err := env.db.Pool.QueryRow(context.Background(),
		`SELECT count(*) FROM notification.notifications WHERE tenant_id = $1::uuid`, otherTenant).Scan(&n); err != nil {
		t.Fatalf("count other-tenant notifications: %v", err)
	}
	if n != 0 {
		t.Fatalf("other tenant has %d notification rows, want 0", n)
	}
}
