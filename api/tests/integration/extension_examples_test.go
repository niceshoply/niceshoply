//go:build integration

// spec: UC-EXT-045, UC-EXT-046, UC-EXT-047, UC-EXT-048

package integration

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	notifyhandler "niceshoply/api/examples/extensions/remote-notify/handler"
	feeserver "niceshoply/api/examples/extensions/sidecar-fee/server"
	"niceshoply/api/internal/extension/domain"
	"niceshoply/api/internal/extension/sidecar"
	"niceshoply/api/internal/platform/config"
	"niceshoply/api/internal/platform/ids"
)

// ---------- 示例 A：remote-notify 端到端（真实示例 handler + 真实包安装/启用/订阅/Dispatcher/数据 API） ----------

func exampleSign(secret string, ts int64, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(ts, 10)))
	mac.Write([]byte("."))
	mac.Write(body)
	return "v1=" + hex.EncodeToString(mac.Sum(nil))
}

func exampleWebhookHeaders(secret string, ts int64, body []byte, eventID, deliveryID, eventType string) map[string]string {
	return map[string]string{
		"Content-Type":                 "application/json",
		notifyhandler.HeaderEventID:    eventID,
		notifyhandler.HeaderDeliveryID: deliveryID,
		notifyhandler.HeaderTimestamp:  strconv.FormatInt(ts, 10),
		notifyhandler.HeaderSignature:  exampleSign(secret, ts, body),
		notifyhandler.HeaderEventType:  eventType,
	}
}

