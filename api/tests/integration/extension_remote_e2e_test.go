//go:build integration

// spec: UC-EXT-012, UC-EXT-013, UC-EXT-014, UC-EXT-015
package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
	"niceshoply/api/internal/platform/webhook"
)

// ---------- 模拟 Remote App（httptest TLS server）----------

type remoteAppReq struct {
	EventID    string
	DeliveryID string
	EventType  string
	Timestamp  int64
	Signature  string
	Body       []byte
}

type remoteApp struct {
	t   *testing.T
	srv *httptest.Server

	mu            sync.Mutex
	secret        string
	tenantBSecret string
	seen          map[string]bool // 去重键：deliveryID + "|" + eventID
	accepted      []remoteAppReq
	tenantBAccept []remoteAppReq
	duplicates    int
	badSignatures int
	failNext      bool

	cbCode  string
	cbState string
	cbHits  int
}

func newRemoteApp(t *testing.T) *remoteApp {
	t.Helper()
	ra := &remoteApp{t: t, seen: map[string]bool{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/callback", func(w http.ResponseWriter, r *http.Request) {
		ra.mu.Lock()
		defer ra.mu.Unlock()
		ra.cbCode = r.URL.Query().Get("code")
		ra.cbState = r.URL.Query().Get("state")
		ra.cbHits++
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("callback ok"))
	})
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		// 模拟 Remote App 后端的 token 端点占位（真实交换由测试直接调用 NiceShoply /api/ext/v1/oauth/token 完成）。
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	mux.HandleFunc("/admin/order-card", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<html>w13 slot</html>"))
	})
	mux.HandleFunc("/webhooks/order-paid", func(w http.ResponseWriter, r *http.Request) { ra.handleWebhook(w, r, false) })
	mux.HandleFunc("/webhooks/tenant-b", func(w http.ResponseWriter, r *http.Request) { ra.handleWebhook(w, r, true) })
	ra.srv = httptest.NewTLSServer(mux)
	return ra
}

