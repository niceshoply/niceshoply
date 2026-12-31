//go:build integration

// spec: UC-EXT-039
package integration

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	extapp "niceshoply/api/internal/extension/app"
	"niceshoply/api/internal/platform/config"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
	"niceshoply/api/internal/platform/webhook"
)

// ---------- W22 包管理升级/回滚与 Webhook / Slot session 同步辅助 ----------

type w22Hit struct {
	Path      string
	EventID   string
	EventType string
	Timestamp int64
	Signature string
	Body      []byte
}

type w22Receiver struct {
	srv *httptest.Server
	mu  sync.Mutex
	hit []w22Hit
}

func newW22Receiver(t *testing.T) *w22Receiver {
	t.Helper()
	r := &w22Receiver{}
	r.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(req.Body, 1<<20))
		ts, _ := strconv.ParseInt(req.Header.Get("X-NiceShoply-Timestamp"), 10, 64)
		r.mu.Lock()
		r.hit = append(r.hit, w22Hit{
			Path:      req.URL.Path,
			EventID:   req.Header.Get("X-NiceShoply-Event-Id"),
			EventType: req.Header.Get("X-NiceShoply-Event-Type"),
			Timestamp: ts,
			Signature: req.Header.Get("X-NiceShoply-Signature"),
			Body:      append([]byte(nil), body...),
		})
		r.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	return r
}

func (r *w22Receiver) snapshot() []w22Hit {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]w22Hit(nil), r.hit...)
}

func (r *w22Receiver) byEvent(eventID string) []w22Hit {
	all := r.snapshot()
	out := make([]w22Hit, 0, 1)
	for _, h := range all {
		if h.EventID == eventID {
			out = append(out, h)
		}
	}
	return out
}

func w22OverrideDispatcherClient(t *testing.T, receiver *w22Receiver) {
	t.Helper()
	disp := env.srv.Webhooks
	orig := disp.Client
	disp.Client = receiver.srv.Client()
	t.Cleanup(func() { disp.Client = orig })
}

type w22Sub struct {
	ID       string
	URL      string
	Secret   string
	Source   string
	PluginID string
	Active   bool
	Topics   []string
}

func w22LoadSubs(t *testing.T, tenantID, installationID string) []w22Sub {
	t.Helper()
	rows, err := env.db.Pool.Query(context.Background(), `
		SELECT id::text, url, secret, active, source, coalesce(plugin_id, ''), event_types
		FROM platform.webhook_subscriptions
		WHERE tenant_id = $1::uuid AND installation_id = $2::uuid
		ORDER BY created_at, id`, tenantID, installationID)
	if err != nil {
		t.Fatalf("load extension subscriptions: %v", err)
	}
	defer rows.Close()
	out := make([]w22Sub, 0, 2)
	for rows.Next() {
		var sb w22Sub
		if err := rows.Scan(&sb.ID, &sb.URL, &sb.Secret, &sb.Active, &sb.Source, &sb.PluginID, &sb.Topics); err != nil {
			t.Fatalf("scan extension subscription: %v", err)
		}
		out = append(out, sb)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate extension subscriptions: %v", err)
	}
	return out
}

func w22FindTopic(t *testing.T, subs []w22Sub, topic string) w22Sub {
	t.Helper()
	var matched []w22Sub
	for _, sb := range subs {
		for _, tp := range sb.Topics {
			if tp == topic {
				matched = append(matched, sb)
				break
			}
		}
	}
	if len(matched) != 1 {
		t.Fatalf("expected exactly 1 subscription for topic %s, got %d in %+v", topic, len(matched), subs)
	}
	return matched[0]
}

func w22ActiveSubCount(subs []w22Sub) int {
	n := 0
	for _, sb := range subs {
		if sb.Active {
			n++
		}
	}
	return n
}

func w22BaseCaps(extra ...string) []string {
	caps := []string{"orders:read", "webhooks:subscribe", "admin:slot", "storage:kv"}
	return append(caps, extra...)
}

func w22AdminOrderSlot(base string) []map[string]any {
	return []map[string]any{{"slot": "order.details.card", "entry": base + "/admin/order-card"}}
}

func w22Hook(topic, path string) map[string]any {
	return map[string]any{"topic": topic, "eventVersion": "1", "path": path}
}

