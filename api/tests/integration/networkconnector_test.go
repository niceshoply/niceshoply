//go:build integration

// spec: UC-CONN-001, UC-CONN-002, UC-CONN-003, UC-CONN-004, UC-CONN-005
//
// Network Connector 客户端集成测试（M4-02 / RFC-2027-007）：使用 httptest.NewTLSServer 搭建假 Network 服务端
// （校验节点 HMAC 签名、记录请求、注入失败模式），验证默认关闭、连接/断开、全量 Feed 同步、事件同步与重试降级。
package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"niceshoply/api/internal/networkconnector/domain"
	"niceshoply/api/internal/platform/config"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/outbox"
	"niceshoply/api/internal/platform/tenant"
	"niceshoply/api/internal/server"
)

const ncTestNetworkToken = "net-admin-token-test"

// ncFakeRequest 记录假 Network 收到的一次请求（含原始请求体，用于重算签名与断言载荷）。
type ncFakeRequest struct {
	Path    string
	RawBody []byte
	JSON    map[string]any
}

// ncFakeNetwork 是 httptest.NewTLSServer 搭建的假 Network 服务端：
//   - POST /connector/v1/nodes/register：校验绑定码，返回 node_id/node_secret；
//   - 已签名端点 /heartbeat、/config、/feed-batches、/events：重算 HMAC 签名并校验时间戳窗口；
//   - POST /api/admin/v1/nodes/{nodeId}/revoke：远端撤销（可注入失败）。
type ncFakeNetwork struct {
	srv *httptest.Server

	mu                sync.Mutex
	secret            string
	nodeID            string
	bindingCode       string
	heartbeatInterval int
	failRegister      bool
	revoked           bool
	failFeedRemaining int
	failRevoke        bool

	registerCalls     []map[string]any
	signedRequests    []ncFakeRequest
	signatureFailures int
	revokeCalls       int
}

func newNCFakeNetwork(t *testing.T) *ncFakeNetwork {
	t.Helper()
	f := &ncFakeNetwork{
		secret:            "node-secret-" + strings.ReplaceAll(ids.New(), "-", ""),
		nodeID:            ids.New(),
		bindingCode:       "bind-" + strings.ReplaceAll(ids.New()[:13], "-", ""),
		heartbeatInterval: 60,
	}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)
	return f
}

func ncWriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func ncErrBody(code, message string) map[string]any {
	return map[string]any{"code": code, "message": message, "request_id": "fake-network"}
}

func (f *ncFakeNetwork) handle(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/connector/v1/nodes/register":
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		f.mu.Lock()
		f.registerCalls = append(f.registerCalls, body)
		fail := f.failRegister
		f.mu.Unlock()
		if fail {
			ncWriteJSON(w, http.StatusServiceUnavailable, ncErrBody("SERVICE_UNAVAILABLE", "register unavailable"))
			return
		}
		if s(body["binding_code"]) != f.bindingCode {
			ncWriteJSON(w, http.StatusUnauthorized, ncErrBody("BINDING_CODE_INVALID", "binding code is invalid, expired, or already used"))
			return
		}
		ncWriteJSON(w, http.StatusCreated, map[string]any{
			"node_id":                    f.nodeID,
			"node_secret":                f.secret,
			"status":                     "active",
			"heartbeat_interval_seconds": f.heartbeatInterval,
			"network_time":               time.Now().UTC().Format(time.RFC3339),
		})
		return

	case "/connector/v1/heartbeat", "/connector/v1/config", "/connector/v1/feed-batches", "/connector/v1/events":
		raw, _ := io.ReadAll(r.Body)
		nodeID := r.Header.Get(domain.NodeIDHeader)
		tsRaw := r.Header.Get(domain.TimestampHeader)
		sig := r.Header.Get(domain.SignatureHeader)
		ts, err := strconv.ParseInt(tsRaw, 10, 64)
		if nodeID != f.nodeID || err != nil || sig == "" || sig != domain.Sign(f.secret, ts, raw) {
			f.mu.Lock()
			f.signatureFailures++
			f.mu.Unlock()
			ncWriteJSON(w, http.StatusUnauthorized, ncErrBody("AUTH_INVALID_SIGNATURE", "signature mismatch"))
			return
		}
		if diff := time.Now().Unix() - ts; diff > 300 || diff < -300 {
			f.mu.Lock()
			f.signatureFailures++
			f.mu.Unlock()
			ncWriteJSON(w, http.StatusUnauthorized, ncErrBody("AUTH_TIMESTAMP_OUT_OF_WINDOW", "timestamp out of window"))
			return
		}
		var decoded map[string]any
		_ = json.Unmarshal(raw, &decoded)
		f.mu.Lock()
		f.signedRequests = append(f.signedRequests, ncFakeRequest{Path: r.URL.Path, RawBody: raw, JSON: decoded})
		revoked := f.revoked
		f.mu.Unlock()
		if revoked {
			ncWriteJSON(w, http.StatusUnauthorized, ncErrBody("NODE_REVOKED", "node has been revoked"))
			return
		}
		switch r.URL.Path {
		case "/connector/v1/heartbeat":
			ncWriteJSON(w, http.StatusOK, map[string]any{
				"server_time": time.Now().UTC().Format(time.RFC3339), "accepted": true, "min_supported_protocol": "v1",
			})
		case "/connector/v1/config":
			ncWriteJSON(w, http.StatusOK, map[string]any{
				"server_time":                time.Now().UTC().Format(time.RFC3339),
				"min_supported_protocol":     "v1",
				"heartbeat_interval_seconds": f.heartbeatInterval,
				"max_batch_items":            domain.DefaultMaxBatch,
				"max_event_items":            domain.DefaultMaxEvent,
				"enabled_topics":             []string{domain.EventTypeProductChanged, domain.EventTypeProductUnpublished, domain.EventTypeProductDeleted},
				"config_version":             "v1-fake-1",
			})
		case "/connector/v1/feed-batches":
			f.mu.Lock()
			fail := f.failFeedRemaining > 0
			if fail {
				f.failFeedRemaining--
			}
			f.mu.Unlock()
			if fail {
				ncWriteJSON(w, http.StatusServiceUnavailable, ncErrBody("SERVICE_UNAVAILABLE", "feed temporarily unavailable"))
				return
			}
			ncWriteJSON(w, http.StatusOK, map[string]any{
				"batch_id": s(decoded["batch_id"]), "accepted_count": len(list(decoded["items"])), "duplicate": false,
			})
		case "/connector/v1/events":
			ncWriteJSON(w, http.StatusOK, map[string]any{
				"batch_id": s(decoded["batch_id"]), "accepted_count": len(list(decoded["events"])), "duplicate": false,
			})
		}
		return
	}

	if strings.HasPrefix(r.URL.Path, "/api/admin/v1/nodes/") && strings.HasSuffix(r.URL.Path, "/revoke") {
		f.mu.Lock()
		f.revokeCalls++
		fail := f.failRevoke
		f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+ncTestNetworkToken {
			ncWriteJSON(w, http.StatusUnauthorized, ncErrBody("AUTH_UNAUTHENTICATED", "missing admin token"))
			return
		}
		if fail {
			ncWriteJSON(w, http.StatusServiceUnavailable, ncErrBody("SERVICE_UNAVAILABLE", "revoke temporarily unavailable"))
			return
		}
		ncWriteJSON(w, http.StatusOK, map[string]any{"node_id": f.nodeID, "status": "revoked"})
		return
	}
	ncWriteJSON(w, http.StatusNotFound, ncErrBody("NOT_FOUND", "unknown route"))
}