func (ra *remoteApp) handleWebhook(w http.ResponseWriter, r *http.Request, tenantB bool) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	ts, _ := strconv.ParseInt(r.Header.Get("X-NiceShoply-Timestamp"), 10, 64)
	sig := r.Header.Get("X-NiceShoply-Signature")
	eventID := r.Header.Get("X-NiceShoply-Event-Id")
	deliveryID := r.Header.Get("X-NiceShoply-Delivery-Id")
	eventType := r.Header.Get("X-NiceShoply-Event-Type")
	ra.mu.Lock()
	defer ra.mu.Unlock()
	secret := ra.secret
	if tenantB {
		secret = ra.tenantBSecret
	}
	if secret == "" || !webhook.Verify(secret, ts, body, sig, time.Now()) {
		ra.badSignatures++
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("invalid signature"))
		return
	}
	if !tenantB && ra.failNext {
		ra.failNext = false
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte("simulated consumer outage"))
		return
	}
	if eventID == "" || deliveryID == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	key := deliveryID + "|" + eventID
	if ra.seen[key] {
		ra.duplicates++
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte("duplicate delivery"))
		return
	}
	ra.seen[key] = true
	rec := remoteAppReq{
		EventID: eventID, DeliveryID: deliveryID, EventType: eventType,
		Timestamp: ts, Signature: sig, Body: append([]byte(nil), body...),
	}
	if tenantB {
		ra.tenantBAccept = append(ra.tenantBAccept, rec)
	} else {
		ra.accepted = append(ra.accepted, rec)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"ok":true}`))
}

func (ra *remoteApp) setSecret(secret string) {
	ra.mu.Lock()
	defer ra.mu.Unlock()
	ra.secret = secret
}

func (ra *remoteApp) setTenantBSecret(secret string) {
	ra.mu.Lock()
	defer ra.mu.Unlock()
	ra.tenantBSecret = secret
}

func (ra *remoteApp) setFailNext(v bool) {
	ra.mu.Lock()
	defer ra.mu.Unlock()
	ra.failNext = v
}

func (ra *remoteApp) acceptedCount() int {
	ra.mu.Lock()
	defer ra.mu.Unlock()
	return len(ra.accepted)
}

func (ra *remoteApp) acceptedSnapshot() []remoteAppReq {
	ra.mu.Lock()
	defer ra.mu.Unlock()
	return append([]remoteAppReq(nil), ra.accepted...)
}

func (ra *remoteApp) duplicateCount() int {
	ra.mu.Lock()
	defer ra.mu.Unlock()
	return ra.duplicates
}

func (ra *remoteApp) badSignatureCount() int {
	ra.mu.Lock()
	defer ra.mu.Unlock()
	return ra.badSignatures
}

func (ra *remoteApp) tenantBAcceptedSnapshot() []remoteAppReq {
	ra.mu.Lock()
	defer ra.mu.Unlock()
	return append([]remoteAppReq(nil), ra.tenantBAccept...)
}

func (ra *remoteApp) oauthCallback() (code, state string) {
	ra.mu.Lock()
	defer ra.mu.Unlock()
	return ra.cbCode, ra.cbState
}

// rawReplay 把捕获到的 Webhook 请求原样重放给接收器（验证接收器按 delivery/event id 去重拒绝）。
func (ra *remoteApp) rawReplay(req remoteAppReq, path string) (int, string) {
	ra.t.Helper()
	httpReq, err := http.NewRequest(http.MethodPost, ra.srv.URL+path, bytes.NewReader(req.Body))
	if err != nil {
		ra.t.Fatalf("build raw replay request: %v", err)
	}
	httpReq.Header.Set("Content-Type", "application/json; charset=utf-8")
	httpReq.Header.Set("X-NiceShoply-Event-Id", req.EventID)
	httpReq.Header.Set("X-NiceShoply-Delivery-Id", req.DeliveryID)
	httpReq.Header.Set("X-NiceShoply-Timestamp", strconv.FormatInt(req.Timestamp, 10))
	httpReq.Header.Set("X-NiceShoply-Signature", req.Signature)
	httpReq.Header.Set("X-NiceShoply-Event-Type", req.EventType)
	resp, err := ra.srv.Client().Do(httpReq)
	if err != nil {
		ra.t.Fatalf("raw replay request: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return resp.StatusCode, string(body)
}

// ---------- 测试辅助 ----------

func extShortID() string {
	return strings.ReplaceAll(ids.New(), "-", "")[:10]
}

// remoteE2EManifest 构造 remote manifest：entry 带末尾斜杠（验证订阅 url 拼接去重斜杠），
// 声明 order.paid Webhook、order.details.card Admin Slot 与 OAuth。
func remoteE2EManifest(pluginID, base string) map[string]any {
	return map[string]any{
		"schemaVersion": "1",
		"id":            pluginID,
		"name":          "W13 Remote E2E",
		"description":   "W13 remote app end-to-end test extension",
		"vendor":        "W13",
		"version":       "1.0.0",
		"license":       "MIT",
		"compatibility": map[string]any{"niceshoply": ">=1.0.0 <2.0.0", "pluginApi": "1"},
		"runtime":       map[string]any{"type": "remote", "entry": base + "/"},
		"capabilities":  []any{"orders:read", "webhooks:subscribe", "admin:slot", "storage:kv"},
		"oauth": map[string]any{
			"authorizeUrl": base + "/oauth/authorize",
			"tokenUrl":     base + "/oauth/token",
			"scopes":       []any{"orders:read", "webhooks:subscribe", "admin:slot", "storage:kv"},
		},
		"webhooks": []any{
			map[string]any{"topic": "order.paid", "eventVersion": "1", "path": "/webhooks/order-paid"},
		},
		"adminUi": []any{
			map[string]any{"slot": "order.details.card", "entry": base + "/admin/order-card"},
		},
		"data": map[string]any{"kv": true, "disposition": "delete"},
	}
}

// remoteSlotManifest 构造只声明单个 Admin Slot 的 remote manifest。
func remoteSlotManifest(pluginID, base, slot string, capabilities []string) map[string]any {
	caps := make([]any, 0, len(capabilities))
	scopes := make([]any, 0, len(capabilities))
	for _, c := range capabilities {
		caps = append(caps, c)
		scopes = append(scopes, c)
	}
	return map[string]any{
		"schemaVersion": "1",
		"id":            pluginID,
		"name":          "W13 Slot Extension",
		"description":   "W13 admin slot test extension",
		"vendor":        "W13",
		"version":       "1.0.0",
		"license":       "MIT",
		"compatibility": map[string]any{"niceshoply": ">=1.0.0 <2.0.0", "pluginApi": "1"},
		"runtime":       map[string]any{"type": "remote", "entry": base + "/"},
		"capabilities":  caps,
		"oauth": map[string]any{
			"authorizeUrl": base + "/oauth/authorize",
			"tokenUrl":     base + "/oauth/token",
			"scopes":       scopes,
		},
		"adminUi": []any{
			map[string]any{"slot": slot, "entry": base + "/admin/" + slot},
		},
	}
}

type extSubRow struct {
	ID       string
	URL      string
	Secret   string
	Source   string
	PluginID string
	Active   bool
	Topics   []string
}

func loadExtensionSubscription(t *testing.T, installationID string) extSubRow {
	t.Helper()
	var r extSubRow
	err := env.db.Pool.QueryRow(context.Background(), `
		SELECT id::text, url, secret, active, source, coalesce(plugin_id, ''), event_types
		FROM platform.webhook_subscriptions
		WHERE tenant_id = $1::uuid AND installation_id = $2::uuid
		ORDER BY created_at, id LIMIT 1`, tid(), installationID).Scan(&r.ID, &r.URL, &r.Secret, &r.Active, &r.Source, &r.PluginID, &r.Topics)
	if err != nil {
		t.Fatalf("load extension subscription: %v", err)
	}
	return r
}

func insertOrderOutboxEvent(t *testing.T, tenantID, eventType string, payload map[string]any) string {
	t.Helper()
	id := ids.New()
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal outbox payload: %v", err)
	}
	sqlExec(t, `
		INSERT INTO platform.outbox (tenant_id, id, aggregate_type, aggregate_id, event_type, event_version, payload, status)
		VALUES ($1::uuid, $2::uuid, 'order', $2::uuid, $3, 1, $4::jsonb, 'pending')`, tenantID, id, eventType, string(b))
	return id
}

func runWebhooksOnce(t *testing.T, tenantID string) (int, int) {
	t.Helper()
	ctx := tenant.WithTenant(context.Background(), tenantID)
	// 集成测试共享默认租户：字母序靠前的用例（目录/购物车/搜索等）会遗留大量 pending outbox 事件，
	// 而 Dispatcher 每批最多处理 Batch(50) 条。循环执行直到队列排空（published < Batch），
	// 确保本用例新插入的事件被发布/投递，避免依赖队列余量的偶发失败。
	totalPublished, totalAttempts := 0, 0
	for round := 0; round < 100; round++ {
		published, attempts, err := env.srv.Webhooks.RunOnce(ctx)
		if err != nil {
			t.Fatalf("webhook RunOnce: %v", err)
		}
		totalPublished += published
		totalAttempts += attempts
		if published < env.srv.Webhooks.Batch {
			break
		}
	}
	return totalPublished, totalAttempts
}

func slotListContains(items []any, pluginID string) (map[string]any, bool) {
	for _, raw := range items {
		it := m(raw)
		if it != nil && s(it["plugin_id"]) == pluginID {
			return it, true
		}
	}
	return nil, false
}

func acceptedForEvent(reqs []remoteAppReq, eventID string) []remoteAppReq {
	out := make([]remoteAppReq, 0, 1)
	for _, r := range reqs {
		if r.EventID == eventID {
			out = append(out, r)
		}
	}
	return out
}

// ---------- UC-EXT-012：Webhook 订阅生命周期（启用/禁用/再启用/卸载/重装同步 + 管理端摘要不泄露 secret）----------

func TestExtensionRemoteAppWebhookLifecycle(t *testing.T) {
	hdr := adminAuth(t)
	pluginID := "com.w13test.life" + extShortID()
	base := "https://w13-life.example.test"
	instID := ""
	t.Cleanup(func() {
		if instID != "" {
			sqlExec(t, `UPDATE platform.webhook_subscriptions SET active = FALSE WHERE tenant_id = $1::uuid AND installation_id = $2::uuid`, tid(), instID)
		}
	})

	// 安装（installed 状态）：尚未启用不创建订阅
	st, inst := extInstallAPI(t, hdr, remoteE2EManifest(pluginID, base), nil)
	wantStatus(t, st, 201, inst, "install lifecycle extension")
	instID = s(inst["id"])
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.webhook_subscriptions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid`, tid(), instID); cnt != 0 {
		t.Fatalf("expected no webhook subscriptions before enable, got %d", cnt)
	}

	// 启用：按 manifest.webhooks[] 创建扩展订阅
	st, en := extEnableAPI(t, hdr, instID)
	wantStatus(t, st, 200, en, "enable lifecycle extension")
	sub1 := loadExtensionSubscription(t, instID)
	if sub1.Source != "extension" || sub1.PluginID != pluginID || !sub1.Active {
		t.Fatalf("unexpected subscription metadata: %+v", sub1)
	}
	if len(sub1.Topics) != 1 || sub1.Topics[0] != "order.paid" {
		t.Fatalf("unexpected subscription topics: %v", sub1.Topics)
	}
	if sub1.URL != base+"/webhooks/order-paid" {
		t.Fatalf("subscription url = %q, want trailing-slash-trimmed join %q", sub1.URL, base+"/webhooks/order-paid")
	}
	if !strings.HasPrefix(sub1.Secret, "whsec_") || len(sub1.Secret) != len("whsec_")+64 {
		t.Fatalf("unexpected webhook secret format (len=%d)", len(sub1.Secret))
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.webhook_subscriptions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid`, tid(), instID); cnt != 1 {
		t.Fatalf("expected exactly 1 extension subscription, got %d", cnt)
	}

	// 管理端订阅摘要：不含 secret（响应原文不得出现 secret）
	st, wh1 := api(t, http.MethodGet, "/api/admin/v1/extensions/"+instID+"/webhooks", nil, hdr)
	wantStatus(t, st, 200, wh1, "admin list extension webhooks")
	whItems := list(wh1["items"])
	if len(whItems) != 1 {
		t.Fatalf("expected 1 webhook summary, got %d", len(whItems))
	}
	whItem := m(whItems[0])
	if s(whItem["id"]) != sub1.ID || s(whItem["plugin_id"]) != pluginID || whItem["active"] != true || s(whItem["url"]) != sub1.URL {
		t.Fatalf("unexpected webhook summary item: %v", whItem)
	}
	if _, hasSecret := whItem["secret"]; hasSecret {
		t.Fatalf("webhook summary must not expose secret: %v", whItem)
	}
	rawWh, _ := json.Marshal(wh1)
	if strings.Contains(string(rawWh), sub1.Secret) {
		t.Fatalf("webhook summary response leaked secret")
	}

	// 非法重复启用（enabled → enabled 409）不得改动订阅与 secret（幂等）
	st, en2 := extEnableAPI(t, hdr, instID)
	wantStatus(t, st, 409, en2, "repeat enable rejected")
	wantErrCode(t, en2, "CONFLICT_STATE")
	subAfter409 := loadExtensionSubscription(t, instID)
	if subAfter409.ID != sub1.ID || subAfter409.Secret != sub1.Secret {
		t.Fatalf("rejected repeat enable must not rotate subscription secret")
	}

	// 先签发一个 slot session，用于验证禁用时被撤销
	orderID := ids.New()
	st, ssBefore := api(t, http.MethodPost, "/api/ext/v1/slot-session", map[string]any{
		"plugin_id": pluginID, "slot": "order.details.card", "resource_id": orderID,
	}, hdr)
	wantStatus(t, st, 200, ssBefore, "issue slot session before disable")

	// 禁用前先制造一条 pending 投递：Kill Switch 必须将其标记 dead（不再补投）
	pendingID := ids.New()
	sqlExec(t, `
		INSERT INTO platform.webhook_deliveries (tenant_id, id, subscription_id, event_id, event_type, url, payload, status, next_attempt_at)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, 'order.paid', $5, '{}'::jsonb, 'pending', now())`,
		tid(), pendingID, sub1.ID, ids.New(), sub1.URL)

	// 禁用（Kill Switch）：订阅 active=false，pending 投递置 dead，slot session 撤销
	st, dis := extDisableAPI(t, hdr, instID)
	wantStatus(t, st, 200, dis, "disable lifecycle extension")
	sub2 := loadExtensionSubscription(t, instID)
	if sub2.Active {
		t.Fatalf("expected subscription inactive after disable")
	}
	if got := sqlInt(t, `SELECT count(*) FROM platform.webhook_deliveries WHERE tenant_id = $1::uuid AND id = $2::uuid AND status = 'dead' AND last_error = 'subscription_disabled'`, tid(), pendingID); got != 1 {
		t.Fatalf("pending delivery should be cancelled to dead on disable, got %d", got)
	}
	if revoked := sqlInt(t, `SELECT count(*) FROM extension.slot_sessions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND revoked_at IS NOT NULL`, tid(), instID); revoked < 1 {
		t.Fatalf("expected slot sessions revoked on disable, got %d", revoked)
	}
	st, wh2 := api(t, http.MethodGet, "/api/admin/v1/extensions/"+instID+"/webhooks", nil, hdr)
	wantStatus(t, st, 200, wh2, "admin webhooks after disable")
	if items := list(wh2["items"]); len(items) != 1 || m(items[0])["active"] != false {
		t.Fatalf("expected inactive webhook summary after disable: %v", wh2)
	}

	// Dispatcher 投递过滤：订阅 inactive 时即使存在 pending 投递也跳过（不增加 attempts，不触发接收器）
	skipID := ids.New()
	sqlExec(t, `
		INSERT INTO platform.webhook_deliveries (tenant_id, id, subscription_id, event_id, event_type, url, payload, status, next_attempt_at)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, 'order.paid', $5, '{}'::jsonb, 'pending', now())`,
		tid(), skipID, sub2.ID, ids.New(), sub2.URL)
	runWebhooksOnce(t, tid())
	if got := sqlInt(t, `SELECT count(*) FROM platform.webhook_deliveries WHERE tenant_id = $1::uuid AND id = $2::uuid AND status = 'pending' AND attempts = 0`, tid(), skipID); got != 1 {
		t.Fatalf("inactive subscription delivery must be skipped by dispatcher, got %d", got)
	}
	sqlExec(t, `UPDATE platform.webhook_deliveries SET status = 'dead', last_error = 'test_skipped_inactive' WHERE tenant_id = $1::uuid AND id = $2::uuid`, tid(), skipID)

	// 重新启用：复用同一订阅行、重新 active、轮换 secret、取消的 pending 不补投
	st, re := extEnableAPI(t, hdr, instID)
	wantStatus(t, st, 200, re, "re-enable lifecycle extension")
	sub3 := loadExtensionSubscription(t, instID)
	if sub3.ID != sub1.ID || !sub3.Active {
		t.Fatalf("re-enable should reactivate the same subscription row: %+v", sub3)
	}
	if sub3.Secret == sub1.Secret || sub3.Secret == sub2.Secret || sub3.Secret == "" {
		t.Fatalf("re-enable must rotate webhook secret")
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.webhook_subscriptions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid`, tid(), instID); cnt != 1 {
		t.Fatalf("expected exactly 1 subscription row after re-enable, got %d", cnt)
	}
	if got := sqlInt(t, `SELECT count(*) FROM platform.webhook_deliveries WHERE tenant_id = $1::uuid AND id = $2::uuid AND status = 'dead'`, tid(), pendingID); got != 1 {
		t.Fatalf("cancelled delivery must stay dead after re-enable")
	}

	// 卸载：订阅全部 inactive（保留历史行）
	st, un := extUninstallAPI(t, hdr, instID)
	wantStatus(t, st, 200, un, "uninstall lifecycle extension")
	sub4 := loadExtensionSubscription(t, instID)
	if sub4.Active {
		t.Fatalf("expected subscription inactive after uninstall")
	}
	if active := sqlInt(t, `SELECT count(*) FROM platform.webhook_subscriptions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND active = TRUE`, tid(), instID); active != 0 {
		t.Fatalf("expected no active subscriptions after uninstall, got %d", active)
	}
	st, ssUn := api(t, http.MethodPost, "/api/ext/v1/slot-session", map[string]any{
		"plugin_id": pluginID, "slot": "order.details.card", "resource_id": orderID,
	}, hdr)
	wantStatus(t, st, 403, ssUn, "slot session after uninstall")
	wantErrCode(t, ssUn, "EXT_PLUGIN_DISABLED")

	// 重装（同 plugin_id 复用 installation 行）+ 启用：订阅仍只有 1 条，secret 再次轮换
	st, inst2 := extInstallAPI(t, hdr, remoteE2EManifest(pluginID, base), nil)
	wantStatus(t, st, 201, inst2, "reinstall lifecycle extension")
	if s(inst2["id"]) != instID {
		t.Fatalf("reinstall should reuse installation row: got %s want %s", s(inst2["id"]), instID)
	}
	st, _ = extEnableAPI(t, hdr, instID)
	wantStatus(t, st, 200, nil, "enable reinstalled lifecycle extension")
	sub5 := loadExtensionSubscription(t, instID)
	if sub5.ID != sub1.ID || !sub5.Active || sub5.Secret == sub3.Secret {
		t.Fatalf("reinstalled enable should reactivate and rotate secret: %+v", sub5)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.webhook_subscriptions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND source = 'extension'`, tid(), instID); cnt != 1 {
		t.Fatalf("expected 1 extension subscription after reinstall+enable, got %d", cnt)
	}
	st, _ = extUninstallAPI(t, hdr, instID)
	wantStatus(t, st, 200, nil, "final uninstall lifecycle extension")
}

// ---------- UC-EXT-014 / UC-EXT-015：Admin Slot session 签发 + Admin Slots 列表 API ----------

func TestExtensionAdminSlotSession(t *testing.T) {
	hdr := adminAuth(t)
	base := "https://w13-slot.example.test"
	sfx := extShortID()
	slotA := "com.w13test.slota" + sfx
	slotB := "com.w13test.slotb" + sfx
	slotC := "com.w13test.slotc" + sfx

	st, instA := extInstallAPI(t, hdr, remoteSlotManifest(slotA, base, "order.details.card", []string{"admin:slot", "storage:kv"}), nil)
	wantStatus(t, st, 201, instA, "install slot extension A")
	idA := s(instA["id"])
	st, instB := extInstallAPI(t, hdr, remoteSlotManifest(slotB, base, "settings.page", []string{"admin:slot"}), nil)
	wantStatus(t, st, 201, instB, "install slot extension B")
	idB := s(instB["id"])
	// C：manifest 声明 adminUi，但管理员安装时只授予 storage:kv（不含 admin:slot）
	st, instC := extInstallAPI(t, hdr, remoteSlotManifest(slotC, base, "order.details.card", []string{"admin:slot", "storage:kv"}),
		map[string]any{"granted_capabilities": []any{"storage:kv"}})
	wantStatus(t, st, 201, instC, "install slot extension C")
	idC := s(instC["id"])
	t.Cleanup(func() {
		for _, id := range []string{idA, idB, idC} {
			if id != "" {
				api(t, http.MethodDelete, "/api/admin/v1/extensions/"+id, nil, with(adminAuth(t), "Idempotency-Key", idemKey()))
			}
		}
	})
	for _, id := range []string{idA, idB, idC} {
		st, en := extEnableAPI(t, hdr, id)
		wantStatus(t, st, 200, en, "enable slot extension "+id)
	}

	orderID := ids.New()

	// 1) POST /api/ext/v1/slot-session（管理员 JWT + extensions:manage）签发成功
	st, ss := api(t, http.MethodPost, "/api/ext/v1/slot-session", map[string]any{
		"plugin_id": slotA, "slot": "order.details.card", "resource_id": orderID,
	}, hdr)
	wantStatus(t, st, 200, ss, "create admin slot session")
	tokenA := s(ss["session_token"])
	if !strings.HasPrefix(tokenA, "nsss_") || len(tokenA) != len("nsss_")+64 {
		t.Fatalf("unexpected slot session token format: %q", tokenA)
	}
	if s(ss["scope"]) != "admin:slot" || n(ss["expires_in"]) != 300 || s(ss["plugin_id"]) != slotA ||
		s(ss["slot"]) != "order.details.card" || s(ss["resource_id"]) != orderID {
		t.Fatalf("unexpected slot session response: %v", ss)
	}
	if _, has := ss["expires_at"]; has {
		t.Fatalf("SlotSession contract does not include expires_at: %v", ss)
	}
	// 数据库只存 SHA-256 hash，不存明文；TTL 约 300 秒；未撤销
	if got := sqlInt(t, `SELECT count(*) FROM extension.slot_sessions WHERE tenant_id = $1::uuid AND token_hash = $2 AND plugin_id = $3 AND slot = 'order.details.card' AND resource_id = $4 AND scope = 'admin:slot' AND revoked_at IS NULL AND expires_at > now() + interval '4 minutes' AND expires_at <= now() + interval '6 minutes'`,
		tid(), extTokenHash(tokenA), slotA, orderID); got != 1 {
		t.Fatalf("expected slot session row with hashed token and ~300s TTL, got %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM extension.slot_sessions WHERE tenant_id = $1::uuid AND token_hash = $2`, tid(), tokenA); got != 0 {
		t.Fatalf("plaintext session token must not be stored in DB")
	}

	// 2) GET /api/admin/v1/admin-slots：仅返回 enabled 且声明该 slot 的扩展（A；不含 B、C），每项含 entry_url + 现场签发 token
	st, l1 := api(t, http.MethodGet, "/api/admin/v1/admin-slots?slot=order.details.card&resource_id="+url.QueryEscape(orderID), nil, hdr)
	wantStatus(t, st, 200, l1, "admin list admin slots")
	items1 := list(l1["items"])
	itemA, ok := slotListContains(items1, slotA)
	if !ok {
		t.Fatalf("expected slot A in admin-slots list: %v", l1)
	}
	if _, found := slotListContains(items1, slotB); found {
		t.Fatalf("slot B (settings.page) must not appear in order.details.card list")
	}
	if _, found := slotListContains(items1, slotC); found {
		t.Fatalf("slot C (admin:slot not granted) must not appear in admin-slots list")
	}
	if s(itemA["entry_url"]) != base+"/admin/order.details.card" || s(itemA["slot"]) != "order.details.card" || s(itemA["resource_id"]) != orderID || n(itemA["expires_in"]) != 300 {
		t.Fatalf("unexpected admin slot item: %v", itemA)
	}
	tokenA2 := s(itemA["session_token"])
	if !strings.HasPrefix(tokenA2, "nsss_") || tokenA2 == tokenA {
		t.Fatalf("expected freshly issued distinct session token, got %q", tokenA2)
	}
	expiresAt, err := time.Parse(time.RFC3339Nano, s(itemA["expires_at"]))
	if err != nil {
		t.Fatalf("parse expires_at: %v", err)
	}
	if d := time.Until(expiresAt); d < 4*time.Minute || d > 6*time.Minute {
		t.Fatalf("expires_at out of expected window: %v (in %v)", expiresAt, d)
	}
	if got := sqlInt(t, `SELECT count(*) FROM extension.slot_sessions WHERE tenant_id = $1::uuid AND token_hash = $2 AND installation_id = $3::uuid AND resource_id = $4 AND revoked_at IS NULL`,
		tid(), extTokenHash(tokenA2), idA, orderID); got != 1 {
		t.Fatalf("expected hashed session row for admin-slots token, got %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM extension.slot_sessions WHERE tenant_id = $1::uuid AND token_hash = $2`, tid(), tokenA2); got != 0 {
		t.Fatalf("admin-slots plaintext session token must not be stored in DB")
	}
	// settings.page 列表只含 B
	st, l2 := api(t, http.MethodGet, "/api/admin/v1/admin-slots?slot=settings.page&resource_id="+url.QueryEscape(orderID), nil, hdr)
	wantStatus(t, st, 200, l2, "admin list admin slots settings.page")
	if _, ok := slotListContains(list(l2["items"]), slotB); !ok {
		t.Fatalf("expected slot B in settings.page list: %v", l2)
	}
	if _, ok := slotListContains(list(l2["items"]), slotA); ok {
		t.Fatalf("slot A must not appear in settings.page list")
	}

	// 3) C：admin:slot 未被授予 → 403 AUTH_FORBIDDEN
	st, ssC := api(t, http.MethodPost, "/api/ext/v1/slot-session", map[string]any{
		"plugin_id": slotC, "slot": "order.details.card", "resource_id": orderID,
	}, hdr)
	wantStatus(t, st, 403, ssC, "slot session for extension without granted admin:slot")
	wantErrCode(t, ssC, "AUTH_FORBIDDEN")

	// 4) 负例：slot-session
	st, nf := api(t, http.MethodPost, "/api/ext/v1/slot-session", map[string]any{
		"plugin_id": "com.w13test.missing" + sfx, "slot": "order.details.card", "resource_id": orderID,
	}, hdr)
	wantStatus(t, st, 404, nf, "slot session unknown plugin")
	wantErrCode(t, nf, "NOT_FOUND")
	st, undeclared := api(t, http.MethodPost, "/api/ext/v1/slot-session", map[string]any{
		"plugin_id": slotA, "slot": "settings.page", "resource_id": orderID,
	}, hdr)
	wantStatus(t, st, 400, undeclared, "slot session undeclared slot")
	wantErrCode(t, undeclared, "VALIDATION_FAILED")
	st, badSlot := api(t, http.MethodPost, "/api/ext/v1/slot-session", map[string]any{
		"plugin_id": slotA, "slot": "cart.footer", "resource_id": orderID,
	}, hdr)
	wantStatus(t, st, 400, badSlot, "slot session invalid slot enum")
	wantErrCode(t, badSlot, "VALIDATION_FAILED")
	st, emptyRes := api(t, http.MethodPost, "/api/ext/v1/slot-session", map[string]any{
		"plugin_id": slotA, "slot": "order.details.card", "resource_id": "",
	}, hdr)
	wantStatus(t, st, 400, emptyRes, "slot session empty resource_id")
	st, longRes := api(t, http.MethodPost, "/api/ext/v1/slot-session", map[string]any{
		"plugin_id": slotA, "slot": "order.details.card", "resource_id": strings.Repeat("x", 201),
	}, hdr)
	wantStatus(t, st, 400, longRes, "slot session overlong resource_id")
	st, unknownField := api(t, http.MethodPost, "/api/ext/v1/slot-session", map[string]any{
		"plugin_id": slotA, "slot": "order.details.card", "resource_id": orderID, "unexpected": true,
	}, hdr)
	wantStatus(t, st, 400, unknownField, "slot session unknown field")
	wantErrCode(t, unknownField, "VALIDATION_FAILED")

	// 扩展 access token（nsat_）不能调用 slot-session（必须管理员 JWT）→ 401
	verifier, challenge := extPKCE()
	state := "slotstate" + sfx
	st, az := api(t, http.MethodPost, "/api/ext/v1/oauth/authorize", map[string]any{
		"plugin_id": slotA, "redirect_uri": extTestRedirect, "scope": "admin:slot", "state": state,
		"code_challenge": challenge, "code_challenge_method": "S256",
	}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, az, "authorize slot extension A")
	st, tok, _ := formRequest(t, http.MethodPost, "/api/ext/v1/oauth/token", url.Values{
		"grant_type": {"authorization_code"}, "client_id": {slotA}, "code": {s(az["code"])},
		"code_verifier": {verifier}, "redirect_uri": {extTestRedirect},
	}, nil)
	wantStatus(t, st, 200, tok, "token for slot extension A")
	extAccess := s(tok["access_token"])
	st, extTokDenied := api(t, http.MethodPost, "/api/ext/v1/slot-session", map[string]any{
		"plugin_id": slotA, "slot": "order.details.card", "resource_id": orderID,
	}, bearer(extAccess))
	wantStatus(t, st, 401, extTokDenied, "extension token cannot create slot session")

	// 无权限管理员（缺 extensions:manage）→ 403 AUTH_FORBIDDEN
	email := "w13-limited-" + sfx + "@admin.example.test"
	createLimitedAdmin(t, email, "limited-pass-123", "w13_slot_reader", []string{"order:read"})
	st, login := api(t, http.MethodPost, "/api/admin/v1/auth/login", map[string]any{"email": email, "password": "limited-pass-123"}, nil)
	wantStatus(t, st, 200, login, "limited admin login")
	limHdr := bearer(s(login["access_token"]))
	st, limSS := api(t, http.MethodPost, "/api/ext/v1/slot-session", map[string]any{
		"plugin_id": slotA, "slot": "order.details.card", "resource_id": orderID,
	}, limHdr)
	wantStatus(t, st, 403, limSS, "limited admin slot session denied")
	wantErrCode(t, limSS, "AUTH_FORBIDDEN")
	st, limList := api(t, http.MethodGet, "/api/admin/v1/admin-slots?slot=order.details.card&resource_id="+url.QueryEscape(orderID), nil, limHdr)
	wantStatus(t, st, 403, limList, "limited admin admin-slots denied")
	wantErrCode(t, limList, "AUTH_FORBIDDEN")

	// 未认证 → 401
	st, noAuthSS := api(t, http.MethodPost, "/api/ext/v1/slot-session", map[string]any{
		"plugin_id": slotA, "slot": "order.details.card", "resource_id": orderID,
	}, nil)
	wantStatus(t, st, 401, noAuthSS, "anonymous slot session")
	st, noAuthList := api(t, http.MethodGet, "/api/admin/v1/admin-slots?slot=order.details.card&resource_id="+url.QueryEscape(orderID), nil, nil)
	wantStatus(t, st, 401, noAuthList, "anonymous admin-slots")

	// 负例：admin-slots 查询参数
	st, badListSlot := api(t, http.MethodGet, "/api/admin/v1/admin-slots?slot=cart.footer&resource_id="+url.QueryEscape(orderID), nil, hdr)
	wantStatus(t, st, 400, badListSlot, "admin-slots invalid slot")
	wantErrCode(t, badListSlot, "VALIDATION_FAILED")
	st, missingRes := api(t, http.MethodGet, "/api/admin/v1/admin-slots?slot=order.details.card", nil, hdr)
	wantStatus(t, st, 400, missingRes, "admin-slots missing resource_id")
	st, badRes := api(t, http.MethodGet, "/api/admin/v1/admin-slots?slot=order.details.card&resource_id="+url.QueryEscape("bad id"), nil, hdr)
	wantStatus(t, st, 400, badRes, "admin-slots invalid resource_id")

	// 5) 禁用 A：撤销其全部 slot session；slot-session 403 EXT_PLUGIN_DISABLED；admin-slots 不再包含 A
	st, disA := extDisableAPI(t, hdr, idA)
	wantStatus(t, st, 200, disA, "disable slot extension A")
	if got := sqlInt(t, `SELECT count(*) FROM extension.slot_sessions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND revoked_at IS NULL`, tid(), idA); got != 0 {
		t.Fatalf("expected all slot sessions revoked on disable, got %d unrevoked", got)
	}
	if total := sqlInt(t, `SELECT count(*) FROM extension.slot_sessions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid`, tid(), idA); total < 2 {
		t.Fatalf("expected slot session rows retained for audit after disable, got %d", total)
	}
	st, disSS := api(t, http.MethodPost, "/api/ext/v1/slot-session", map[string]any{
		"plugin_id": slotA, "slot": "order.details.card", "resource_id": orderID,
	}, hdr)
	wantStatus(t, st, 403, disSS, "slot session for disabled extension")
	wantErrCode(t, disSS, "EXT_PLUGIN_DISABLED")
	st, l3 := api(t, http.MethodGet, "/api/admin/v1/admin-slots?slot=order.details.card&resource_id="+url.QueryEscape(orderID), nil, hdr)
	wantStatus(t, st, 200, l3, "admin-slots after disable")
	if _, ok := slotListContains(list(l3["items"]), slotA); ok {
		t.Fatalf("disabled extension must not appear in admin-slots list")
	}

	// 6) 卸载 B：settings.page 列表不再包含 B
	st, unB := extUninstallAPI(t, hdr, idB)
	wantStatus(t, st, 200, unB, "uninstall slot extension B")
	idB = ""
	st, l4 := api(t, http.MethodGet, "/api/admin/v1/admin-slots?slot=settings.page&resource_id="+url.QueryEscape(orderID), nil, hdr)
	wantStatus(t, st, 200, l4, "admin-slots after uninstall B")
	if _, ok := slotListContains(list(l4["items"]), slotB); ok {
		t.Fatalf("uninstalled extension must not appear in admin-slots list")
	}
	// 清理 A（disabled → uninstalled 允许）与 C
	st, unA := extUninstallAPI(t, hdr, idA)
	wantStatus(t, st, 200, unA, "uninstall slot extension A")
	idA = ""
	st, unC := extUninstallAPI(t, hdr, idC)
	wantStatus(t, st, 200, unC, "uninstall slot extension C")
	idC = ""
	_ = idB
}