// w22RemoteManifest 构造带 OAuth / 可选 webhooks / 可选 adminUi 的 remote manifest。
func w22RemoteManifest(pluginID, version, base string, webhooks, adminUI []map[string]any, caps []string) map[string]any {
	capsAny := make([]any, len(caps))
	scopesAny := make([]any, len(caps))
	for i, c := range caps {
		capsAny[i] = c
		scopesAny[i] = c
	}
	m := map[string]any{
		"schemaVersion": "1",
		"id":            pluginID,
		"name":          "W22 Package Webhook Sync",
		"description":   "W22 upgrade/rollback webhook and slot session sync test extension",
		"vendor":        "W22",
		"version":       version,
		"license":       "MIT",
		"compatibility": map[string]any{"niceshoply": ">=1.0.0 <2.0.0", "pluginApi": "1"},
		"runtime":       map[string]any{"type": "remote", "entry": base + "/"},
		"capabilities":  capsAny,
		"oauth": map[string]any{
			"authorizeUrl": base + "/oauth/authorize",
			"tokenUrl":     base + "/oauth/token",
			"scopes":       scopesAny,
		},
		"data": map[string]any{"kv": true, "disposition": "delete"},
	}
	if len(webhooks) > 0 {
		items := make([]any, len(webhooks))
		for i, w := range webhooks {
			items[i] = w
		}
		m["webhooks"] = items
	}
	if len(adminUI) > 0 {
		items := make([]any, len(adminUI))
		for i, slot := range adminUI {
			items[i] = slot
		}
		m["adminUi"] = items
	}
	return m
}

func w22WritePackage(t *testing.T, root, pluginID, version string, manifest map[string]any) string {
	t.Helper()
	zipBytes, _ := pkgBuildZip(t, filepath.Join(root, pluginID+"-"+version), manifest, nil)
	return pkgWriteZip(t, root, pluginID+"-"+version+".zip", zipBytes)
}

func w22InstallRemotePackage(t *testing.T, ts *httptest.Server, hdr map[string]string, root, pluginID, version string, manifest map[string]any) string {
	t.Helper()
	zipPath := w22WritePackage(t, root, pluginID, version, manifest)
	st, res := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "zip_file", "path": zipPath,
	}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, res, "install remote package "+pluginID+"@"+version)
	inst := m(res["installation"])
	if inst == nil || s(inst["status"]) != "installed" || s(inst["version"]) != version {
		t.Fatalf("unexpected install result: %v", res)
	}
	return s(inst["id"])
}

func w22UpgradeRemotePackage(t *testing.T, ts *httptest.Server, hdr map[string]string, instID, root, pluginID, version string, manifest map[string]any, extra map[string]any) map[string]any {
	t.Helper()
	zipPath := w22WritePackage(t, root, pluginID, version, manifest)
	body := map[string]any{"source_type": "zip_file", "path": zipPath}
	for k, v := range extra {
		body[k] = v
	}
	st, res := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extensions/"+instID+"/upgrade", body, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, res, "upgrade package to "+version)
	return m(res["installation"])
}

func w22RollbackPackage(t *testing.T, ts *httptest.Server, hdr map[string]string, instID string) map[string]any {
	t.Helper()
	st, res := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extensions/"+instID+"/rollback", nil, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, res, "rollback package")
	return m(res["installation"])
}

func w22EnableExtension(t *testing.T, ts *httptest.Server, hdr map[string]string, instID string) map[string]any {
	t.Helper()
	st, res := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extensions/"+instID+"/enable", nil, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, res, "enable extension")
	return res
}

func w22IssueSlotSession(t *testing.T, hdr map[string]string, pluginID string) {
	t.Helper()
	st, res := api(t, http.MethodPost, "/api/ext/v1/slot-session", map[string]any{
		"plugin_id": pluginID, "slot": "order.details.card", "resource_id": ids.New(),
	}, hdr)
	wantStatus(t, st, 200, res, "issue slot session")
}

func w22ActiveSlotSessions(t *testing.T, tenantID, installationID string) int64 {
	t.Helper()
	return sqlInt(t, `SELECT count(*) FROM extension.slot_sessions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND revoked_at IS NULL`, tenantID, installationID)
}