func (f *ncFakeNetwork) requestsFor(path string) []ncFakeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []ncFakeRequest
	for _, r := range f.signedRequests {
		if r.Path == path {
			out = append(out, r)
		}
	}
	return out
}

func (f *ncFakeNetwork) requestCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.signedRequests)
}

func (f *ncFakeNetwork) failures() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.signatureFailures
}

func (f *ncFakeNetwork) setRevoked(v bool) {
	f.mu.Lock()
	f.revoked = v
	f.mu.Unlock()
}

// ncReset 清理本租户的 networkconnector 数据，保证各用例互不影响（测试包内串行执行）。
func ncReset(t *testing.T) {
	t.Helper()
	sqlExec(t, `DELETE FROM networkconnector.event_queue WHERE tenant_id = $1::uuid`, tid())
	sqlExec(t, `DELETE FROM networkconnector.sync_batches WHERE tenant_id = $1::uuid`, tid())
	sqlExec(t, `DELETE FROM networkconnector.connections WHERE tenant_id = $1::uuid`, tid())
}

// ncServer 构造启用 Connector 的测试服务器：注入假 Network 的 TLS 客户端与短退避参数。
func ncServer(t *testing.T, fake *ncFakeNetwork, mutate func(*config.Config)) (*httptest.Server, *server.Server) {
	t.Helper()
	cfg := env.cfg
	cfg.RedisURL = "off"
	cfg.NetworkConnectorEnabled = true
	cfg.NetworkConnectorSecretKey = []byte("0123456789abcdef0123456789abcdef")
	cfg.NetworkConnectorBaseURL = ""
	cfg.NetworkConnectorNetworkAdminToken = ncTestNetworkToken
	cfg.NetworkConnectorHeartbeatInterval = 60 * time.Second
	cfg.NetworkConnectorSyncBatchSize = domain.DefaultMaxBatch
	cfg.StorefrontPublicURL = "https://shop.example.test"
	if mutate != nil {
		mutate(&cfg)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := server.New(env.db, cfg, logger)
	nc := srv.NetworkConnector
	nc.HTTPClient = fake.srv.Client()
	nc.BackoffBase = 5 * time.Millisecond
	nc.BackoffMax = 20 * time.Millisecond
	nc.MaxAttempts = 3
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, srv
}

func ncCtx() context.Context { return tenant.WithTenant(context.Background(), tid()) }

func ncConnectBody(fake *ncFakeNetwork, nodeName string) map[string]any {
	return map[string]any{
		"network_base_url": fake.srv.URL,
		"binding_code":     fake.bindingCode,
		"node_name":        nodeName,
	}
}

func ncHasDetailField(body map[string]any, field string) bool {
	for _, d := range list(body["details"]) {
		if s(m(d)["field"]) == field {
			return true
		}
	}
	return false
}

func ncLooksUUID(v string) bool {
	return len(v) == 36 && strings.Count(v, "-") == 4
}

// UC-CONN-001：Network Connector 默认关闭（NETWORK_CONNECTOR_ENABLED 未启用）且受权限点保护。
func TestNetworkConnectorDisabledByDefault(t *testing.T) {
	adminHdr := adminAuth(t)

	// 未认证 → 401；无 network-connector:manage 权限 → 403。
	st, body := api(t, http.MethodGet, "/api/admin/v1/network-connector", nil, nil)
	wantStatus(t, st, 401, body, "status unauthenticated")
	wantErrCode(t, body, "AUTH_UNAUTHENTICATED")
	noPerm := pkgLoginLimited(t, []string{"order:read"}, "w30_noperm")
	st, body = api(t, http.MethodGet, "/api/admin/v1/network-connector", nil, noPerm)
	wantStatus(t, st, 403, body, "status without permission")
	wantErrCode(t, body, "AUTH_FORBIDDEN")

	// 默认配置（env.srv 由 config.Load() 构造，未启用 Connector）：enabled=false、state=disabled。
	st, body = api(t, http.MethodGet, "/api/admin/v1/network-connector", nil, adminHdr)
	wantStatus(t, st, 200, body, "status disabled")
	if body["enabled"] != false || s(body["state"]) != domain.StateDisabled || n(body["pending_outbox"]) != 0 {
		t.Fatalf("unexpected disabled status: %v", body)
	}
	if v, ok := body["node_id"]; !ok || v != nil {
		t.Fatalf("node_id must be explicit null when disconnected: %v", body)
	}
	if v, ok := body["full_sync_generation"]; !ok || v != nil {
		t.Fatalf("full_sync_generation must be explicit null when disconnected: %v", body)
	}

	// 未启用时 connect → 409 NETWORK_CONNECTOR_DISABLED；sync → 409 CONFLICT_STATE；disconnect 幂等返回 disabled 状态。
	st, body = api(t, http.MethodPost, "/api/admin/v1/network-connector/connect", map[string]any{
		"network_base_url": "https://network.example.test", "binding_code": "any-code", "node_name": "Shop",
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 409, body, "connect disabled")
	wantErrCode(t, body, "NETWORK_CONNECTOR_DISABLED")
	st, body = api(t, http.MethodPost, "/api/admin/v1/network-connector/sync", nil, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 409, body, "sync disabled")
	wantErrCode(t, body, "CONFLICT_STATE")
	st, body = api(t, http.MethodPost, "/api/admin/v1/network-connector/disconnect", nil, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, body, "disconnect disabled")
	if body["enabled"] != false || s(body["state"]) != domain.StateDisabled {
		t.Fatalf("disconnect when disabled should return disabled status: %v", body)
	}

	// 拥有 network-connector:manage 的受限管理员可读。
	withPerm := pkgLoginLimited(t, []string{domain.PermNetworkConnectorManage}, "w30_ncperm")
	st, body = api(t, http.MethodGet, "/api/admin/v1/network-connector", nil, withPerm)
	wantStatus(t, st, 200, body, "status with permission")
	if body["enabled"] != false || s(body["state"]) != domain.StateDisabled {
		t.Fatalf("unexpected disabled status for permitted admin: %v", body)
	}
}

// UC-CONN-002：管理员 connect（假 Network 注册 + 凭据加密落库 + 幂等/冲突/不可达）与 disconnect（离线成功 + 凭据清除）。
func TestNetworkConnectorConnectAndDisconnect(t *testing.T) {
	ncReset(t)
	fake := newNCFakeNetwork(t)
	ts, srv := ncServer(t, fake, nil)
	adminHdr := adminAuth(t)

	// 1) network_base_url 非 https → 400 VALIDATION_FAILED（不请求 Network）。
	st, body := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/network-connector/connect", map[string]any{
		"network_base_url": "http://network.example.test", "binding_code": fake.bindingCode, "node_name": "Shop Node",
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, body, "connect http url")
	wantErrCode(t, body, "VALIDATION_FAILED")
	if !ncHasDetailField(body, "network_base_url") {
		t.Fatalf("expected details.field=network_base_url: %v", body)
	}
	if len(fake.registerCalls) != 0 {
		t.Fatalf("invalid request must not call network register")
	}

	// 2) 绑定码错误（Network 返回 401 BINDING_CODE_INVALID）→ 400 VALIDATION_FAILED（details 标明 binding_code），不落库。
	st, body = pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/network-connector/connect", map[string]any{
		"network_base_url": fake.srv.URL, "binding_code": "wrong-binding-code", "node_name": "Shop Node",
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, body, "connect bad binding code")
	wantErrCode(t, body, "VALIDATION_FAILED")
	if !ncHasDetailField(body, "binding_code") {
		t.Fatalf("expected details.field=binding_code: %v", body)
	}
	if got := sqlInt(t, `SELECT count(*) FROM networkconnector.connections WHERE tenant_id = $1::uuid`, tid()); got != 0 {
		t.Fatalf("failed connect must not persist connection rows, got %d", got)
	}

	// 3) Network 不可达（register 503）→ 503 NETWORK_UNAVAILABLE，不落库。
	fake.mu.Lock()
	fake.failRegister = true
	fake.mu.Unlock()
	st, body = pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/network-connector/connect", ncConnectBody(fake, "Shop Node"),
		with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 503, body, "connect network unavailable")
	wantErrCode(t, body, "NETWORK_UNAVAILABLE")
	if got := sqlInt(t, `SELECT count(*) FROM networkconnector.connections WHERE tenant_id = $1::uuid`, tid()); got != 0 {
		t.Fatalf("unavailable network must not persist connection rows, got %d", got)
	}
	fake.mu.Lock()
	fake.failRegister = false
	fake.mu.Unlock()

	// 4) 成功 connect（official_domain 省略 → 由 STOREFRONT_PUBLIC_URL 推导为 shop.example.test）。
	connectKey := idemKey()
	st, body = pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/network-connector/connect", ncConnectBody(fake, "Shop Node"),
		with(adminHdr, "Idempotency-Key", connectKey))
	wantStatus(t, st, 200, body, "connect ok")
	if body["enabled"] != true || s(body["state"]) != domain.StateConnected {
		t.Fatalf("unexpected connect status: %v", body)
	}
	if s(body["node_id"]) != fake.nodeID || s(body["node_name"]) != "Shop Node" || s(body["network_base_url"]) != fake.srv.URL {
		t.Fatalf("unexpected connect identity fields: %v", body)
	}
	if s(body["connected_at"]) == "" || n(body["full_sync_generation"]) != 1 {
		t.Fatalf("unexpected connected_at/full_sync_generation: %v", body)
	}
	if _, has := body["node_secret"]; has || strings.Contains(strings.ToLower(s(body["last_error"])), "secret") {
		t.Fatalf("connect response must not expose node secret: %v", body)
	}
	if fake.failures() != 0 {
		t.Fatalf("unexpected signature failures: %d", fake.failures())
	}
	// register 请求内容符合契约。
	if len(fake.registerCalls) == 0 {
		t.Fatalf("register was not called")
	}
	reg := fake.registerCalls[len(fake.registerCalls)-1]
	if s(reg["binding_code"]) != fake.bindingCode || s(reg["node_name"]) != "Shop Node" ||
		s(reg["official_domain"]) != "shop.example.test" || s(reg["protocol_version"]) != "v1" ||
		s(reg["node_url"]) != "https://shop.example.test" {
		t.Fatalf("unexpected register request: %v", reg)
	}
	// DB：凭据为 AES-256-GCM 密文（不含明文 secret），状态 active，审计已写。
	var enc []byte
	var connStatus string
	if err := env.db.Pool.QueryRow(context.Background(), `
		SELECT status, node_secret_encrypted FROM networkconnector.connections
		WHERE tenant_id = $1::uuid ORDER BY created_at DESC LIMIT 1`, tid()).Scan(&connStatus, &enc); err != nil {
		t.Fatalf("query connection: %v", err)
	}
	if connStatus != domain.StatusActive || len(enc) == 0 {
		t.Fatalf("unexpected connection row: status=%s enc_len=%d", connStatus, len(enc))
	}
	if bytes.Contains(enc, []byte(fake.secret)) {
		t.Fatalf("node secret must be encrypted at rest, found plaintext")
	}
	if got := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'network_connector.connected' AND resource_type = 'network_connector'`, tid()); got < 1 {
		t.Fatalf("connected audit log missing")
	}

	// 5) 同幂等键重放 → 200 且返回同一 node_id；换新键重复 connect → 409 CONFLICT_STATE。
	registerCallsBeforeReplay := len(fake.registerCalls)
	st, body = pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/network-connector/connect", ncConnectBody(fake, "Shop Node"),
		with(adminHdr, "Idempotency-Key", connectKey))
	wantStatus(t, st, 200, body, "connect replay")
	if s(body["node_id"]) != fake.nodeID || s(body["state"]) != domain.StateConnected {
		t.Fatalf("unexpected replayed connect response: %v", body)
	}
	if got := len(fake.registerCalls); got != registerCallsBeforeReplay {
		t.Fatalf("idempotent replay must not call register again, before=%d after=%d", registerCallsBeforeReplay, got)
	}
	st, body = pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/network-connector/connect", ncConnectBody(fake, "Shop Node"),
		with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 409, body, "duplicate connect")
	wantErrCode(t, body, "CONFLICT_STATE")

	// 6) GET 状态为 connected。
	st, body = pkgAPI(t, ts, http.MethodGet, "/api/admin/v1/network-connector", nil, adminHdr)
	wantStatus(t, st, 200, body, "status connected")
	if body["enabled"] != true || s(body["state"]) != domain.StateConnected || s(body["node_id"]) != fake.nodeID {
		t.Fatalf("unexpected connected status: %v", body)
	}

	// 7) disconnect：远端撤销失败（503）仍返回 200（尽力而为），本地凭据清除、批次置 dead、审计写入。
	fake.mu.Lock()
	failRevokeBefore := fake.revokeCalls
	fake.failRevoke = true
	fake.mu.Unlock()
	disconnectKey := idemKey()
	st, body = pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/network-connector/disconnect", nil, with(adminHdr, "Idempotency-Key", disconnectKey))
	wantStatus(t, st, 200, body, "disconnect ok despite remote failure")
	if s(body["state"]) != domain.StateDisconnected {
		t.Fatalf("unexpected disconnected status: %v", body)
	}
	if s(body["last_error"]) == "" || !strings.Contains(s(body["last_error"]), "remote revoke failed") {
		t.Fatalf("expected last_error to note remote revoke failure: %v", body)
	}
	if fake.revokeCalls <= failRevokeBefore {
		t.Fatalf("expected best-effort remote revoke call")
	}
	if got := sqlInt(t, `SELECT count(*) FROM networkconnector.connections WHERE tenant_id = $1::uuid AND status = 'disconnected' AND node_secret_encrypted IS NULL`, tid()); got != 1 {
		t.Fatalf("disconnected connection must clear secret, rows=%d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'network_connector.disconnected'`, tid()); got < 1 {
		t.Fatalf("disconnected audit log missing")
	}

	// 8) disconnect 幂等重放与重复调用：200 disconnected；worker 不再发送任何请求。
	before := fake.requestCount()
	if _, err := srv.NetworkConnector.ProcessOnce(ncCtx()); err != nil {
		t.Fatalf("ProcessOnce after disconnect: %v", err)
	}
	if fake.requestCount() != before {
		t.Fatalf("worker must not send requests after disconnect")
	}
	st, body = pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/network-connector/disconnect", nil, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, body, "disconnect idempotent")
	if s(body["state"]) != domain.StateDisconnected {
		t.Fatalf("unexpected state after repeated disconnect: %v", body)
	}
}