// ---------- UC-EXT-013：示例 Remote App 端到端（安装 → 启用 → OAuth → 调用 API → Slot → Webhook 投递/重放拒绝/管理端重放 → Kill Switch）----------

func TestExtensionRemoteAppEndToEnd(t *testing.T) {
	hdr := adminAuth(t)
	remote := newRemoteApp(t)
	defer remote.srv.Close()
	base := remote.srv.URL

	disp := env.srv.Webhooks
	origClient := disp.Client
	disp.Client = remote.srv.Client()
	defer func() { disp.Client = origClient }()

	pluginID := "com.w13test.e2e" + extShortID()
	instID := ""
	t.Cleanup(func() {
		if instID != "" {
			sqlExec(t, `UPDATE platform.webhook_subscriptions SET active = FALSE WHERE tenant_id = $1::uuid AND installation_id = $2::uuid`, tid(), instID)
		}
	})

	// 1) 管理员安装 remote manifest（含 oauth / webhooks / adminUi / capabilities）
	st, inst := extInstallAPI(t, hdr, remoteE2EManifest(pluginID, base), nil)
	wantStatus(t, st, 201, inst, "install remote e2e extension")
	instID = s(inst["id"])
	if s(inst["status"]) != "installed" || s(inst["runtime_type"]) != "remote" {
		t.Fatalf("unexpected installation: %v", inst)
	}
	st, en := extEnableAPI(t, hdr, instID)
	wantStatus(t, st, 200, en, "enable remote e2e extension")
	if s(en["status"]) != "enabled" {
		t.Fatalf("expected enabled status, got %v", en)
	}

	// 启用后：platform.webhook_subscriptions 出现该 installation 的扩展订阅
	sub := loadExtensionSubscription(t, instID)
	if sub.Source != "extension" || sub.PluginID != pluginID || !sub.Active || len(sub.Topics) != 1 || sub.Topics[0] != "order.paid" {
		t.Fatalf("unexpected extension subscription: %+v", sub)
	}
	if sub.URL != base+"/webhooks/order-paid" {
		t.Fatalf("subscription url = %q, want %q", sub.URL, base+"/webhooks/order-paid")
	}
	if sub.Secret == "" || !strings.HasPrefix(sub.Secret, "whsec_") {
		t.Fatalf("subscription secret missing or malformed")
	}

	// 2) OAuth 授权（scope 子集）：admin authorize → Remote App 回调拿到 code/state → PKCE 换 token → 调用 KV API
	verifier, challenge := extPKCE()
	state := "w13state" + extShortID()
	redirectURI := base + "/oauth/callback"
	st, az := api(t, http.MethodPost, "/api/ext/v1/oauth/authorize", map[string]any{
		"plugin_id": pluginID, "redirect_uri": redirectURI, "scope": "orders:read storage:kv", "state": state,
		"code_challenge": challenge, "code_challenge_method": "S256",
	}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, az, "oauth authorize remote e2e")
	redirectTo := s(az["redirect_to"])
	if !strings.HasPrefix(redirectTo, redirectURI+"?") {
		t.Fatalf("unexpected redirect_to: %q", redirectTo)
	}
	// 模拟 Remote App 前端收到 redirect_to：访问回调地址，后端捕获 code/state
	resp, err := remote.srv.Client().Get(redirectTo)
	if err != nil {
		t.Fatalf("follow oauth redirect: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("oauth callback status = %d, want 200", resp.StatusCode)
	}
	cbCode, cbState := remote.oauthCallback()
	if cbState != state || cbCode == "" || cbCode != s(az["code"]) {
		t.Fatalf("oauth callback mismatch: code=%q state=%q want state=%q", cbCode, cbState, state)
	}
	// Remote App 后端用测试持有的 PKCE code_verifier 交换 access token
	st, tok, _ := formRequest(t, http.MethodPost, "/api/ext/v1/oauth/token", url.Values{
		"grant_type": {"authorization_code"}, "client_id": {pluginID}, "code": {cbCode},
		"code_verifier": {verifier}, "redirect_uri": {redirectURI},
	}, nil)
	wantStatus(t, st, 200, tok, "oauth token exchange remote e2e")
	access := s(tok["access_token"])
	if !strings.HasPrefix(access, "nsat_") {
		t.Fatalf("unexpected access token: %q", access)
	}
	if scope := s(tok["scope"]); !strings.Contains(scope, "storage:kv") || !strings.Contains(scope, "orders:read") {
		t.Fatalf("unexpected token scope: %q", scope)
	}
	// 调用授权 API：KV PUT / GET
	st, put := api(t, http.MethodPut, "/api/ext/v1/data/kv/w13-order-paid", map[string]any{
		"value": map[string]any{"hook": "order.paid", "enabled": true},
	}, with(bearer(access), "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, put, "extension kv put with oauth token")
	st, got := api(t, http.MethodGet, "/api/ext/v1/data/kv/w13-order-paid", nil, bearer(access))
	wantStatus(t, st, 200, got, "extension kv get with oauth token")
	if kv, ok := m(got["value"])["enabled"].(bool); !ok || !kv {
		t.Fatalf("unexpected kv value: %v", got)
	}
	// 缩小 scope 的令牌不能调用 KV（403 AUTH_INSUFFICIENT_SCOPE）
	verifier2, challenge2 := extPKCE()
	st, az2 := api(t, http.MethodPost, "/api/ext/v1/oauth/authorize", map[string]any{
		"plugin_id": pluginID, "redirect_uri": redirectURI, "scope": "orders:read", "state": "w13state2" + extShortID(),
		"code_challenge": challenge2, "code_challenge_method": "S256",
	}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, az2, "oauth authorize narrow scope")
	st, tok2, _ := formRequest(t, http.MethodPost, "/api/ext/v1/oauth/token", url.Values{
		"grant_type": {"authorization_code"}, "client_id": {pluginID}, "code": {s(az2["code"])},
		"code_verifier": {verifier2}, "redirect_uri": {redirectURI},
	}, nil)
	wantStatus(t, st, 200, tok2, "oauth token narrow scope")
	st, deniedKV := api(t, http.MethodPut, "/api/ext/v1/data/kv/w13-denied", map[string]any{"value": "x"},
		with(bearer(s(tok2["access_token"])), "Idempotency-Key", idemKey()))
	wantStatus(t, st, 403, deniedKV, "kv put without storage:kv scope")
	wantErrCode(t, deniedKV, "AUTH_INSUFFICIENT_SCOPE")

	// 3) Admin Slot：POST /api/ext/v1/slot-session + GET /api/admin/v1/admin-slots
	orderID := ids.New()
	st, ss := api(t, http.MethodPost, "/api/ext/v1/slot-session", map[string]any{
		"plugin_id": pluginID, "slot": "order.details.card", "resource_id": orderID,
	}, hdr)
	wantStatus(t, st, 200, ss, "e2e create slot session")
	if s(ss["scope"]) != "admin:slot" || n(ss["expires_in"]) <= 0 || n(ss["expires_in"]) != 300 ||
		s(ss["plugin_id"]) != pluginID || s(ss["slot"]) != "order.details.card" || s(ss["resource_id"]) != orderID {
		t.Fatalf("unexpected slot session response: %v", ss)
	}
	if !strings.HasPrefix(s(ss["session_token"]), "nsss_") {
		t.Fatalf("unexpected slot session token: %v", ss["session_token"])
	}
	st, slots := api(t, http.MethodGet, "/api/admin/v1/admin-slots?slot=order.details.card&resource_id="+url.QueryEscape(orderID), nil, hdr)
	wantStatus(t, st, 200, slots, "e2e admin-slots")
	slotItem, ok := slotListContains(list(slots["items"]), pluginID)
	if !ok {
		t.Fatalf("expected plugin in admin-slots list: %v", slots)
	}
	if s(slotItem["entry_url"]) != base+"/admin/order-card" {
		t.Fatalf("unexpected admin slot entry_url: %v", slotItem["entry_url"])
	}
	if !strings.HasPrefix(s(slotItem["session_token"]), "nsss_") || n(slotItem["expires_in"]) != 300 || s(slotItem["expires_at"]) == "" {
		t.Fatalf("unexpected admin slot session fields: %v", slotItem)
	}
	// DB 中只存 hash（不是明文），过期时间合理
	if got := sqlInt(t, `SELECT count(*) FROM extension.slot_sessions WHERE tenant_id = $1::uuid AND token_hash = $2 AND expires_at > now() + interval '4 minutes' AND expires_at <= now() + interval '6 minutes'`,
		tid(), extTokenHash(s(slotItem["session_token"]))); got != 1 {
		t.Fatalf("admin-slots token hash row missing or expiry unreasonable: %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM extension.slot_sessions WHERE tenant_id = $1::uuid AND token_hash = $2`, tid(), s(ss["session_token"])); got != 0 {
		t.Fatalf("slot session plaintext token must not be stored")
	}

	// 4) Webhook 投递：插入 order.paid 事件 → Dispatcher.RunOnce → 接收器验签 + 重放拒绝
	remote.setSecret(sub.Secret)
	event1 := insertOrderOutboxEvent(t, tid(), "order.paid", map[string]any{"order_id": orderID, "status": "paid"})
	published, attempts := runWebhooksOnce(t, tid())
	if published < 1 || attempts < 1 {
		t.Fatalf("expected webhook dispatch activity, got published=%d attempts=%d", published, attempts)
	}
	accepted := remote.acceptedSnapshot()
	recs1 := acceptedForEvent(accepted, event1)
	if len(recs1) != 1 {
		t.Fatalf("expected 1 accepted webhook delivery for event1, got %d (total %d)", len(recs1), len(accepted))
	}
	req1 := recs1[0]
	if req1.EventID != event1 || req1.EventType != "order.paid" || req1.DeliveryID == "" {
		t.Fatalf("unexpected delivered webhook: %+v", req1)
	}
	// 独立验签：用 DB 订阅 secret 与 platform/webhook.Verify 校验签名（接收器内部已验签成功才会接收）
	if remote.badSignatureCount() != 0 {
		t.Fatalf("receiver saw %d bad signatures", remote.badSignatureCount())
	}
	if !webhook.Verify(sub.Secret, req1.Timestamp, req1.Body, req1.Signature, time.Now()) {
		t.Fatalf("webhook.Verify returned false for delivered request")
	}
	// 篡改 body 验签失败；时间戳超出 ±300s 重放窗口验签失败
	tampered := append([]byte(nil), req1.Body...)
	tampered = append(tampered, []byte(" ")...)
	if webhook.Verify(sub.Secret, req1.Timestamp, tampered, req1.Signature, time.Now()) {
		t.Fatalf("tampered body must fail signature verification")
	}
	if webhook.Verify(sub.Secret, req1.Timestamp, req1.Body, req1.Signature, time.Unix(req1.Timestamp+301, 0)) {
		t.Fatalf("timestamp outside +300s window must fail verification")
	}
	if webhook.Verify(sub.Secret, req1.Timestamp, req1.Body, req1.Signature, time.Unix(req1.Timestamp-301, 0)) {
		t.Fatalf("timestamp outside -300s window must fail verification")
	}
	// 信封内容校验
	var envl map[string]any
	if err := json.Unmarshal(req1.Body, &envl); err != nil {
		t.Fatalf("webhook body not JSON: %v", err)
	}
	if s(envl["id"]) != event1 || s(envl["type"]) != "order.paid" || s(envl["tenant_id"]) != tid() || s(envl["source"]) != "niceshoply" || !strings.HasPrefix(s(envl["subject"]), "order/") {
		t.Fatalf("unexpected webhook envelope: %v", envl)
	}
	if s(m(envl["data"])["order_id"]) != orderID {
		t.Fatalf("unexpected envelope data: %v", envl["data"])
	}
	// 同一请求原样重放（同 delivery id + event id）→ 接收器去重拒绝
	replayStatus, replayBody := remote.rawReplay(req1, "/webhooks/order-paid")
	if replayStatus != http.StatusConflict {
		t.Fatalf("verbatim replay must be rejected with 409, got %d (%s)", replayStatus, replayBody)
	}
	if remote.duplicateCount() != 1 {
		t.Fatalf("expected duplicate counter 1, got %d", remote.duplicateCount())
	}
	if recs := acceptedForEvent(remote.acceptedSnapshot(), event1); len(recs) != 1 {
		t.Fatalf("verbatim replay must not create a second accepted delivery for event1, got %d", len(recs))
	}
	// 投递记录状态 delivered，attempts >= 1
	if got := sqlInt(t, `SELECT count(*) FROM platform.webhook_deliveries WHERE tenant_id = $1::uuid AND subscription_id = $2::uuid AND event_id = $3::uuid AND status = 'delivered' AND attempts >= 1`,
		tid(), sub.ID, event1); got != 1 {
		t.Fatalf("expected delivered delivery record for event1, got %d", got)
	}
	deliveredID1 := ""
	if err := env.db.Pool.QueryRow(context.Background(), `SELECT id::text FROM platform.webhook_deliveries WHERE tenant_id = $1::uuid AND subscription_id = $2::uuid AND event_id = $3::uuid AND status = 'delivered'`, tid(), sub.ID, event1).Scan(&deliveredID1); err != nil {
		t.Fatalf("query delivered delivery id: %v", err)
	}
	// 非 dead 状态不可重放（409 CONFLICT_STATE）
	st, replayDelivered := api(t, http.MethodPost, "/api/admin/v1/webhook-deliveries/"+deliveredID1+"/replay", nil, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 409, replayDelivered, "replay delivered delivery rejected")
	wantErrCode(t, replayDelivered, "CONFLICT_STATE")

	// 5) 管理端重放（DLQ dead → replay → 新投递 ID、同事件 ID → 接收器接受新投递）
	remote.setFailNext(true)
	event2 := insertOrderOutboxEvent(t, tid(), "order.paid", map[string]any{"order_id": orderID, "status": "paid", "seq": 2})
	runWebhooksOnce(t, tid())
	deadID := ""
	if err := env.db.Pool.QueryRow(context.Background(), `SELECT id::text FROM platform.webhook_deliveries WHERE tenant_id = $1::uuid AND subscription_id = $2::uuid AND event_id = $3::uuid AND status = 'dead'`, tid(), sub.ID, event2).Scan(&deadID); err != nil {
		t.Fatalf("expected dead delivery for event2 after simulated outage: %v", err)
	}
	if recs := acceptedForEvent(remote.acceptedSnapshot(), event2); len(recs) != 0 {
		t.Fatalf("failed delivery must not be accepted: %d", len(recs))
	}
	st, rep := api(t, http.MethodPost, "/api/admin/v1/webhook-deliveries/"+deadID+"/replay", nil, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, rep, "admin replay dead delivery")
	newDeliveryID := s(rep["id"])
	if newDeliveryID == "" || newDeliveryID == deadID {
		t.Fatalf("replay must issue a new delivery id: old=%q new=%q", deadID, newDeliveryID)
	}
	if s(rep["event_id"]) != event2 || s(rep["status"]) != "pending" {
		t.Fatalf("unexpected replay response: %v", rep)
	}
	runWebhooksOnce(t, tid())
	accepted = remote.acceptedSnapshot()
	recs2 := acceptedForEvent(accepted, event2)
	if len(recs2) != 1 {
		t.Fatalf("expected 1 accepted delivery for event2 after replay, got %d (total %d)", len(recs2), len(accepted))
	}
	req2 := recs2[0]
	if req2.EventID != event2 || req2.DeliveryID != newDeliveryID || req2.DeliveryID == req1.DeliveryID {
		t.Fatalf("unexpected replayed delivery: %+v", req2)
	}
	if !webhook.Verify(sub.Secret, req2.Timestamp, req2.Body, req2.Signature, time.Now()) {
		t.Fatalf("replayed delivery signature invalid")
	}
	if got := sqlInt(t, `SELECT count(*) FROM platform.webhook_deliveries WHERE tenant_id = $1::uuid AND id = $2::uuid AND status = 'delivered' AND attempts >= 2`,
		tid(), newDeliveryID); got != 1 {
		t.Fatalf("replayed delivery record should be delivered with attempts>=2, got %d", got)
	}

	// 6) 事件类型不匹配不投递（扩展订阅只订阅 order.paid；order.created 不产生该订阅投递）
	mismatch := insertOrderOutboxEvent(t, tid(), "order.created", map[string]any{"order_id": orderID})
	runWebhooksOnce(t, tid())
	if recs := acceptedForEvent(remote.acceptedSnapshot(), mismatch); len(recs) != 0 {
		t.Fatalf("mismatched event type must not be delivered: %d", len(recs))
	}
	if got := sqlInt(t, `SELECT count(*) FROM platform.webhook_deliveries WHERE tenant_id = $1::uuid AND subscription_id = $2::uuid AND event_id = $3::uuid`, tid(), sub.ID, mismatch); got != 0 {
		t.Fatalf("mismatched event must not create delivery for extension subscription, got %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM platform.outbox WHERE tenant_id = $1::uuid AND id = $2::uuid AND status = 'published'`, tid(), mismatch); got != 1 {
		t.Fatalf("mismatched outbox event should still be marked published")
	}

	// 7) 租户隔离：租户 B 的同 topic 订阅/事件只投递给租户 B，不影响租户 A 的接收器与订阅
	tenantB := ids.New()
	subB := ids.New()
	secretB := "whsec_tenantb_" + extShortID()
	remote.setTenantBSecret(secretB)
	sqlExec(t, `INSERT INTO platform.webhook_subscriptions (tenant_id, id, url, secret, event_types, active, source) VALUES ($1::uuid, $2::uuid, $3, $4, ARRAY['order.paid'], TRUE, 'merchant')`,
		tenantB, subB, base+"/webhooks/tenant-b", secretB)
	t.Cleanup(func() {
		sqlExec(t, `UPDATE platform.webhook_subscriptions SET active = FALSE WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantB, subB)
	})
	eventB := insertOrderOutboxEvent(t, tenantB, "order.paid", map[string]any{"order_id": ids.New()})
	runWebhooksOnce(t, tenantB)
	tb := remote.tenantBAcceptedSnapshot()
	if len(tb) != 1 || tb[0].EventID != eventB {
		t.Fatalf("tenant B delivery mismatch: %+v", tb)
	}
	if !webhook.Verify(secretB, tb[0].Timestamp, tb[0].Body, tb[0].Signature, time.Now()) {
		t.Fatalf("tenant B signature invalid")
	}
	var envlB map[string]any
	if err := json.Unmarshal(tb[0].Body, &envlB); err != nil || s(envlB["tenant_id"]) != tenantB {
		t.Fatalf("tenant B envelope tenant mismatch: %v", envlB)
	}
	if recs := acceptedForEvent(remote.acceptedSnapshot(), eventB); len(recs) != 0 {
		t.Fatalf("tenant B events must not reach tenant A receiver, got %d", len(recs))
	}

	// 8) Kill Switch：禁用扩展 → 订阅 inactive → 新 order.paid 事件 + RunOnce 不再投递
	st, dis := extDisableAPI(t, hdr, instID)
	wantStatus(t, st, 200, dis, "disable remote e2e extension")
	subDisabled := loadExtensionSubscription(t, instID)
	if subDisabled.Active {
		t.Fatalf("expected webhook subscription inactive after disable")
	}
	event3 := insertOrderOutboxEvent(t, tid(), "order.paid", map[string]any{"order_id": orderID, "seq": 3})
	runWebhooksOnce(t, tid())
	if recs := acceptedForEvent(remote.acceptedSnapshot(), event3); len(recs) != 0 {
		t.Fatalf("disabled extension must not receive webhook deliveries, got %d", len(recs))
	}
	if got := sqlInt(t, `SELECT count(*) FROM platform.webhook_deliveries WHERE tenant_id = $1::uuid AND subscription_id = $2::uuid AND event_id = $3::uuid`, tid(), sub.ID, event3); got != 0 {
		t.Fatalf("disabled subscription must not create deliveries, got %d", got)
	}
	// 禁用后 slot-session 403 EXT_PLUGIN_DISABLED；admin-slots 不再返回该扩展
	st, disSS := api(t, http.MethodPost, "/api/ext/v1/slot-session", map[string]any{
		"plugin_id": pluginID, "slot": "order.details.card", "resource_id": orderID,
	}, hdr)
	wantStatus(t, st, 403, disSS, "slot session after disable")
	wantErrCode(t, disSS, "EXT_PLUGIN_DISABLED")
	st, slotsDisabled := api(t, http.MethodGet, "/api/admin/v1/admin-slots?slot=order.details.card&resource_id="+url.QueryEscape(orderID), nil, hdr)
	wantStatus(t, st, 200, slotsDisabled, "admin-slots after disable")
	if _, ok := slotListContains(list(slotsDisabled["items"]), pluginID); ok {
		t.Fatalf("disabled extension must not be listed in admin-slots")
	}

	// 9) 重新启用：secret 已轮换；新事件可投递且用新 secret 验签通过（旧 secret 失效）
	st, re := extEnableAPI(t, hdr, instID)
	wantStatus(t, st, 200, re, "re-enable remote e2e extension")
	subNew := loadExtensionSubscription(t, instID)
	if subNew.ID != sub.ID || !subNew.Active {
		t.Fatalf("re-enable should reactivate same subscription row")
	}
	if subNew.Secret == sub.Secret || subNew.Secret == "" {
		t.Fatalf("re-enable must rotate webhook secret")
	}
	remote.setSecret(subNew.Secret)
	event4 := insertOrderOutboxEvent(t, tid(), "order.paid", map[string]any{"order_id": orderID, "seq": 4})
	runWebhooksOnce(t, tid())
	accepted = remote.acceptedSnapshot()
	recs4 := acceptedForEvent(accepted, event4)
	if len(recs4) != 1 {
		t.Fatalf("expected 1 accepted delivery for event4 after re-enable, got %d (total %d)", len(recs4), len(accepted))
	}
	req4 := recs4[0]
	if req4.EventID != event4 {
		t.Fatalf("unexpected post-reenable delivery event: %+v", req4)
	}
	if !webhook.Verify(subNew.Secret, req4.Timestamp, req4.Body, req4.Signature, time.Now()) {
		t.Fatalf("post-reenable delivery must verify with rotated secret")
	}
	if webhook.Verify(sub.Secret, req4.Timestamp, req4.Body, req4.Signature, time.Now()) {
		t.Fatalf("old secret must not verify post-reenable delivery")
	}

	// 10) 卸载：该 installation 的扩展订阅全部 inactive
	st, un := extUninstallAPI(t, hdr, instID)
	wantStatus(t, st, 200, un, "uninstall remote e2e extension")
	if active := sqlInt(t, `SELECT count(*) FROM platform.webhook_subscriptions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND active = TRUE`, tid(), instID); active != 0 {
		t.Fatalf("expected all extension subscriptions inactive after uninstall, got %d", active)
	}
	st, whFinal := api(t, http.MethodGet, "/api/admin/v1/extensions/"+instID+"/webhooks", nil, hdr)
	wantStatus(t, st, 200, whFinal, "admin webhooks after uninstall")
	if items := list(whFinal["items"]); len(items) != 1 || m(items[0])["active"] != false {
		t.Fatalf("expected inactive webhook summary after uninstall: %v", whFinal)
	}
	rawFinal, _ := json.Marshal(whFinal)
	if strings.Contains(string(rawFinal), subNew.Secret) {
		t.Fatalf("webhook summary leaked secret after uninstall")
	}
}