func sendExampleWebhook(t *testing.T, client *http.Client, target string, headers map[string]string, body []byte) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("new example webhook request: %v", err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("post example webhook: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

// spec: UC-EXT-045
// UC-EXT-045：真实示例 remote-notify 端到端——读取并改写真实 plugin.json → local_dir 包安装 →
// 启用自动创建 Webhook 订阅并轮换 secret → 真实 handler 验签/去重/转发 → KV/Records 落库 →
// 篡改/超窗/缺头 401 → 重放 409（Dispatcher 置 dead，不重复通知）→ 禁用后不再投递。
func TestExampleRemoteNotifyEndToEnd(t *testing.T) {
	hdr := adminAuth(t)
	const pluginID = "com.example.remote-notify"

	// 1) 读取真实示例 Manifest：保留 id / webhooks[0].path 不变，只把 runtime.entry 与 oauth URL 指向测试 TLS server。
	exampleDir := filepath.Join("..", "..", "examples", "extensions", "remote-notify")
	rawManifest, err := os.ReadFile(filepath.Join(exampleDir, "plugin.json"))
	if err != nil {
		t.Fatalf("read example remote-notify manifest: %v", err)
	}
	var manifest map[string]any
	if err := json.Unmarshal(rawManifest, &manifest); err != nil {
		t.Fatalf("unmarshal example manifest: %v", err)
	}
	if s(manifest["id"]) != pluginID {
		t.Fatalf("example manifest id = %q, want %q", s(manifest["id"]), pluginID)
	}
	webhooks, _ := manifest["webhooks"].([]any)
	if len(webhooks) != 1 || s(m(webhooks[0])["path"]) != "/webhooks/order-paid" {
		t.Fatalf("example manifest webhooks unexpected: %v", manifest["webhooks"])
	}

	// 动态 secret / access token：示例 handler 通过函数读取，测试在启用与 OAuth 后注入真实值。
	var secretMu sync.RWMutex
	secret := ""
	getSecret := func() string {
		secretMu.RLock()
		defer secretMu.RUnlock()
		return secret
	}
	setSecret := func(v string) {
		secretMu.Lock()
		secret = v
		secretMu.Unlock()
	}
	var tokenMu sync.RWMutex
	access := ""
	getAccess := func() string {
		tokenMu.RLock()
		defer tokenMu.RUnlock()
		return access
	}
	setAccess := func(v string) {
		tokenMu.Lock()
		access = v
		tokenMu.Unlock()
	}

	// 下游通知接收器（httptest，普通 HTTP 即可，handler 默认客户端直接调用）。
	var notifyMu sync.Mutex
	var notifyHits []map[string]any
	notifyRecv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		notifyMu.Lock()
		notifyHits = append(notifyHits, body)
		notifyMu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer notifyRecv.Close()
	notifyCount := func() int {
		notifyMu.Lock()
		defer notifyMu.Unlock()
		return len(notifyHits)
	}

	// 真实示例 handler 跑在 httptest.NewTLSServer 上。
	notifyApp := notifyhandler.NewHandler(notifyhandler.Config{
		WebhookSecretFunc: func() string { return getSecret() },
		PlatformAPIBase:   env.ts.URL,
		AccessTokenFunc:   func() string { return getAccess() },
		NotifyURL:         notifyRecv.URL,
		Logger:            slog.New(slog.NewJSONHandler(io.Discard, nil)),
	})
	appSrv := httptest.NewTLSServer(notifyApp)
	defer appSrv.Close()

	rt := m(manifest["runtime"])
	rt["entry"] = appSrv.URL
	oauth := m(manifest["oauth"])
	oauth["authorizeUrl"] = appSrv.URL + "/oauth/authorize"
	oauth["tokenUrl"] = appSrv.URL + "/oauth/token"

	// 写入临时目录（位于 ExtensionSourceRoots 允许根内），走 local_dir 包安装（remote 免签名）。
	sourceRoot := t.TempDir()
	pkgDir := filepath.Join(sourceRoot, "remote-notify")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatalf("mkdir package dir: %v", err)
	}
	mutated, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatalf("marshal mutated manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "plugin.json"), mutated, 0o644); err != nil {
		t.Fatalf("write mutated manifest: %v", err)
	}

	pkgTS, _ := pkgServer(t, func(cfg *config.Config) {
		cfg.ExtensionSourceRoots = []string{sourceRoot}
	})

	// 2) 包管理安装（W14）：POST /api/admin/v1/extension-packages（local_dir，remote 免签名 → 201）。
	st, installRes := pkgAPI(t, pkgTS, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "local_dir",
		"path":        pkgDir,
	}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, installRes, "install example remote-notify package")
	if s(installRes["signature_status"]) != "not_required" {
		t.Fatalf("remote local_dir install signature_status = %q, want not_required", s(installRes["signature_status"]))
	}
	inst := m(installRes["installation"])
	instID := s(inst["id"])
	if s(inst["plugin_id"]) != pluginID || s(inst["version"]) != "1.0.0" || s(inst["runtime_type"]) != "remote" || s(inst["status"]) != "installed" {
		t.Fatalf("unexpected installation: %v", inst)
	}
	t.Cleanup(func() {
		if instID != "" {
			sqlExec(t, `UPDATE platform.webhook_subscriptions SET active = FALSE WHERE tenant_id = $1::uuid AND installation_id = $2::uuid`, tid(), instID)
		}
	})
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.installation_versions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND source_type = 'local_dir' AND status = 'active'`, tid(), instID); cnt != 1 {
		t.Fatalf("expected 1 active installation version row, got %d", cnt)
	}

	// 3) 启用 → 自动创建 Webhook 订阅（W13）；从 DB 读取订阅 secret 注入示例 handler。
	st, en := pkgAPI(t, pkgTS, http.MethodPost, "/api/admin/v1/extensions/"+instID+"/enable", nil, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, en, "enable example remote-notify")
	if s(en["status"]) != "enabled" {
		t.Fatalf("expected enabled status, got %v", en)
	}
	sub := loadExtensionSubscription(t, instID)
	if sub.Source != "extension" || sub.PluginID != pluginID || !sub.Active || len(sub.Topics) != 1 || sub.Topics[0] != "order.paid" {
		t.Fatalf("unexpected extension subscription: %+v", sub)
	}
	if want := appSrv.URL + "/webhooks/order-paid"; sub.URL != want {
		t.Fatalf("subscription url = %q, want %q", sub.URL, want)
	}
	if !strings.HasPrefix(sub.Secret, "whsec_") {
		t.Fatalf("subscription secret missing whsec_ prefix")
	}
	setSecret(sub.Secret)

	disp := env.srv.Webhooks
	origClient := disp.Client
	disp.Client = appSrv.Client()
	defer func() { disp.Client = origClient }()

	// 4) OAuth 授权（PKCE S256）→ access token（scope: storage:kv storage:records）注入示例 handler。
	verifier, challenge := extPKCE()
	redirectURI := appSrv.URL + "/oauth/callback"
	state := "w19state" + extShortID()
	st, az := api(t, http.MethodPost, "/api/ext/v1/oauth/authorize", map[string]any{
		"plugin_id": pluginID, "redirect_uri": redirectURI, "scope": "storage:kv storage:records", "state": state,
		"code_challenge": challenge, "code_challenge_method": "S256",
	}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, az, "oauth authorize example remote-notify")
	st, tok, _ := formRequest(t, http.MethodPost, "/api/ext/v1/oauth/token", url.Values{
		"grant_type": {"authorization_code"}, "client_id": {pluginID}, "code": {s(az["code"])},
		"code_verifier": {verifier}, "redirect_uri": {redirectURI},
	}, nil)
	wantStatus(t, st, 200, tok, "oauth token example remote-notify")
	accessToken := s(tok["access_token"])
	if !strings.HasPrefix(accessToken, "nsat_") {
		t.Fatalf("unexpected access token: %q", accessToken)
	}
	if scope := s(tok["scope"]); !strings.Contains(scope, "storage:kv") || !strings.Contains(scope, "storage:records") {
		t.Fatalf("token scope missing storage scopes: %q", scope)
	}
	setAccess(accessToken)

	// 5) 触发 order.paid（outbox → Dispatcher.RunOnce）→ 示例 handler 验签/转发/落库 → 200。
	orderID := ids.New()
	event1 := insertOrderOutboxEvent(t, tid(), "order.paid", map[string]any{"order_id": orderID, "status": "paid"})
	published, attempts := runWebhooksOnce(t, tid())
	if published < 1 || attempts < 1 {
		t.Fatalf("expected webhook dispatch activity, got published=%d attempts=%d", published, attempts)
	}
	sent := notifyApp.Sent()
	if len(sent) != 1 {
		t.Fatalf("example handler Sent() len = %d, want 1", len(sent))
	}
	if sent[0].EventID != event1 || sent[0].EventType != "order.paid" || sent[0].OrderID != orderID {
		t.Fatalf("unexpected SentRecord: %+v", sent[0])
	}
	if got := notifyCount(); got != 1 {
		t.Fatalf("downstream notify hits = %d, want 1", got)
	}
	notifyMu.Lock()
	firstHit := notifyHits[0]
	notifyMu.Unlock()
	if s(firstHit["event_id"]) != event1 || s(firstHit["order_id"]) != orderID || firstHit["notification"] != "notification_sent" {
		t.Fatalf("unexpected forwarded notification payload: %v", firstHit)
	}

	// 投递记录：delivered、attempts=1、last_status_code=200。
	var dlID, dlStatus string
	var dlAttempts, dlStatus2 int
	if err := env.db.Pool.QueryRow(context.Background(), `
		SELECT id::text, status, attempts, coalesce(last_status_code, 0)
		FROM platform.webhook_deliveries
		WHERE tenant_id = $1::uuid AND subscription_id = $2::uuid AND event_id = $3::uuid
		ORDER BY created_at DESC LIMIT 1`, tid(), sub.ID, event1).Scan(&dlID, &dlStatus, &dlAttempts, &dlStatus2); err != nil {
		t.Fatalf("load webhook delivery row: %v", err)
	}
	if dlStatus != "delivered" || dlAttempts != 1 || dlStatus2 != 200 {
		t.Fatalf("delivery row = status %q attempts %d status_code %d, want delivered/1/200", dlStatus, dlAttempts, dlStatus2)
	}

	// 6) KV 中存在 processed:<eventID>（平台 KV key 不允许 "/"，示例使用冒号前缀）；Records 存在 notification_log。
	kvKey := notifyhandler.ProcessedKVKey(event1)
	if kvKey != "processed:"+event1 {
		t.Fatalf("ProcessedKVKey = %q, want processed:<eventID>", kvKey)
	}
	st, kv := extKVGet(t, accessToken, kvKey)
	wantStatus(t, st, 200, kv, "example KV processed event lookup")
	if kvVal := m(kv["value"]); s(kvVal["event_id"]) != event1 || s(kvVal["order_id"]) != orderID || s(kvVal["event_type"]) != "order.paid" {
		t.Fatalf("unexpected KV value: %v", kv["value"])
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.kv_entries WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND plugin_id = $3 AND key = $4`,
		tid(), instID, pluginID, kvKey); cnt != 1 {
		t.Fatalf("extension.kv_entries row for processed event = %d, want 1", cnt)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.records
		WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND plugin_id = $3
		  AND collection = 'notification_log'
		  AND data->>'event_id' = $4 AND data->>'event_type' = 'order.paid' AND data->>'order_id' = $5
		  AND coalesce(data->>'sent_at', '') <> ''`,
		tid(), instID, pluginID, event1, orderID); cnt != 1 {
		t.Fatalf("extension.records notification_log row = %d, want 1", cnt)
	}

	// 7) 直接对示例 URL 做负例校验：篡改 body / 超窗时间戳 / 缺签名头 → 401（不新增通知）。
	target := appSrv.URL + "/webhooks/order-paid"
	now := time.Now()
	origBody := []byte(fmt.Sprintf(`{"id":%q,"type":"order.paid","source":"niceshoply","data_version":1,"data":{"order_id":%q,"status":"paid"}}`, ids.New(), ids.New()))
	tamperedBody := bytes.Replace(origBody, []byte(`"order.paid"`), []byte(`"order.refunded"`), 1)
	if bytes.Equal(tamperedBody, origBody) {
		t.Fatal("test setup: tampered body identical to original")
	}
	st, out := sendExampleWebhook(t, appSrv.Client(), target,
		exampleWebhookHeaders(sub.Secret, now.Unix(), origBody, ids.New(), ids.New(), "order.paid"), tamperedBody)
	if st != 401 || s(out["error"]) != "invalid_signature" {
		t.Fatalf("tampered body = %d %v, want 401 invalid_signature", st, out)
	}
	st, out = sendExampleWebhook(t, appSrv.Client(), target,
		exampleWebhookHeaders(sub.Secret, now.Add(-301*time.Second).Unix(), origBody, ids.New(), ids.New(), "order.paid"), origBody)
	if st != 401 || s(out["error"]) != "invalid_signature" {
		t.Fatalf("stale timestamp = %d %v, want 401 invalid_signature", st, out)
	}
	missingHdr := exampleWebhookHeaders(sub.Secret, now.Unix(), origBody, ids.New(), ids.New(), "order.paid")
	delete(missingHdr, notifyhandler.HeaderSignature)
	st, out = sendExampleWebhook(t, appSrv.Client(), target, missingHdr, origBody)
	if st != 401 || s(out["error"]) != "missing_headers" {
		t.Fatalf("missing signature header = %d %v, want 401 missing_headers", st, out)
	}

	// 8) 原样重放（同 event id + 同 delivery id）：直接请求示例 → 409；不新增通知。
	replayHdr := exampleWebhookHeaders(sub.Secret, time.Now().Unix(), []byte(fmt.Sprintf(`{"order_id":%q,"status":"paid"}`, orderID)), event1, dlID, "order.paid")
	st, out = sendExampleWebhook(t, appSrv.Client(), target, replayHdr, []byte(fmt.Sprintf(`{"order_id":%q,"status":"paid"}`, orderID)))
	if st != 409 || s(out["error"]) != "duplicate_delivery" {
		t.Fatalf("direct replay = %d %v, want 409 duplicate_delivery", st, out)
	}

	// Dispatcher 再次投递同一事件（重置该投递为 pending）→ 示例 409 → Dispatcher 记 dead，不重复通知。
	sqlExec(t, `UPDATE platform.webhook_deliveries SET status = 'pending', next_attempt_at = now(), delivered_at = NULL, last_error = NULL, last_status_code = NULL WHERE tenant_id = $1::uuid AND id = $2::uuid`, tid(), dlID)
	runWebhooksOnce(t, tid())
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.webhook_deliveries
		WHERE tenant_id = $1::uuid AND id = $2::uuid AND status = 'dead' AND attempts = 2 AND last_status_code = 409 AND last_error = 'http 409'`,
		tid(), dlID); cnt != 1 {
		t.Fatalf("replayed delivery should be dead with last_status_code=409 and attempts=2, matched rows=%d", cnt)
	}
	if got := len(notifyApp.Sent()); got != 1 {
		t.Fatalf("replay through dispatcher must not add Sent(), got %d", got)
	}
	if got := notifyCount(); got != 1 {
		t.Fatalf("replay through dispatcher must not notify downstream again, hits=%d", got)
	}

	// 9) 禁用扩展（Kill Switch）→ 订阅 inactive → 新 order.paid 事件不产生投递、不通知。
	st, dis := pkgAPI(t, pkgTS, http.MethodPost, "/api/admin/v1/extensions/"+instID+"/disable", nil, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, dis, "disable example remote-notify")
	if subAfter := loadExtensionSubscription(t, instID); subAfter.Active {
		t.Fatal("subscription must be inactive after disable")
	}
	order2 := ids.New()
	event2 := insertOrderOutboxEvent(t, tid(), "order.paid", map[string]any{"order_id": order2, "status": "paid"})
	_, _ = runWebhooksOnce(t, tid())
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.webhook_deliveries WHERE tenant_id = $1::uuid AND subscription_id = $2::uuid AND event_id = $3::uuid`, tid(), sub.ID, event2); cnt != 0 {
		t.Fatalf("disabled extension must not create deliveries for new event, got %d", cnt)
	}
	if got := len(notifyApp.Sent()); got != 1 {
		t.Fatalf("disabled extension must not receive new notifications, got %d", got)
	}
	if got := notifyCount(); got != 1 {
		t.Fatalf("disabled extension must not forward new notifications, hits=%d", got)
	}
}

// ---------- 示例 B：sidecar-fee 编译 + Supervisor 监管 + 故障隔离 ----------

func fastSidecarOptions(maxRestarts int) sidecar.Options {
	return sidecar.Options{
		Logger:                  slog.New(slog.NewTextHandler(io.Discard, nil)),
		DefaultTimeout:          3 * time.Second,
		HealthInterval:          150 * time.Millisecond,
		HealthFailureThreshold:  3,
		HealthTimeout:           300 * time.Millisecond,
		StartupTimeout:          5 * time.Second,
		MaxRestarts:             maxRestarts,
		RestartBackoff:          40 * time.Millisecond,
		RestartBackoffMax:       200 * time.Millisecond,
		CircuitFailureThreshold: 20,
		CircuitCooldown:         5 * time.Second,
	}
}

// buildExampleSidecarFee 在测试内编译真实示例二进制到 t.TempDir()，失败直接 Fatal（不跳过）。
func buildExampleSidecarFee(t *testing.T) string {
	t.Helper()
	moduleRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatalf("resolve api module root: %v", err)
	}
	bin := filepath.Join(t.TempDir(), "sidecar-fee")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", bin, "./examples/extensions/sidecar-fee")
	cmd.Dir = moduleRoot
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go build ./examples/extensions/sidecar-fee (dir=%s): %v\n%s", moduleRoot, err, out)
	}
	return bin
}

type exampleFeeOutput struct {
	Fees []struct {
		Code        string `json:"code"`
		Label       string `json:"label"`
		AmountMinor int64  `json:"amountMinor"`
	} `json:"fees"`
}

func decodeExampleFee(t *testing.T, raw json.RawMessage) exampleFeeOutput {
	t.Helper()
	var out exampleFeeOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode hook output %s: %v", string(raw), err)
	}
	if len(out.Fees) != 1 {
		t.Fatalf("hook output fees = %+v, want exactly 1", out.Fees)
	}
	if out.Fees[0].Code != "example-sidecar-fee" || out.Fees[0].Label != "Small order fee" {
		t.Fatalf("unexpected fee entry: %+v", out.Fees[0])
	}
	return out
}

func waitForInstanceHealthyWithNewPID(t *testing.T, inst *sidecar.Instance, oldPID int, what string) {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for {
		if inst.State() == sidecar.StateHealthy && inst.PID() != 0 && inst.PID() != oldPID {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: instance did not restart to healthy with new PID (state=%s pid=%d old_pid=%d logs=%s)",
				what, inst.State(), inst.PID(), oldPID, inst.Logs())
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// spec: UC-EXT-046, UC-EXT-047
// UC-EXT-046/047：编译真实示例 sidecar-fee 二进制并由 Supervisor 监管——Health=SERVING、
// checkout.fee 费用结果（4000→200，10000→0）、未知 hook/非法输入 RPC 错误映射、DeliverEvent accepted、
// Disable/Shutdown 后进程退出且后续调用 ErrDisabled；故障注入 hang 超时（reject/use_default）、
// crash-on-invoke 崩溃自动重启（新 PID/新端口）且重拉干净实例可正常调用、MaxRestarts 耗尽进入 failed、
// crash-on-start 启动失败 ErrStartFailed 且不注册实例。
func TestExampleSidecarFeeSupervisorIsolation(t *testing.T) {
	bin := buildExampleSidecarFee(t)
	ctx := context.Background()

	sup := sidecar.NewSupervisor(fastSidecarOptions(2))
	t.Cleanup(func() {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = sup.Shutdown(sctx)
	})

	hookInput := func(subtotal int64) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"subtotalMinor":%d}`, subtotal))
	}

	// ---- 1) 正常流程：Start → Health → InvokeHook → DeliverEvent → Disable → Kill Switch ----
	const normalID = "w19-sidecar-fee-normal"
	normalSpec := sidecar.Spec{
		InstallationID: normalID,
		TenantID:       tid(),
		Command:        []string{bin},
		Healthcheck:    "/healthz",
		TimeoutMs:      3000,
		Hooks: map[string]sidecar.HookPolicy{
			"checkout.fee":  {TimeoutMs: 200, OnFailure: sidecar.OnFailureUseDefault},
			"cart.validate": {TimeoutMs: 200, OnFailure: sidecar.OnFailureReject},
		},
	}
	inst, err := sup.Start(ctx, normalSpec)
	if err != nil {
		t.Fatalf("Start example sidecar-fee: %v", err)
	}
	if inst.State() != sidecar.StateHealthy {
		t.Fatalf("state after Start = %s, want healthy", inst.State())
	}
	if inst.PID() <= 0 || inst.Addr() == "" {
		t.Fatalf("expected live process with addr, pid=%d addr=%q", inst.PID(), inst.Addr())
	}
	hc, err := inst.Health(ctx)
	if err != nil {
		t.Fatalf("Health RPC: %v", err)
	}
	if hc.Status != "SERVING" || hc.Version != feeserver.Version {
		t.Fatalf("Health = %+v, want SERVING / %s", hc, feeserver.Version)
	}

	res, err := inst.InvokeHook(ctx, "checkout.fee", hookInput(4000))
	if err != nil {
		t.Fatalf("InvokeHook(4000): %v", err)
	}
	if res.Fallback {
		t.Fatalf("InvokeHook(4000) must not fall back: %+v", res)
	}
	out := decodeExampleFee(t, res.Output)
	if out.Fees[0].AmountMinor != 200 {
		t.Fatalf("subtotal 4000 fee = %d, want 200", out.Fees[0].AmountMinor)
	}
	if len(res.Explanation) != 1 || res.Explanation[0].Code != "SMALL_ORDER" || res.Explanation[0].Message != "subtotal < 5000 minor units" {
		t.Fatalf("unexpected explanation: %+v", res.Explanation)
	}

	res, err = inst.InvokeHook(ctx, "checkout.fee", hookInput(10000))
	if err != nil {
		t.Fatalf("InvokeHook(10000): %v", err)
	}
	if res.Fallback {
		t.Fatalf("InvokeHook(10000) must not fall back: %+v", res)
	}
	out = decodeExampleFee(t, res.Output)
	if out.Fees[0].AmountMinor != 0 {
		t.Fatalf("subtotal 10000 fee = %d, want 0", out.Fees[0].AmountMinor)
	}
	if len(res.Explanation) != 0 {
		t.Fatalf("subtotal 10000 explanation = %+v, want empty", res.Explanation)
	}

	// 未知 hook（RPC 400 INVALID_ARGUMENT）与非法输入 → reject 映射为 *sidecar.RPCError。
	res, err = inst.InvokeHook(ctx, "cart.validate", json.RawMessage(`{}`))
	if err == nil {
		t.Fatalf("unknown hook must fail, got result %+v", res)
	}
	var rpcErr *sidecar.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != "INVALID_ARGUMENT" || rpcErr.Status != 400 {
		t.Fatalf("unknown hook error = %v, want RPCError INVALID_ARGUMENT/400", err)
	}
	if res.Fallback {
		t.Fatal("reject policy must not fall back")
	}
	// 非法输入在 use_default 策略下回落默认逻辑（Fallback=true, err=nil），不把 RPC 错误暴露给调用方。
	res, err = inst.InvokeHook(ctx, "checkout.fee", json.RawMessage(`{"subtotalMinor":"not-a-number"}`))
	if err != nil || !res.Fallback {
		t.Fatalf("invalid input with use_default = %+v err=%v, want Fallback=true nil err", res, err)
	}

	// 非法输入在 reject 策略下映射为 *sidecar.RPCError INVALID_ARGUMENT（独立实例，避免与 use_default 混淆）。
	const rejectID = "w19-sidecar-fee-reject"
	rejectInst, err := sup.Start(ctx, sidecar.Spec{
		InstallationID: rejectID,
		TenantID:       tid(),
		Command:        []string{bin},
		TimeoutMs:      3000,
		Hooks:          map[string]sidecar.HookPolicy{"checkout.fee": {TimeoutMs: 200, OnFailure: sidecar.OnFailureReject}},
	})
	if err != nil {
		t.Fatalf("Start reject instance: %v", err)
	}
	_, err = rejectInst.InvokeHook(ctx, "checkout.fee", json.RawMessage(`{"subtotalMinor":"not-a-number"}`))
	rpcErr = nil
	if !errors.As(err, &rpcErr) || rpcErr.Code != "INVALID_ARGUMENT" || rpcErr.Status != 400 {
		t.Fatalf("invalid input error = %v, want RPCError INVALID_ARGUMENT/400", err)
	}
	if err := sup.Disable(ctx, rejectID); err != nil {
		t.Fatalf("Disable reject instance: %v", err)
	}

	// DeliverEvent → accepted（nil error）。
	err = inst.DeliverEvent(ctx, "w19-dlv-1", sidecar.EventEnvelope{
		ID: "w19-evt-1", Type: "order.paid", Source: "niceshoply",
		Time: time.Now().UTC().Format(time.RFC3339), Subject: "order/w19",
		DataVersion: 1, TenantID: tid(), Data: json.RawMessage(`{"order_id":"w19-order"}`),
	})
	if err != nil {
		t.Fatalf("DeliverEvent: %v", err)
	}

	// Disable（Kill Switch）：进程退出、后续调用/健康检查/事件投递全部 ErrDisabled。
	if err := sup.Disable(ctx, normalID); err != nil {
		t.Fatalf("Disable: %v", err)
	}
	if inst.State() != sidecar.StateDisabled {
		t.Fatalf("state after Disable = %s, want disabled", inst.State())
	}
	select {
	case <-inst.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("instance Done not closed after Disable")
	}
	if pid := inst.PID(); pid != 0 {
		t.Fatalf("PID after Disable = %d, want 0 (process exited)", pid)
	}
	if _, err := inst.InvokeHook(ctx, "checkout.fee", hookInput(4000)); !errors.Is(err, sidecar.ErrDisabled) {
		t.Fatalf("InvokeHook after Disable err = %v, want ErrDisabled", err)
	}
	if _, err := inst.Health(ctx); !errors.Is(err, sidecar.ErrDisabled) {
		t.Fatalf("Health after Disable err = %v, want ErrDisabled", err)
	}
	if err := inst.DeliverEvent(ctx, "w19-dlv-2", sidecar.EventEnvelope{ID: "w19-evt-2"}); !errors.Is(err, sidecar.ErrDisabled) {
		t.Fatalf("DeliverEvent after Disable err = %v, want ErrDisabled", err)
	}
	if err := sup.Disable(ctx, "w19-unknown-installation"); !errors.Is(err, sidecar.ErrNotFound) {
		t.Fatalf("Disable unknown installation err = %v, want ErrNotFound", err)
	}

	// Shutdown：关闭全部实例并等待监督 goroutine 退出；再次调用幂等。
	const shutdownID = "w19-sidecar-fee-shutdown"
	shutInst, err := sup.Start(ctx, sidecar.Spec{
		InstallationID: shutdownID,
		TenantID:       tid(),
		Command:        []string{bin},
		Hooks:          map[string]sidecar.HookPolicy{"checkout.fee": {TimeoutMs: 200, OnFailure: sidecar.OnFailureUseDefault}},
	})
	if err != nil {
		t.Fatalf("Start shutdown instance: %v", err)
	}
	if err := sup.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if shutInst.State() != sidecar.StateDisabled {
		t.Fatalf("state after Shutdown = %s, want disabled", shutInst.State())
	}
	select {
	case <-shutInst.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown instance Done not closed")
	}
	if pid := shutInst.PID(); pid != 0 {
		t.Fatalf("PID after Shutdown = %d, want 0", pid)
	}
	if err := sup.Shutdown(ctx); err != nil {
		t.Fatalf("second Shutdown must be idempotent: %v", err)
	}

	// ---- 2) 故障隔离：hang（超时）→ reject 返回 ErrTimeout、use_default 返回 Fallback，时限远小于 5s 睡眠 ----
	const hangRejectID = "w19-sidecar-fee-hang-reject"
	hangReject, err := sup.Start(ctx, sidecar.Spec{
		InstallationID: hangRejectID,
		TenantID:       tid(),
		Command:        []string{bin},
		Env:            map[string]string{"EXAMPLE_FAULT": feeserver.FaultHang},
		TimeoutMs:      3000,
		Hooks:          map[string]sidecar.HookPolicy{"checkout.fee": {TimeoutMs: 120, OnFailure: sidecar.OnFailureReject}},
	})
	if err != nil {
		t.Fatalf("Start hang(reject) instance: %v", err)
	}
	start := time.Now()
	res, err = hangReject.InvokeHook(ctx, "checkout.fee", hookInput(4000))
	elapsed := time.Since(start)
	if !errors.Is(err, sidecar.ErrTimeout) {
		t.Fatalf("hang reject err = %v, want ErrTimeout", err)
	}
	if res.Fallback {
		t.Fatal("hang reject must not fall back")
	}
	if elapsed < 100*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("hang timeout took %v, want ~120ms and far below 5s hang", elapsed)
	}
	// 单次超时不应拖垮进程：Health 仍可用。
	if hc, err := hangReject.Health(ctx); err != nil || hc.Status != "SERVING" {
		t.Fatalf("hang instance Health after timeout = %+v err=%v, want SERVING", hc, err)
	}

	const hangFallbackID = "w19-sidecar-fee-hang-fallback"
	hangFallback, err := sup.Start(ctx, sidecar.Spec{
		InstallationID: hangFallbackID,
		TenantID:       tid(),
		Command:        []string{bin},
		Env:            map[string]string{"EXAMPLE_FAULT": feeserver.FaultHang},
		TimeoutMs:      3000,
		Hooks:          map[string]sidecar.HookPolicy{"checkout.fee": {TimeoutMs: 120, OnFailure: sidecar.OnFailureUseDefault}},
	})
	if err != nil {
		t.Fatalf("Start hang(fallback) instance: %v", err)
	}
	start = time.Now()
	res, err = hangFallback.InvokeHook(ctx, "checkout.fee", hookInput(4000))
	elapsed = time.Since(start)
	if err != nil {
		t.Fatalf("hang fallback InvokeHook err = %v, want nil with Fallback", err)
	}
	if !res.Fallback || res.Output != nil {
		t.Fatalf("hang fallback result = %+v, want Fallback=true Output=nil", res)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("hang fallback took %v, want far below 5s hang", elapsed)
	}
	if err := sup.Disable(ctx, hangRejectID); err != nil {
		t.Fatalf("Disable hang(reject): %v", err)
	}
	if err := sup.Disable(ctx, hangFallbackID); err != nil {
		t.Fatalf("Disable hang(fallback): %v", err)
	}

	// ---- 3) 故障隔离：crash-on-invoke → 崩溃自动重启（新 PID/新端口/新令牌）→ 重拉干净实例可正常调用 ----
	const crashID = "w19-sidecar-fee-crash-invoke"
	crashInst, err := sup.Start(ctx, sidecar.Spec{
		InstallationID: crashID,
		TenantID:       tid(),
		Command:        []string{bin},
		Env:            map[string]string{"EXAMPLE_FAULT": feeserver.FaultCrashOnInvoke},
		TimeoutMs:      3000,
		Hooks:          map[string]sidecar.HookPolicy{"checkout.fee": {TimeoutMs: 400, OnFailure: sidecar.OnFailureReject}},
	})
	if err != nil {
		t.Fatalf("Start crash-on-invoke instance: %v", err)
	}
	pid1, addr1 := crashInst.PID(), crashInst.Addr()
	_, err = crashInst.InvokeHook(ctx, "checkout.fee", hookInput(4000))
	if err == nil {
		t.Fatal("crash-on-invoke must fail the hook invocation")
	}
	if !errors.Is(err, sidecar.ErrUnavailable) {
		t.Fatalf("crash-on-invoke err = %v, want ErrUnavailable (transport failure)", err)
	}
	waitForInstanceHealthyWithNewPID(t, crashInst, pid1, "crash-on-invoke restart")
	if crashInst.Addr() == addr1 {
		t.Fatalf("restarted instance kept old addr %q, want a new loopback port/token", addr1)
	}
	if hc, err := crashInst.Health(ctx); err != nil || hc.Status != "SERVING" {
		t.Fatalf("restarted instance Health = %+v err=%v, want SERVING", hc, err)
	}
	// 故障环境变量仍生效，重启后的进程再次调用仍会崩溃；先 Kill Switch，再用干净 Spec 重拉同一 installation。
	if err := sup.Disable(ctx, crashID); err != nil {
		t.Fatalf("Disable crash instance: %v", err)
	}
	cleanInst, err := sup.Start(ctx, sidecar.Spec{
		InstallationID: crashID,
		TenantID:       tid(),
		Command:        []string{bin},
		TimeoutMs:      3000,
		Hooks:          map[string]sidecar.HookPolicy{"checkout.fee": {TimeoutMs: 200, OnFailure: sidecar.OnFailureUseDefault}},
	})
	if err != nil {
		t.Fatalf("restart clean instance after crash: %v", err)
	}
	res, err = cleanInst.InvokeHook(ctx, "checkout.fee", hookInput(4000))
	if err != nil || res.Fallback {
		t.Fatalf("clean instance InvokeHook = %+v err=%v, want fee result", res, err)
	}
	if out := decodeExampleFee(t, res.Output); out.Fees[0].AmountMinor != 200 {
		t.Fatalf("clean instance fee = %d, want 200", out.Fees[0].AmountMinor)
	}
	if err := sup.Disable(ctx, crashID); err != nil {
		t.Fatalf("Disable clean instance: %v", err)
	}

	// ---- 4) crash-on-invoke 反复崩溃 + MaxRestarts=1 → 最终 failed，调用返回 ErrUnavailable ----
	failSup := sidecar.NewSupervisor(fastSidecarOptions(1))
	t.Cleanup(func() {
		fctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = failSup.Shutdown(fctx)
	})
	const failID = "w19-sidecar-fee-exhaust"
	failSpec := sidecar.Spec{
		InstallationID: failID,
		TenantID:       tid(),
		Command:        []string{bin},
		Env:            map[string]string{"EXAMPLE_FAULT": feeserver.FaultCrashOnInvoke},
		TimeoutMs:      3000,
		Hooks:          map[string]sidecar.HookPolicy{"checkout.fee": {TimeoutMs: 400, OnFailure: sidecar.OnFailureUseDefault}},
	}
	failInst, err := failSup.Start(ctx, failSpec)
	if err != nil {
		t.Fatalf("Start exhausted-restart instance: %v", err)
	}
	failPID1 := failInst.PID()
	// 第 1 次调用：崩溃 → restarts=1（未超过 MaxRestarts=1）→ 自动重启；use_default 回落默认逻辑（Fallback=true, err=nil）。
	res, err = failInst.InvokeHook(ctx, "checkout.fee", hookInput(4000))
	if err != nil {
		t.Fatalf("first crash with use_default err = %v, want nil fallback", err)
	}
	if !res.Fallback {
		t.Fatalf("first crash with use_default must fall back: %+v", res)
	}
	waitForInstanceHealthyWithNewPID(t, failInst, failPID1, "exhaust-restart first restart")
	// 第 2 次调用：再次崩溃 → restarts 预算耗尽 → StateFailed；本次崩溃对 use_default 仍回落（Fallback=true）。
	res, err = failInst.InvokeHook(ctx, "checkout.fee", hookInput(4000))
	if err != nil || !res.Fallback {
		t.Fatalf("second crash invoke = %+v err=%v, want Fallback=true nil err", res, err)
	}
	failDeadline := time.Now().Add(6 * time.Second)
	for failInst.State() != sidecar.StateFailed {
		if time.Now().After(failDeadline) {
			t.Fatalf("instance did not reach failed state, state=%s logs=%s", failInst.State(), failInst.Logs())
		}
		time.Sleep(25 * time.Millisecond)
	}
	select {
	case <-failInst.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("failed instance Done not closed")
	}
	if pid := failInst.PID(); pid != 0 {
		t.Fatalf("failed instance PID = %d, want 0", pid)
	}
	// failed 状态下调用直接返回 ErrUnavailable，不再应用 onFailure 回落。
	res, err = failInst.InvokeHook(ctx, "checkout.fee", hookInput(4000))
	if !errors.Is(err, sidecar.ErrUnavailable) || res.Fallback {
		t.Fatalf("InvokeHook on failed instance = %+v err=%v, want ErrUnavailable without fallback", res, err)
	}
	if _, err := failInst.Health(ctx); !errors.Is(err, sidecar.ErrUnavailable) {
		t.Fatalf("Health on failed instance err = %v, want ErrUnavailable", err)
	}
	if err := failSup.Disable(ctx, failID); err != nil {
		t.Fatalf("Disable failed instance: %v", err)
	}

	// ---- 5) crash-on-start：启动即退出码 3 → Start 返回 ErrStartFailed 且不注册实例（不等待满 StartupTimeout） ----
	const crashStartID = "w19-sidecar-fee-crash-start"
	start = time.Now()
	_, err = sup.Start(ctx, sidecar.Spec{
		InstallationID: crashStartID,
		TenantID:       tid(),
		Command:        []string{bin},
		Env:            map[string]string{"EXAMPLE_FAULT": feeserver.FaultCrashOnStart},
	})
	elapsed = time.Since(start)
	if !errors.Is(err, sidecar.ErrStartFailed) {
		t.Fatalf("crash-on-start Start err = %v, want ErrStartFailed", err)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("crash-on-start Start took %v, want prompt failure (process exits immediately)", elapsed)
	}
	if _, ok := sup.Get(crashStartID); ok {
		t.Fatal("failed-to-start instance must not be registered")
	}
}