// UC-CONN-003：connect 后全量 Feed 同步（config 拉取 + 签名 heartbeat + generation=1 Feed 批次），幂等不重发，
// POST /sync 触发新代次（generation=2、新 full_sync_id）。
func TestNetworkConnectorFullSync(t *testing.T) {
	ncReset(t)
	fake := newNCFakeNetwork(t)
	ts, srv := ncServer(t, fake, nil)
	adminHdr := adminAuth(t)
	suffix := strings.ReplaceAll(ids.New()[:13], "-", "")

	priceA := int64(1999)
	pA := createProduct(t, adminHdr, "w30-feed-a-"+suffix, "Feed Tee A", "Feed 商品 A", priceA, 5, "USD")
	pB := createProduct(t, adminHdr, "w30-feed-b-"+suffix, "Feed Tee B", "Feed 商品 B", 2999, 3, "USD")

	st, body := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/network-connector/connect", ncConnectBody(fake, "Feed Node"),
		with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, body, "connect")
	if len(fake.requestsFor("/connector/v1/feed-batches")) != 0 {
		t.Fatalf("connect must not send feed batches synchronously (worker does)")
	}

	// 第一轮 worker：拉取配置 + 发送全量 Feed 批次 + 心跳。
	res, err := srv.NetworkConnector.ProcessOnce(ncCtx())
	if err != nil {
		t.Fatalf("ProcessOnce #1: %v", err)
	}
	if res.FeedBatchesCreated != 1 || res.BatchesSent != 1 || !res.ConfigPulled || !res.HeartbeatSent {
		t.Fatalf("unexpected ProcessOnce #1 result: %+v", res)
	}
	if fake.failures() != 0 {
		t.Fatalf("signature failures: %d", fake.failures())
	}
	configs := fake.requestsFor("/connector/v1/config")
	heartbeats := fake.requestsFor("/connector/v1/heartbeat")
	if len(configs) != 1 || s(configs[0].JSON["protocol_version"]) != "v1" {
		t.Fatalf("expected 1 signed config request, got %d", len(configs))
	}
	if len(heartbeats) != 1 {
		t.Fatalf("expected 1 heartbeat, got %d", len(heartbeats))
	}
	if s(heartbeats[0].JSON["node_id"]) != fake.nodeID || s(heartbeats[0].JSON["protocol_version"]) != "v1" {
		t.Fatalf("unexpected heartbeat payload: %v", heartbeats[0].JSON)
	}

	feeds := fake.requestsFor("/connector/v1/feed-batches")
	if len(feeds) != 1 {
		t.Fatalf("expected 1 feed batch, got %d", len(feeds))
	}
	fb := feeds[0].JSON
	if n(fb["generation"]) != 1 || !ncLooksUUID(s(fb["batch_id"])) || !ncLooksUUID(s(fb["full_sync_id"])) {
		t.Fatalf("unexpected feed batch envelope: generation=%v batch_id=%v full_sync_id=%v", fb["generation"], fb["batch_id"], fb["full_sync_id"])
	}
	items := list(fb["items"])
	if len(items) == 0 || len(items) > domain.DefaultMaxBatch {
		t.Fatalf("unexpected feed batch item count: %d", len(items))
	}
	byProduct := map[string]map[string]any{}
	for _, it := range items {
		im := m(it)
		byProduct[s(im["item_id"])] = im
		if s(im["status"]) != "active" {
			t.Fatalf("feed item status must be active: %v", im)
		}
	}
	itA := byProduct[pA.ID]
	if itA == nil {
		t.Fatalf("product A missing from feed batch (items=%d)", len(items))
	}
	if s(itA["node_product_id"]) != pA.ID || s(itA["title"]) != "Feed Tee A" || s(itA["availability"]) != "in_stock" ||
		s(itA["currency"]) != "USD" || n(itA["price_minor"]) != priceA ||
		s(itA["official_url"]) != "https://shop.example.test/products/"+pA.ID ||
		s(itA["updated_at"]) == "" || n(itA["sequence"]) <= 0 {
		t.Fatalf("unexpected feed item A: %v", itA)
	}
	if byProduct[pB.ID] == nil {
		t.Fatalf("product B missing from feed batch")
	}
	// Feed 项不包含客户 PII / 比价字段。
	rawA, _ := json.Marshal(itA)
	for _, unwanted := range []string{"email", "customer", "compare_at", "rank"} {
		if strings.Contains(strings.ToLower(string(rawA)), unwanted) {
			t.Fatalf("feed item leaks forbidden field %q: %s", unwanted, rawA)
		}
	}

	// 第二轮 worker：同代次不重复生成/发送（心跳也因 60s 间隔不重发）。
	before := fake.requestCount()
	res, err = srv.NetworkConnector.ProcessOnce(ncCtx())
	if err != nil {
		t.Fatalf("ProcessOnce #2: %v", err)
	}
	if res.FeedBatchesCreated != 0 || res.BatchesSent != 0 || res.ConfigPulled || res.HeartbeatSent {
		t.Fatalf("second ProcessOnce must be a no-op, got %+v", res)
	}
	if fake.requestCount() != before {
		t.Fatalf("second ProcessOnce must not send requests")
	}

	// 手动触发同步：POST /sync → 202 {queued:true}；幂等重放；ProcessOnce 生成 generation=2 新批次。
	syncKey := idemKey()
	st, body = pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/network-connector/sync", nil, with(adminHdr, "Idempotency-Key", syncKey))
	wantStatus(t, st, 202, body, "sync accepted")
	if body["queued"] != true {
		t.Fatalf("unexpected sync response: %v", body)
	}
	st, body = pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/network-connector/sync", nil, with(adminHdr, "Idempotency-Key", syncKey))
	wantStatus(t, st, 202, body, "sync replay")
	if body["queued"] != true {
		t.Fatalf("unexpected replayed sync response: %v", body)
	}
	res, err = srv.NetworkConnector.ProcessOnce(ncCtx())
	if err != nil {
		t.Fatalf("ProcessOnce #3: %v", err)
	}
	if res.FeedBatchesCreated != 1 || res.BatchesSent != 1 {
		t.Fatalf("expected new generation feed batch after sync, got %+v", res)
	}
	feeds = fake.requestsFor("/connector/v1/feed-batches")
	if len(feeds) != 2 {
		t.Fatalf("expected 2 feed batches after sync, got %d", len(feeds))
	}
	gen2 := feeds[1].JSON
	if n(gen2["generation"]) != 2 || s(gen2["full_sync_id"]) == s(fb["full_sync_id"]) || s(gen2["batch_id"]) == s(fb["batch_id"]) {
		t.Fatalf("generation 2 batch must use new full_sync_id/batch_id: %v", gen2)
	}
	// 状态反映最新代次与同步时间。
	st, body = pkgAPI(t, ts, http.MethodGet, "/api/admin/v1/network-connector", nil, adminHdr)
	wantStatus(t, st, 200, body, "status after sync")
	if n(body["full_sync_generation"]) != 2 || s(body["last_sync_at"]) == "" || s(body["last_heartbeat_at"]) == "" {
		t.Fatalf("unexpected status after sync: %v", body)
	}
	if got := sqlInt(t, `SELECT count(*) FROM networkconnector.sync_batches WHERE tenant_id = $1::uuid AND kind = 'feed' AND status = 'sent'`, tid()); got != 2 {
		t.Fatalf("expected 2 sent feed batches in DB, got %d", got)
	}
}