func w22RevokedSlotSessions(t *testing.T, tenantID, installationID string) int64 {
	t.Helper()
	return sqlInt(t, `SELECT count(*) FROM extension.slot_sessions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND revoked_at IS NOT NULL`, tenantID, installationID)
}

// UC-EXT-039：包管理升级/回滚同步扩展 Webhook 订阅与 Admin Slot session：
// v1 安装启用 → v2 显式授权保持 enabled（订阅同步/secret 轮换/新 path 投递）→ v3 能力扩大未授权降 installed
// （订阅停用、未完成投递 dead、slot session 撤销）→ 重新启用按 v3 manifest 重建 → 回滚 v2（enabled 恢复订阅）
// → 回滚 v3（目标状态 installed，订阅停用并撤销新 slot session）；并验证租户 B 不受租户 A 升级/回滚影响。
func TestExtensionPackageUpgradeRollbackWebhookSlotSync(t *testing.T) {
	hdr := adminAuth(t)
	root := t.TempDir()
	ts, _ := pkgServer(t, func(cfg *config.Config) {
		cfg.ExtensionSourceRoots = []string{root}
	})

	rc := newW22Receiver(t)
	t.Cleanup(rc.srv.Close)
	w22OverrideDispatcherClient(t, rc)
	base := rc.srv.URL

	pluginID := "com.w22.sync" + extShortID()
	capsV1 := w22BaseCaps()
	capsV3 := w22BaseCaps("storage:records")
	adminUI := w22AdminOrderSlot(base)
	v1Manifest := w22RemoteManifest(pluginID, "1.0.0", base,
		[]map[string]any{w22Hook("order.paid", "/webhooks/v1")}, adminUI, capsV1)
	v2Manifest := w22RemoteManifest(pluginID, "2.0.0", base,
		[]map[string]any{w22Hook("order.paid", "/webhooks/v2"), w22Hook("order.created", "/webhooks/created")}, adminUI, capsV1)
	v3Manifest := w22RemoteManifest(pluginID, "3.0.0", base,
		[]map[string]any{w22Hook("order.paid", "/webhooks/v3")}, adminUI, capsV3)

	instID := w22InstallRemotePackage(t, ts, hdr, root, pluginID, "1.0.0", v1Manifest)
	t.Cleanup(func() {
		sqlExec(t, `UPDATE platform.webhook_subscriptions SET active = FALSE WHERE tenant_id = $1::uuid AND installation_id = $2::uuid`, tid(), instID)
	})
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.webhook_subscriptions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid`, tid(), instID); cnt != 0 {
		t.Fatalf("install (status installed) must not create webhook subscriptions, got %d", cnt)
	}

	// 启用 v1：创建 1 条 order.paid 订阅（url=/webhooks/v1，secret=S1）。
	en1 := w22EnableExtension(t, ts, hdr, instID)
	if s(en1["status"]) != "enabled" || s(en1["version"]) != "1.0.0" {
		t.Fatalf("unexpected v1 enable response: %v", en1)
	}
	subs1 := w22LoadSubs(t, tid(), instID)
	if len(subs1) != 1 {
		t.Fatalf("expected 1 subscription after v1 enable, got %+v", subs1)
	}
	paidV1 := w22FindTopic(t, subs1, "order.paid")
	if !paidV1.Active || paidV1.Source != "extension" || paidV1.PluginID != pluginID || paidV1.URL != base+"/webhooks/v1" {
		t.Fatalf("unexpected v1 subscription: %+v", paidV1)
	}
	if !strings.HasPrefix(paidV1.Secret, "whsec_") {
		t.Fatalf("unexpected v1 secret: %q", paidV1.Secret)
	}
	paidID := paidV1.ID
	s1 := paidV1.Secret

	// v1 已启用，签发一条 Admin Slot session（后续 v2 enabled 升级保留，v3 installed 降级时撤销）。
	w22IssueSlotSession(t, hdr, pluginID)
	if n := w22ActiveSlotSessions(t, tid(), instID); n != 1 {
		t.Fatalf("expected 1 active slot session after v1 enable, got %d", n)
	}

	// 租户 B 建立同构扩展、启用订阅与 slot session，用于验证租户隔离。
	tenantB := ids.New()
	ctxB := tenant.WithTenant(context.Background(), tenantB)
	pluginB := "com.w22.tenantb" + extShortID()
	rawB, err := json.Marshal(w22RemoteManifest(pluginB, "1.0.0", base,
		[]map[string]any{w22Hook("order.paid", "/webhooks/tenant-b")}, adminUI, capsV1))
	if err != nil {
		t.Fatalf("marshal tenant B manifest: %v", err)
	}
	instB, err := env.srv.Extensions.Install(ctxB, extapp.InstallInput{ManifestRaw: rawB, Source: "w22-tenant-b"})
	if err != nil {
		t.Fatalf("tenant B install: %v", err)
	}
	if _, err := env.srv.Extensions.Enable(ctxB, instB.ID, "", "", ""); err != nil {
		t.Fatalf("tenant B enable: %v", err)
	}
	if _, err := env.srv.Extensions.IssueSlotSession(ctxB, extapp.SlotSessionInput{
		PluginID: pluginB, Slot: "order.details.card", ResourceID: ids.New(),
	}); err != nil {
		t.Fatalf("tenant B issue slot session: %v", err)
	}
	t.Cleanup(func() {
		sqlExec(t, `UPDATE platform.webhook_subscriptions SET active = FALSE WHERE tenant_id = $1::uuid AND installation_id = $2::uuid`, tenantB, instB.ID)
	})
	subsB := w22LoadSubs(t, tenantB, instB.ID)
	if len(subsB) != 1 || !subsB[0].Active {
		t.Fatalf("unexpected tenant B subscriptions: %+v", subsB)
	}
	subB0 := subsB[0]
	assertTenantBIntact := func(stage string) {
		t.Helper()
		cur := w22LoadSubs(t, tenantB, instB.ID)
		if len(cur) != 1 || cur[0].ID != subB0.ID || cur[0].URL != subB0.URL || cur[0].Secret != subB0.Secret || !cur[0].Active {
			t.Fatalf("tenant B subscription affected after %s: %+v", stage, cur)
		}
		if n := w22ActiveSlotSessions(t, tenantB, instB.ID); n != 1 {
			t.Fatalf("tenant B slot session affected after %s: active=%d", stage, n)
		}
	}

	// 升级 v2（显式授权保持 enabled）：order.paid 复用原订阅行并更新 url/轮换 secret；
	// 新增 order.created 订阅；旧 /webhooks/v1 path 不再存在活跃订阅。
	up2 := w22UpgradeRemotePackage(t, ts, hdr, instID, root, pluginID, "2.0.0", v2Manifest, map[string]any{
		"granted_capabilities": []any{"orders:read", "webhooks:subscribe", "admin:slot", "storage:kv"},
	})
	if s(up2["status"]) != "enabled" || s(up2["version"]) != "2.0.0" {
		t.Fatalf("explicit-grant v2 upgrade should stay enabled: %v", up2)
	}
	subs2 := w22LoadSubs(t, tid(), instID)
	if len(subs2) != 2 || w22ActiveSubCount(subs2) != 2 {
		t.Fatalf("expected 2 active subscriptions after v2 upgrade, got %+v", subs2)
	}
	paidV2 := w22FindTopic(t, subs2, "order.paid")
	createdV2 := w22FindTopic(t, subs2, "order.created")
	if paidV2.ID != paidID {
		t.Fatalf("v2 upgrade should reuse order.paid subscription row: got %s want %s", paidV2.ID, paidID)
	}
	if !paidV2.Active || paidV2.URL != base+"/webhooks/v2" {
		t.Fatalf("unexpected v2 order.paid subscription: %+v", paidV2)
	}
	if paidV2.Secret == s1 {
		t.Fatalf("v2 upgrade must rotate order.paid webhook secret")
	}
	if !createdV2.Active || createdV2.URL != base+"/webhooks/created" || createdV2.Secret == "" || createdV2.Secret == s1 {
		t.Fatalf("unexpected v2 order.created subscription: %+v", createdV2)
	}
	if n := w22ActiveSlotSessions(t, tid(), instID); n != 1 {
		t.Fatalf("enabled upgrade must not revoke existing slot session, active=%d", n)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'extension.upgraded' AND resource_id = $2 AND (after_summary->>'to_version') = '2.0.0' AND (after_summary->>'webhook_subscriptions') = '2'`, tid(), instID); cnt < 1 {
		t.Fatalf("expected extension.upgraded audit with webhook_subscriptions=2")
	}

	// 用真实 outbox + Dispatcher 验证升级后的新 path 收到签名正确的投递。
	paidEvent := insertOrderOutboxEvent(t, tid(), "order.paid", map[string]any{"order_id": ids.New(), "status": "paid"})
	runWebhooksOnce(t, tid())
	paidHits := rc.byEvent(paidEvent)
	if len(paidHits) == 0 {
		t.Fatalf("expected order.paid delivery to /webhooks/v2, got none")
	}
	var gotPaid *w22Hit
	for i := range paidHits {
		if paidHits[i].Path == "/webhooks/v2" {
			gotPaid = &paidHits[i]
			break
		}
	}
	if gotPaid == nil {
		t.Fatalf("order.paid delivery hit unexpected paths: %+v", paidHits)
	}
	if gotPaid.EventType != "order.paid" || !webhook.Verify(paidV2.Secret, gotPaid.Timestamp, gotPaid.Body, gotPaid.Signature, time.Now()) {
		t.Fatalf("order.paid delivery signature/type mismatch: %+v", gotPaid)
	}

	createdEvent := insertOrderOutboxEvent(t, tid(), "order.created", map[string]any{"order_id": ids.New(), "status": "created"})
	runWebhooksOnce(t, tid())
	createdHits := rc.byEvent(createdEvent)
	if len(createdHits) == 0 || createdHits[0].Path != "/webhooks/created" {
		t.Fatalf("expected order.created delivery to /webhooks/created, got %+v", createdHits)
	}
	if createdHits[0].EventType != "order.created" || !webhook.Verify(createdV2.Secret, createdHits[0].Timestamp, createdHits[0].Body, createdHits[0].Signature, time.Now()) {
		t.Fatalf("order.created delivery signature/type mismatch: %+v", createdHits[0])
	}

	// 制造 pending / retrying 未完成投递，验证 v3 降级时全部置 dead(subscription_disabled)。
	pendingID := ids.New()
	retryingID := ids.New()
	sqlExec(t, `
		INSERT INTO platform.webhook_deliveries (tenant_id, id, subscription_id, event_id, event_type, url, payload, status, next_attempt_at)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, 'order.paid', $5, '{}'::jsonb, 'pending', now())`,
		tid(), pendingID, paidV2.ID, ids.New(), paidV2.URL)
	sqlExec(t, `
		INSERT INTO platform.webhook_deliveries (tenant_id, id, subscription_id, event_id, event_type, url, payload, status, attempts, next_attempt_at)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, 'order.created', $5, '{}'::jsonb, 'retrying', 1, now() + interval '1 minute')`,
		tid(), retryingID, createdV2.ID, ids.New(), createdV2.URL)

	// 升级 v3：新增 storage:records 且未显式授权 → 状态降为 installed（granted 交集），
	// 订阅全部 active=FALSE，pending/retrying 投递全部 dead(subscription_disabled)，未撤销 slot session 被撤销。
	up3 := w22UpgradeRemotePackage(t, ts, hdr, instID, root, pluginID, "3.0.0", v3Manifest, nil)
	if s(up3["status"]) != "installed" || s(up3["version"]) != "3.0.0" {
		t.Fatalf("expanded capability without explicit grant should downgrade to installed: %v", up3)
	}
	subs3 := w22LoadSubs(t, tid(), instID)
	if len(subs3) != 2 || w22ActiveSubCount(subs3) != 0 {
		t.Fatalf("all subscriptions must be inactive after v3 downgrade, got %+v", subs3)
	}
	if w22FindTopic(t, subs3, "order.paid").Active || w22FindTopic(t, subs3, "order.created").Active {
		t.Fatalf("expected both order.paid and order.created subscriptions inactive after v3 downgrade: %+v", subs3)
	}
	if got := sqlInt(t, `SELECT count(*) FROM platform.webhook_deliveries WHERE tenant_id = $1::uuid AND id = $2::uuid AND status = 'dead' AND last_error = 'subscription_disabled' AND next_attempt_at IS NULL`, tid(), pendingID); got != 1 {
		t.Fatalf("pending delivery should be cancelled to dead(subscription_disabled), got %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM platform.webhook_deliveries WHERE tenant_id = $1::uuid AND id = $2::uuid AND status = 'dead' AND last_error = 'subscription_disabled' AND next_attempt_at IS NULL`, tid(), retryingID); got != 1 {
		t.Fatalf("retrying delivery should be cancelled to dead(subscription_disabled), got %d", got)
	}
	if n := w22ActiveSlotSessions(t, tid(), instID); n != 0 {
		t.Fatalf("expected 0 active slot sessions after v3 downgrade, got %d", n)
	}
	if n := w22RevokedSlotSessions(t, tid(), instID); n != 1 {
		t.Fatalf("expected 1 revoked slot session after v3 downgrade, got %d", n)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'extension.upgraded' AND resource_id = $2 AND (after_summary->>'to_version') = '3.0.0' AND (after_summary->>'deactivated_webhooks') = '2' AND (after_summary->>'cancelled_deliveries') = '2' AND (after_summary->>'revoked_slot_sessions') = '1'`, tid(), instID); cnt < 1 {
		t.Fatalf("expected extension.upgraded audit with deactivated_cancelled_revoked counts")
	}
	assertTenantBIntact("tenant A v3 downgrade upgrade")

	// 重新启用 v3：按 v3 manifest 重建订阅（order.paid 复用行、url=/webhooks/v3、secret 再次轮换；
	// 未声明的 order.created 保持 inactive；此前取消的 dead 投递不补投）。
	en3 := w22EnableExtension(t, ts, hdr, instID)
	if s(en3["status"]) != "enabled" || s(en3["version"]) != "3.0.0" {
		t.Fatalf("unexpected v3 enable response: %v", en3)
	}
	subs3e := w22LoadSubs(t, tid(), instID)
	if len(subs3e) != 2 || w22ActiveSubCount(subs3e) != 1 {
		t.Fatalf("expected 1 active subscription after re-enable v3, got %+v", subs3e)
	}
	paidV3 := w22FindTopic(t, subs3e, "order.paid")
	createdV3 := w22FindTopic(t, subs3e, "order.created")
	if paidV3.ID != paidID || !paidV3.Active || paidV3.URL != base+"/webhooks/v3" {
		t.Fatalf("unexpected v3 order.paid subscription after re-enable: %+v", paidV3)
	}
	if paidV3.Secret == paidV2.Secret || paidV3.Secret == s1 || paidV3.Secret == "" {
		t.Fatalf("re-enable v3 must rotate order.paid secret")
	}
	if createdV3.Active {
		t.Fatalf("order.created subscription must remain inactive under v3 manifest: %+v", createdV3)
	}
	if got := sqlInt(t, `SELECT count(*) FROM platform.webhook_deliveries WHERE tenant_id = $1::uuid AND id = $2::uuid AND status = 'dead'`, tid(), pendingID); got != 1 {
		t.Fatalf("cancelled delivery must stay dead after re-enable")
	}
	w22IssueSlotSession(t, hdr, pluginID)
	if n := w22ActiveSlotSessions(t, tid(), instID); n != 1 {
		t.Fatalf("expected 1 active slot session after v3 re-enable, got %d", n)
	}

	// 回滚到 v2（结果状态 enabled）：订阅恢复 v2 manifest 语义（两条 active，再次轮换 secret）；
	// enabled 回滚不撤销已签发 slot session（TTL 语义保持不变）。
	rb2 := w22RollbackPackage(t, ts, hdr, instID)
	if s(rb2["status"]) != "enabled" || s(rb2["version"]) != "2.0.0" {
		t.Fatalf("rollback to v2 should be enabled: %v", rb2)
	}
	subsR2 := w22LoadSubs(t, tid(), instID)
	if len(subsR2) != 2 || w22ActiveSubCount(subsR2) != 2 {
		t.Fatalf("expected 2 active subscriptions after rollback to v2, got %+v", subsR2)
	}
	paidR2 := w22FindTopic(t, subsR2, "order.paid")
	createdR2 := w22FindTopic(t, subsR2, "order.created")
	if paidR2.ID != paidID || !paidR2.Active || paidR2.URL != base+"/webhooks/v2" || paidR2.Secret == paidV3.Secret {
		t.Fatalf("unexpected order.paid subscription after rollback to v2: %+v", paidR2)
	}
	if !createdR2.Active || createdR2.URL != base+"/webhooks/created" || createdR2.Secret == createdV2.Secret || createdR2.Secret == paidR2.Secret {
		t.Fatalf("unexpected order.created subscription after rollback to v2: %+v", createdR2)
	}
	if n := w22ActiveSlotSessions(t, tid(), instID); n != 1 {
		t.Fatalf("enabled rollback must keep issued slot sessions until TTL, active=%d", n)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'extension.rolled_back' AND resource_id = $2 AND (after_summary->>'to_version') = '2.0.0' AND (after_summary->>'webhook_subscriptions') = '2'`, tid(), instID); cnt < 1 {
		t.Fatalf("expected extension.rolled_back audit with webhook_subscriptions=2")
	}

	// 再次回滚到 v3：v3 声明 storage:records 但 granted 不含该能力 → 结果状态 installed，
	// 订阅停用并撤销全部未撤销 slot session。
	rb3 := w22RollbackPackage(t, ts, hdr, instID)
	if s(rb3["status"]) != "installed" || s(rb3["version"]) != "3.0.0" {
		t.Fatalf("second rollback to larger-capability v3 without grant should be installed: %v", rb3)
	}
	subsR3 := w22LoadSubs(t, tid(), instID)
	if len(subsR3) != 2 || w22ActiveSubCount(subsR3) != 0 {
		t.Fatalf("all subscriptions must be inactive after rollback to installed, got %+v", subsR3)
	}
	if n := w22ActiveSlotSessions(t, tid(), instID); n != 0 {
		t.Fatalf("expected 0 active slot sessions after rollback to installed, got %d", n)
	}
	if n := w22RevokedSlotSessions(t, tid(), instID); n != 2 {
		t.Fatalf("expected 2 revoked slot sessions after rollback to installed, got %d", n)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'extension.rolled_back' AND resource_id = $2 AND (after_summary->>'to_version') = '3.0.0' AND (after_summary->>'deactivated_webhooks') = '2' AND (after_summary->>'revoked_slot_sessions') = '1'`, tid(), instID); cnt < 1 {
		t.Fatalf("expected extension.rolled_back audit with deactivated_webhooks=2 revoked_slot_sessions=1")
	}
	assertTenantBIntact("tenant A rollback sequence")
}

// UC-EXT-039：升级到不再声明 webhooks / adminUi 的 enabled 版本时停用旧订阅并取消未完成投递，
// 但已签发 slot session 不被撤销（保持 TTL 语义）；回滚回带 webhooks 的 enabled 版本恢复订阅并轮换 secret；
// 继续回滚到无 webhooks 的版本时订阅再次停用。
func TestExtensionPackageUpgradeRollbackNoWebhooks(t *testing.T) {
	hdr := adminAuth(t)
	root := t.TempDir()
	ts, _ := pkgServer(t, func(cfg *config.Config) {
		cfg.ExtensionSourceRoots = []string{root}
	})
	rc := newW22Receiver(t)
	t.Cleanup(rc.srv.Close)
	w22OverrideDispatcherClient(t, rc)
	base := rc.srv.URL

	pluginID := "com.w22.nowh" + extShortID()
	caps := w22BaseCaps()
	adminUI := w22AdminOrderSlot(base)
	v1Manifest := w22RemoteManifest(pluginID, "1.0.0", base, nil, adminUI, caps)
	v2Manifest := w22RemoteManifest(pluginID, "2.0.0", base,
		[]map[string]any{w22Hook("order.paid", "/webhooks/no-web-v2")}, adminUI, caps)
	v3Manifest := w22RemoteManifest(pluginID, "3.0.0", base, nil, nil, caps)

	instID := w22InstallRemotePackage(t, ts, hdr, root, pluginID, "1.0.0", v1Manifest)
	t.Cleanup(func() {
		sqlExec(t, `UPDATE platform.webhook_subscriptions SET active = FALSE WHERE tenant_id = $1::uuid AND installation_id = $2::uuid`, tid(), instID)
	})

	// v1 无 webhooks：启用不建订阅；adminUi 声明允许签发 slot session。
	en1 := w22EnableExtension(t, ts, hdr, instID)
	if s(en1["status"]) != "enabled" {
		t.Fatalf("unexpected v1 enable: %v", en1)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.webhook_subscriptions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid`, tid(), instID); cnt != 0 {
		t.Fatalf("manifest without webhooks must not create subscriptions, got %d", cnt)
	}
	w22IssueSlotSession(t, hdr, pluginID)
	if n := w22ActiveSlotSessions(t, tid(), instID); n != 1 {
		t.Fatalf("expected 1 active slot session under v1, got %d", n)
	}

	// v2 声明 webhooks：升级保持 enabled 并创建 active 订阅。
	up2 := w22UpgradeRemotePackage(t, ts, hdr, instID, root, pluginID, "2.0.0", v2Manifest, nil)
	if s(up2["status"]) != "enabled" {
		t.Fatalf("v2 upgrade should stay enabled: %v", up2)
	}
	subs2 := w22LoadSubs(t, tid(), instID)
	if len(subs2) != 1 || !subs2[0].Active || subs2[0].URL != base+"/webhooks/no-web-v2" {
		t.Fatalf("unexpected subscriptions after v2 upgrade: %+v", subs2)
	}
	subV2 := subs2[0]

	// 制造 pending 投递，随后升级 v3（无 webhooks / 无 adminUi，仍 enabled）。
	pendingID := ids.New()
	sqlExec(t, `
		INSERT INTO platform.webhook_deliveries (tenant_id, id, subscription_id, event_id, event_type, url, payload, status, next_attempt_at)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, 'order.paid', $5, '{}'::jsonb, 'pending', now())`,
		tid(), pendingID, subV2.ID, ids.New(), subV2.URL)
	up3 := w22UpgradeRemotePackage(t, ts, hdr, instID, root, pluginID, "3.0.0", v3Manifest, nil)
	if s(up3["status"]) != "enabled" || s(up3["version"]) != "3.0.0" {
		t.Fatalf("v3 no-webhooks upgrade should stay enabled: %v", up3)
	}
	subs3 := w22LoadSubs(t, tid(), instID)
	if len(subs3) != 1 || subs3[0].Active {
		t.Fatalf("manifest without webhooks must stop all old subscriptions, got %+v", subs3)
	}
	if got := sqlInt(t, `SELECT count(*) FROM platform.webhook_deliveries WHERE tenant_id = $1::uuid AND id = $2::uuid AND status = 'dead' AND last_error = 'subscription_disabled'`, tid(), pendingID); got != 1 {
		t.Fatalf("pending delivery must be cancelled to dead(subscription_disabled) on no-webhooks upgrade, got %d", got)
	}
	if n := w22ActiveSlotSessions(t, tid(), instID); n != 1 {
		t.Fatalf("removing adminUi in enabled upgrade must not revoke issued slot session, active=%d", n)
	}

	// 回滚到 v2（enabled）：订阅重新激活并轮换 secret；slot session 仍保持未撤销。
	rb2 := w22RollbackPackage(t, ts, hdr, instID)
	if s(rb2["status"]) != "enabled" || s(rb2["version"]) != "2.0.0" {
		t.Fatalf("rollback to v2 should be enabled: %v", rb2)
	}
	subsR2 := w22LoadSubs(t, tid(), instID)
	if len(subsR2) != 1 || !subsR2[0].Active || subsR2[0].URL != base+"/webhooks/no-web-v2" {
		t.Fatalf("unexpected subscriptions after rollback to v2: %+v", subsR2)
	}
	if subsR2[0].ID != subV2.ID || subsR2[0].Secret == subV2.Secret {
		t.Fatalf("rollback to v2 should reuse subscription row and rotate secret: before=%+v after=%+v", subV2, subsR2[0])
	}
	if n := w22ActiveSlotSessions(t, tid(), instID); n != 1 {
		t.Fatalf("enabled rollback to v2 must keep slot session, active=%d", n)
	}

	// 再次回滚到 v3（无 webhooks，enabled）：旧订阅再次停用。
	rb3 := w22RollbackPackage(t, ts, hdr, instID)
	if s(rb3["status"]) != "enabled" || s(rb3["version"]) != "3.0.0" {
		t.Fatalf("second rollback to no-webhooks v3 should be enabled: %v", rb3)
	}
	subsR3 := w22LoadSubs(t, tid(), instID)
	if len(subsR3) != 1 || subsR3[0].Active {
		t.Fatalf("rollback to no-webhooks version must stop all subscriptions, got %+v", subsR3)
	}
}