// spec: UC-EXT-046, UC-EXT-048
// UC-EXT-046/048：真实示例 sidecar-fee 目录经确定性打包 + Ed25519 签名（W14 包管理 local_dir）安装成功，
// signature_status=verified、版本行 active，并可正常启用；证明示例 plugin.json + 目录结构满足包管理/签名约束。
func TestExampleSidecarPackageSignedInstall(t *testing.T) {
	hdr := adminAuth(t)
	examplesRoot, err := filepath.Abs(filepath.Join("..", "..", "examples", "extensions"))
	if err != nil {
		t.Fatalf("resolve examples root: %v", err)
	}
	exampleDir := filepath.Join(examplesRoot, "sidecar-fee")
	if _, err := os.Stat(filepath.Join(exampleDir, "plugin.json")); err != nil {
		t.Fatalf("example sidecar-fee dir missing: %v", err)
	}

	ts, _ := pkgServer(t, func(cfg *config.Config) {
		cfg.ExtensionSourceRoots = []string{examplesRoot}
	})
	signer := pkgNewSigner(t)
	pkgRegisterKey(t, ts, hdr, pkgUniqueKeyName(), signer)

	zipBytes, err := domain.PackDirectory(exampleDir)
	if err != nil {
		t.Fatalf("PackDirectory(example sidecar-fee): %v", err)
	}
	checksum := domain.PackageChecksum(zipBytes)
	sig := signer.signJSON(t, zipBytes, "com.example.sidecar-fee-1.0.0.zip")

	st, res := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "local_dir",
		"path":        exampleDir,
		"signature":   sig,
	}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, res, "install example sidecar-fee signed package")
	if s(res["signature_status"]) != "verified" || s(res["checksum"]) != checksum {
		t.Fatalf("unexpected package result: signature_status=%q checksum=%q want verified/%q", s(res["signature_status"]), s(res["checksum"]), checksum)
	}
	inst := m(res["installation"])
	instID := s(inst["id"])
	if s(inst["plugin_id"]) != "com.example.sidecar-fee" || s(inst["version"]) != "1.0.0" || s(inst["runtime_type"]) != "sidecar" || s(inst["status"]) != "installed" {
		t.Fatalf("unexpected installation: %v", inst)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.installation_versions
		WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND source_type = 'local_dir' AND status = 'active' AND checksum = $3`,
		tid(), instID, checksum); cnt != 1 {
		t.Fatalf("signed example version row missing, matched=%d", cnt)
	}
	st, en := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extensions/"+instID+"/enable", nil, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, en, "enable example sidecar-fee")
	if s(en["status"]) != "enabled" {
		t.Fatalf("expected enabled status, got %v", en)
	}
}