// UC-CONN-004：商品 Outbox 事件 → 事件队列 → 签名事件批次（product.unpublished / product.changed / product.deleted 映射与幂等）。
func TestNetworkConnectorEventSync(t *testing.T) {
	ncReset(t)
	fake := newNCFakeNetwork(t)
	ts, srv := ncServer(t, fake, nil)
	adminHdr := adminAuth(t)
	suffix := strings.ReplaceAll(ids.New()[:13], "-", "")

	p := createProduct(t, adminHdr, "w30-event-"+suffix, "Event Tee", "事件商品", 2599, 4, "USD")
	st, body := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/network-connector/connect", ncConnectBody(fake, "Event Node"),
		with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, body, "connect")
	if _, err := srv.NetworkConnector.ProcessOnce(ncCtx()); err != nil {
		t.Fatalf("initial ProcessOnce: %v", err)
	}
	if len(fake.requestsFor("/connector/v1/events")) != 0 {
		t.Fatalf("no events expected before product changes")
	}

	// 下架（product.unpublished）→ 重新上架（product.changed, status=published）。
	st, body = api(t, http.MethodPost, "/api/admin/v1/products/"+p.ID+"/unpublish", nil, adminHdr)
	wantStatus(t, st, 200, body, "unpublish product")
	st, body = api(t, http.MethodPost, "/api/admin/v1/products/"+p.ID+"/publish", nil, adminHdr)
	wantStatus(t, st, 200, body, "republish product")

	// 已删除商品的 changed 事件（商品不存在）应映射为 product.deleted。
	missingID := ids.New()
	if _, err := outbox.Enqueue(context.Background(), env.db, outbox.EnqueueInput{
		TenantID: tid(), AggregateType: "product", AggregateID: missingID, EventType: domain.EventTypeProductChanged,
		Payload: map[string]any{"product_id": missingID, "changed_at": time.Now().UTC().Format(time.RFC3339)},
	}); err != nil {
		t.Fatalf("enqueue missing-product outbox event: %v", err)
	}

	res, err := srv.NetworkConnector.ProcessOnce(ncCtx())
	if err != nil {
		t.Fatalf("ProcessOnce events: %v", err)
	}
	if res.EventsQueued != 3 || res.EventBatchesCreated != 1 || res.BatchesSent != 1 {
		t.Fatalf("unexpected event ProcessOnce result: %+v", res)
	}
	if fake.failures() != 0 {
		t.Fatalf("signature failures: %d", fake.failures())
	}
	evReqs := fake.requestsFor("/connector/v1/events")
	if len(evReqs) != 1 {
		t.Fatalf("expected 1 events batch, got %d", len(evReqs))
	}
	eb := evReqs[0].JSON
	if !ncLooksUUID(s(eb["batch_id"])) {
		t.Fatalf("events batch_id invalid: %v", eb["batch_id"])
	}
	events := list(eb["events"])
	if len(events) != 3 {
		t.Fatalf("expected 3 events, got %d: %v", len(events), events)
	}
	seenIDs := map[string]bool{}
	var unpublished, changed, deleted map[string]any
	for _, ev := range events {
		em := m(ev)
		eid := s(em["event_id"])
		if !ncLooksUUID(eid) || seenIDs[eid] {
			t.Fatalf("event_id must be unique UUID: %q", eid)
		}
		seenIDs[eid] = true
		if _, err := time.Parse(time.RFC3339Nano, s(em["occurred_at"])); err != nil {
			t.Fatalf("occurred_at not RFC3339: %v", em["occurred_at"])
		}
		payload := m(em["payload"])
		switch s(em["type"]) {
		case domain.EventTypeProductUnpublished:
			if s(payload["node_product_id"]) == p.ID {
				unpublished = payload
				if s(payload["reason"]) != domain.ReasonProductUnpublished || s(payload["offer_id"]) != p.ID {
					t.Fatalf("unexpected unpublished payload: %v", payload)
				}
			}
		case domain.EventTypeProductChanged:
			if s(payload["node_product_id"]) == p.ID {
				changed = payload
			}
		case domain.EventTypeProductDeleted:
			if s(payload["node_product_id"]) == missingID {
				deleted = payload
				if s(payload["reason"]) != domain.ReasonProductDeleted || s(payload["offer_id"]) != missingID {
					t.Fatalf("unexpected deleted payload: %v", payload)
				}
			}
		default:
			t.Fatalf("unexpected event type: %v", em["type"])
		}
	}
	if unpublished == nil || changed == nil || deleted == nil {
		t.Fatalf("missing expected event types: unpublished=%v changed=%v deleted=%v", unpublished != nil, changed != nil, deleted != nil)
	}
	if s(changed["status"]) != "active" || s(changed["title"]) != "Event Tee" || n(changed["price_minor"]) != 2599 ||
		s(changed["currency"]) != "USD" || s(changed["availability"]) != "in_stock" ||
		s(changed["official_url"]) != "https://shop.example.test/products/"+p.ID {
		t.Fatalf("unexpected product.changed payload: %v", changed)
	}
	if _, has := changed["item_id"]; has {
		t.Fatalf("product.changed payload must not contain item_id: %v", changed)
	}

	// 队列与批次状态：event_queue 全部 sent、sync_batches(kind=events) sent。
	if got := sqlInt(t, `SELECT count(*) FROM networkconnector.event_queue WHERE tenant_id = $1::uuid AND status = 'sent'`, tid()); got != 3 {
		t.Fatalf("expected 3 sent events in queue, got %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM networkconnector.sync_batches WHERE tenant_id = $1::uuid AND kind = 'events' AND status = 'sent' AND item_count = 3`, tid()); got != 1 {
		t.Fatalf("expected 1 sent events batch row, got %d", got)
	}

	// 再跑一轮：不重复发送事件，也不生成新的空事件批次。
	before := fake.requestCount()
	res, err = srv.NetworkConnector.ProcessOnce(ncCtx())
	if err != nil {
		t.Fatalf("ProcessOnce #3: %v", err)
	}
	if res.EventsQueued != 0 || res.EventBatchesCreated != 0 || fake.requestCount() != before {
		t.Fatalf("events must not be resent: %+v", res)
	}
	if len(fake.requestsFor("/connector/v1/events")) != 1 {
		t.Fatalf("expected exactly 1 events batch request")
	}
}

// UC-CONN-005：Network 不可用/节点撤销时的重试退避与降级——批次失败带 next_attempt_at 重试，期间商城 API 正常；恢复后重试成功；
// 节点撤销（401 NODE_REVOKED）置 error 不崩溃，可 disconnect 清理。
func TestNetworkConnectorRetryAndDegrade(t *testing.T) {
	ncReset(t)
	fake := newNCFakeNetwork(t)
	ts, srv := ncServer(t, fake, nil)
	adminHdr := adminAuth(t)
	suffix := strings.ReplaceAll(ids.New()[:13], "-", "")
	p := createProduct(t, adminHdr, "w30-retry-"+suffix, "Retry Tee", "重试商品", 1599, 2, "USD")

	st, body := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/network-connector/connect", ncConnectBody(fake, "Retry Node"),
		with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, body, "connect")

	// 假 Network 对 feed-batches 前 2 次返回 503。
	fake.mu.Lock()
	fake.failFeedRemaining = 2
	fake.mu.Unlock()

	res, err := srv.NetworkConnector.ProcessOnce(ncCtx())
	if err != nil {
		t.Fatalf("ProcessOnce #1: %v", err)
	}
	if res.BatchesFailed != 1 || res.BatchesSent != 0 {
		t.Fatalf("expected 1 failed batch, got %+v", res)
	}
	var status string
	var attempts int
	var nextAttempt *time.Time
	if err := env.db.Pool.QueryRow(context.Background(), `
		SELECT status, attempts, next_attempt_at FROM networkconnector.sync_batches
		WHERE tenant_id = $1::uuid AND kind = 'feed' ORDER BY created_at DESC LIMIT 1`, tid()).Scan(&status, &attempts, &nextAttempt); err != nil {
		t.Fatalf("query failed batch: %v", err)
	}
	if status != domain.BatchFailed || attempts != 1 || nextAttempt == nil {
		t.Fatalf("unexpected failed batch row: status=%s attempts=%d next=%v", status, attempts, nextAttempt)
	}
	// 降级保证：Connector 失败期间公开商品 API 与健康检查正常（交易路径不依赖 Connector）。
	st, pub := api(t, http.MethodGet, "/api/v1/catalog/products/"+p.ID, nil, nil)
	wantStatus(t, st, 200, pub, "public catalog during connector outage")
	st, hz := api(t, http.MethodGet, "/healthz", nil, nil)
	wantStatus(t, st, 200, hz, "healthz during connector outage")
	st, body = pkgAPI(t, ts, http.MethodGet, "/api/admin/v1/network-connector", nil, adminHdr)
	wantStatus(t, st, 200, body, "status during outage")
	if s(body["state"]) != domain.StateConnected || s(body["last_error"]) == "" {
		t.Fatalf("connection should stay connected with last_error during retryable failure: %v", body)
	}

	// 退避到期后重试（第 2 次仍 503），再次到期后成功。
	time.Sleep(30 * time.Millisecond)
	res, err = srv.NetworkConnector.ProcessOnce(ncCtx())
	if err != nil {
		t.Fatalf("ProcessOnce #2: %v", err)
	}
	if res.BatchesFailed != 1 || res.BatchesSent != 0 {
		t.Fatalf("expected second failure, got %+v", res)
	}
	time.Sleep(40 * time.Millisecond)
	res, err = srv.NetworkConnector.ProcessOnce(ncCtx())
	if err != nil {
		t.Fatalf("ProcessOnce #3: %v", err)
	}
	if res.BatchesSent != 1 || res.BatchesFailed != 0 {
		t.Fatalf("expected retry success, got %+v", res)
	}
	if err := env.db.Pool.QueryRow(context.Background(), `
		SELECT status, attempts, last_error FROM networkconnector.sync_batches
		WHERE tenant_id = $1::uuid AND kind = 'feed' ORDER BY created_at DESC LIMIT 1`, tid()).Scan(&status, &attempts, &nextAttempt); err != nil {
		t.Fatalf("query sent batch: %v", err)
	}
	if status != domain.BatchSent || attempts != 3 {
		t.Fatalf("unexpected sent batch row: status=%s attempts=%d", status, attempts)
	}
	if got := len(fake.requestsFor("/connector/v1/feed-batches")); got != 3 {
		t.Fatalf("expected 3 feed attempts, got %d", got)
	}

	// 节点被撤销：触发新代次同步 → 假 Network 返回 401 NODE_REVOKED → 连接置 error、批次 dead，不崩溃。
	fake.setRevoked(true)
	st, body = pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/network-connector/sync", nil, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 202, body, "sync for revoked node")
	res, err = srv.NetworkConnector.ProcessOnce(ncCtx())
	if err != nil {
		t.Fatalf("ProcessOnce after revoke must not return error: %v", err)
	}
	if res.BatchesFailed != 1 {
		t.Fatalf("expected revoked batch failure count, got %+v", res)
	}
	st, body = pkgAPI(t, ts, http.MethodGet, "/api/admin/v1/network-connector", nil, adminHdr)
	wantStatus(t, st, 200, body, "status after revoke")
	if s(body["state"]) != domain.StateError || !strings.Contains(strings.ToLower(s(body["last_error"])), "revoked") {
		t.Fatalf("expected error state with NODE_REVOKED reason, got %v", body)
	}
	if got := sqlInt(t, `SELECT count(*) FROM networkconnector.sync_batches WHERE tenant_id = $1::uuid AND status = 'dead'`, tid()); got < 1 {
		t.Fatalf("expected dead batch after node revoke")
	}
	// error 状态不再出站；ProcessOnce 安全空转。
	before := fake.requestCount()
	if _, err := srv.NetworkConnector.ProcessOnce(ncCtx()); err != nil {
		t.Fatalf("ProcessOnce in error state: %v", err)
	}
	if fake.requestCount() != before {
		t.Fatalf("error-state connection must not send requests")
	}
	// 恢复路径：disconnect 清除凭据（远端撤销成功）→ disconnected。
	fake.mu.Lock()
	fake.failRevoke = false
	fake.mu.Unlock()
	st, body = pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/network-connector/disconnect", nil, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, body, "disconnect after revoke")
	if s(body["state"]) != domain.StateDisconnected {
		t.Fatalf("expected disconnected after cleanup, got %v", body)
	}
}
