// spec: UC-EXT-045, UC-EXT-048

package handler

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testSecret     = "whsec_0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	testEventID    = "evt-0190a5b0-0000-7000-8000-000000000001"
	testDeliveryID = "dlv-0190a5b0-0000-7000-8000-000000000001"
	testOrderID    = "ord-0190a5b0-0000-7000-8000-000000000001"
	testEventType  = "order.paid"
)

var fixedNow = time.Unix(1_800_000_000, 0).UTC()

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// signBody 在测试侧独立实现平台签名算法，避免与被测代码共用同一份实现。
func signBody(secret string, ts int64, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(ts, 10)))
	mac.Write([]byte("."))
	mac.Write(body)
	return "v1=" + hex.EncodeToString(mac.Sum(nil))
}

func newEnvelope(eventID, eventType, orderID string) []byte {
	b, _ := json.Marshal(map[string]any{
		"id":           eventID,
		"type":         eventType,
		"source":       "niceshoply",
		"time":         fixedNow.Format(time.RFC3339),
		"subject":      "order/" + orderID,
		"data_version": 1,
		"data":         map[string]any{"order_id": orderID, "status": "paid"},
	})
	return b
}

func signedRequest(t *testing.T, secret string, ts int64, body []byte, eventID, deliveryID, eventType string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, WebhookPath, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(HeaderEventID, eventID)
	req.Header.Set(HeaderDeliveryID, deliveryID)
	req.Header.Set(HeaderTimestamp, strconv.FormatInt(ts, 10))
	req.Header.Set(HeaderSignature, signBody(secret, ts, body))
	req.Header.Set(HeaderEventType, eventType)
	return req
}

func serve(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decodeMap(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response body %q: %v", rec.Body.String(), err)
	}
	return out
}

func jsonLogger(buf io.Writer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// UC：GET /healthz 返回 200 {"status":"ok"}，非 GET 返回 405。
func TestHealthz(t *testing.T) {
	h := NewHandler(Config{WebhookSecret: testSecret, Now: func() time.Time { return fixedNow }, Logger: jsonLogger(io.Discard)})

	rec := serve(h, httptest.NewRequest(http.MethodGet, HealthPath, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /healthz status = %d, want 200", rec.Code)
	}
	body := decodeMap(t, rec)
	if body["status"] != "ok" {
		t.Fatalf("GET /healthz body = %v, want status ok", body)
	}

	rec = serve(h, httptest.NewRequest(http.MethodPost, HealthPath, nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /healthz status = %d, want 405", rec.Code)
	}
}

// UC：正确签名请求返回 200，记录 Sent() 并输出 JSON 日志 notification_sent（event id/type/order id）。
func TestWebhookValidSignatureAccepted(t *testing.T) {
	var logBuf syncBuffer
	h := NewHandler(Config{
		WebhookSecret: testSecret,
		Now:           func() time.Time { return fixedNow },
		Logger:        jsonLogger(&logBuf),
	})
	body := newEnvelope(testEventID, testEventType, testOrderID)
	req := signedRequest(t, testSecret, fixedNow.Unix(), body, testEventID, testDeliveryID, testEventType)

	rec := serve(h, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("signed webhook status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	resp := decodeMap(t, rec)
	if resp["status"] != "ok" || resp["notification"] != "notification_sent" ||
		resp["event_id"] != testEventID || resp["event_type"] != testEventType || resp["order_id"] != testOrderID {
		t.Fatalf("unexpected response: %v", resp)
	}
	sent := h.Sent()
	if len(sent) != 1 {
		t.Fatalf("Sent() len = %d, want 1", len(sent))
	}
	if sent[0].EventID != testEventID || sent[0].EventType != testEventType || sent[0].OrderID != testOrderID || sent[0].DeliveryID != testDeliveryID {
		t.Fatalf("unexpected SentRecord: %+v", sent[0])
	}
	if !sent[0].SentAt.Equal(fixedNow) {
		t.Fatalf("SentAt = %v, want %v", sent[0].SentAt, fixedNow)
	}

	// 日志必须包含一条 JSON 格式的 notification_sent，字段含 event id / type / order id。
	var logLine map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logBuf.String()), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil && m["msg"] == "notification_sent" {
			logLine = m
			break
		}
	}
	if logLine == nil {
		t.Fatalf("missing notification_sent json log line, got: %s", logBuf.String())
	}
	if logLine["event_id"] != testEventID || logLine["event_type"] != testEventType || logLine["order_id"] != testOrderID {
		t.Fatalf("unexpected notification_sent log fields: %v", logLine)
	}
}

// UC：篡改 body 后签名不匹配返回 401，不记录通知。
func TestWebhookTamperedBodyRejected(t *testing.T) {
	h := NewHandler(Config{WebhookSecret: testSecret, Now: func() time.Time { return fixedNow }, Logger: jsonLogger(io.Discard)})
	body := newEnvelope(testEventID, testEventType, testOrderID)
	req := signedRequest(t, testSecret, fixedNow.Unix(), body, testEventID, testDeliveryID, testEventType)
	tampered := bytes.Replace(body, []byte(`"paid"`), []byte(`"refunded"`), 1)
	if bytes.Equal(tampered, body) {
		t.Fatal("test setup: tampered body identical to original")
	}
	req.Body = io.NopCloser(bytes.NewReader(tampered))
	req.ContentLength = int64(len(tampered))

	rec := serve(h, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("tampered body status = %d, want 401", rec.Code)
	}
	if errCode := decodeMap(t, rec)["error"]; errCode != "invalid_signature" {
		t.Fatalf("tampered body error = %v, want invalid_signature", errCode)
	}
	if got := len(h.Sent()); got != 0 {
		t.Fatalf("tampered request must not notify, got %d", got)
	}
}

// UC：错误 secret 签名返回 401。
func TestWebhookWrongSecretRejected(t *testing.T) {
	h := NewHandler(Config{WebhookSecret: testSecret, Now: func() time.Time { return fixedNow }, Logger: jsonLogger(io.Discard)})
	body := newEnvelope(testEventID, testEventType, testOrderID)
	req := signedRequest(t, "whsec_wrong_secret", fixedNow.Unix(), body, testEventID, testDeliveryID, testEventType)

	rec := serve(h, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong secret status = %d, want 401", rec.Code)
	}
	if got := len(h.Sent()); got != 0 {
		t.Fatalf("wrong secret must not notify, got %d", got)
	}
}

// UC：时间戳超出 ±300s 窗口返回 401；边界 ±300s 仍接受。
func TestWebhookStaleTimestampRejected(t *testing.T) {
	newHandler := func() *Handler {
		return NewHandler(Config{WebhookSecret: testSecret, Now: func() time.Time { return fixedNow }, Logger: jsonLogger(io.Discard)})
	}
	body := newEnvelope(testEventID, testEventType, testOrderID)

	for _, tc := range []struct {
		name string
		ts   int64
		want int
	}{
		{"stale_301", fixedNow.Unix() - 301, http.StatusUnauthorized},
		{"future_301", fixedNow.Unix() + 301, http.StatusUnauthorized},
		{"boundary_past_300", fixedNow.Unix() - 300, http.StatusOK},
		{"boundary_future_300", fixedNow.Unix() + 300, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHandler()
			req := signedRequest(t, testSecret, tc.ts, body, testEventID, testDeliveryID, testEventType)
			rec := serve(h, req)
			if rec.Code != tc.want {
				t.Fatalf("ts offset %d: status = %d, want %d; body=%s", tc.ts-fixedNow.Unix(), rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}

// UC：缺少任一必需 Webhook 头或时间戳非整数 → 401。
func TestWebhookMissingHeadersRejected(t *testing.T) {
	body := newEnvelope(testEventID, testEventType, testOrderID)
	headers := []string{HeaderEventID, HeaderDeliveryID, HeaderTimestamp, HeaderSignature, HeaderEventType}
	for _, hdr := range headers {
		t.Run("missing_"+hdr, func(t *testing.T) {
			h := NewHandler(Config{WebhookSecret: testSecret, Now: func() time.Time { return fixedNow }, Logger: jsonLogger(io.Discard)})
			req := signedRequest(t, testSecret, fixedNow.Unix(), body, testEventID, testDeliveryID, testEventType)
			req.Header.Del(hdr)
			rec := serve(h, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("missing %s: status = %d, want 401", hdr, rec.Code)
			}
			if errCode := decodeMap(t, rec)["error"]; errCode != "missing_headers" {
				t.Fatalf("missing %s: error = %v, want missing_headers", hdr, errCode)
			}
		})
	}

	t.Run("non_numeric_timestamp", func(t *testing.T) {
		h := NewHandler(Config{WebhookSecret: testSecret, Now: func() time.Time { return fixedNow }, Logger: jsonLogger(io.Discard)})
		req := signedRequest(t, testSecret, fixedNow.Unix(), body, testEventID, testDeliveryID, testEventType)
		req.Header.Set(HeaderTimestamp, "not-a-number")
		rec := serve(h, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("non-numeric timestamp status = %d, want 401", rec.Code)
		}
	})
}

// UC：同 event id 或同 delivery id 重放返回 409，不重复通知。
func TestWebhookReplayRejected(t *testing.T) {
	h := NewHandler(Config{WebhookSecret: testSecret, Now: func() time.Time { return fixedNow }, Logger: jsonLogger(io.Discard)})
	body := newEnvelope(testEventID, testEventType, testOrderID)

	first := served(t, h, signedRequest(t, testSecret, fixedNow.Unix(), body, testEventID, testDeliveryID, testEventType), http.StatusOK)
	if first["notification"] != "notification_sent" {
		t.Fatalf("first delivery response = %v", first)
	}

	// 1) 原样重放（同 event id + 同 delivery id）
	rec := serve(h, signedRequest(t, testSecret, fixedNow.Unix(), body, testEventID, testDeliveryID, testEventType))
	if rec.Code != http.StatusConflict {
		t.Fatalf("exact replay status = %d, want 409", rec.Code)
	}
	if errCode := decodeMap(t, rec)["error"]; errCode != "duplicate_delivery" {
		t.Fatalf("exact replay error = %v, want duplicate_delivery", errCode)
	}
	// 2) 同 event id，新 delivery id
	rec = serve(h, signedRequest(t, testSecret, fixedNow.Unix(), body, testEventID, "dlv-new-0002", testEventType))
	if rec.Code != http.StatusConflict {
		t.Fatalf("same event replay status = %d, want 409", rec.Code)
	}
	// 3) 同 delivery id，新 event id
	body2 := newEnvelope("evt-new-0002", testEventType, testOrderID)
	rec = serve(h, signedRequest(t, testSecret, fixedNow.Unix(), body2, "evt-new-0002", testDeliveryID, testEventType))
	if rec.Code != http.StatusConflict {
		t.Fatalf("same delivery replay status = %d, want 409", rec.Code)
	}

	if got := len(h.Sent()); got != 1 {
		t.Fatalf("Sent() len = %d, want 1 after replays", got)
	}
	if got := h.DuplicateCount(); got != 3 {
		t.Fatalf("DuplicateCount() = %d, want 3", got)
	}
}

func served(t *testing.T, h http.Handler, req *http.Request, want int) map[string]any {
	t.Helper()
	rec := serve(h, req)
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, want, rec.Body.String())
	}
	return decodeMap(t, rec)
}

type notifyHit struct {
	EventID   string `json:"event_id"`
	EventType string `json:"event_type"`
	OrderID   string `json:"order_id"`
	Event     struct {
		ID string `json:"id"`
	} `json:"event"`
}

func newNotifyReceiver(t *testing.T, fail *atomic.Bool) (*httptest.Server, func() []notifyHit) {
	t.Helper()
	var mu sync.Mutex
	var hits []notifyHit
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var hit notifyHit
		_ = json.Unmarshal(raw, &hit)
		mu.Lock()
		hits = append(hits, hit)
		mu.Unlock()
		if fail != nil && fail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	return srv, func() []notifyHit {
		mu.Lock()
		defer mu.Unlock()
		return append([]notifyHit(nil), hits...)
	}
}

// UC：配置 NotifyURL 时转发一次下游通知，载荷含 event/order 字段。
func TestWebhookNotifyForward(t *testing.T) {
	recv, hits := newNotifyReceiver(t, nil)
	h := NewHandler(Config{
		WebhookSecret: testSecret,
		NotifyURL:     recv.URL,
		Now:           func() time.Time { return fixedNow },
		Logger:        jsonLogger(io.Discard),
	})
	body := newEnvelope(testEventID, testEventType, testOrderID)
	resp := served(t, h, signedRequest(t, testSecret, fixedNow.Unix(), body, testEventID, testDeliveryID, testEventType), http.StatusOK)
	if resp["status"] != "ok" {
		t.Fatalf("unexpected response: %v", resp)
	}
	got := hits()
	if len(got) != 1 {
		t.Fatalf("notify receiver hits = %d, want 1", len(got))
	}
	if got[0].EventID != testEventID || got[0].EventType != testEventType || got[0].OrderID != testOrderID || got[0].Event.ID != testEventID {
		t.Fatalf("unexpected forwarded payload: %+v", got[0])
	}
}

// UC：下游转发失败返回 502 并释放去重预占，平台重试可再次成功。
func TestWebhookNotifyFailureAllowsRetry(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	recv, hits := newNotifyReceiver(t, &fail)
	h := NewHandler(Config{
		WebhookSecret: testSecret,
		NotifyURL:     recv.URL,
		Now:           func() time.Time { return fixedNow },
		Logger:        jsonLogger(io.Discard),
	})
	body := newEnvelope(testEventID, testEventType, testOrderID)
	req := signedRequest(t, testSecret, fixedNow.Unix(), body, testEventID, testDeliveryID, testEventType)
	rec := serve(h, req)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("notify failure status = %d, want 502", rec.Code)
	}
	if len(h.Sent()) != 0 {
		t.Fatalf("failed forward must not record Sent()")
	}

	fail.Store(false)
	resp := served(t, h, signedRequest(t, testSecret, fixedNow.Unix(), body, testEventID, testDeliveryID, testEventType), http.StatusOK)
	if resp["status"] != "ok" {
		t.Fatalf("retry response = %v", resp)
	}
	if len(h.Sent()) != 1 {
		t.Fatalf("retry must record exactly 1 Sent(), got %d", len(h.Sent()))
	}
	if got := hits(); len(got) != 2 {
		t.Fatalf("notify receiver hits = %d, want 2 (1 failed + 1 ok)", len(got))
	}
}

type dataAPIReq struct {
	method string
	path   string
	auth   string
	idem   string
	body   string
}

func newFakePlatformAPI(t *testing.T, kvFail *atomic.Bool) (*httptest.Server, func() []dataAPIReq) {
	t.Helper()
	var mu sync.Mutex
	var reqs []dataAPIReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		reqs = append(reqs, dataAPIReq{
			method: r.Method, path: r.URL.Path,
			auth: r.Header.Get("Authorization"), idem: r.Header.Get("Idempotency-Key"), body: string(raw),
		})
		mu.Unlock()
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/ext/v1/data/kv/"):
			if kvFail != nil && kvFail.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":{"code":"INTERNAL","message":"kv unavailable"}}`))
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"key":"k","value":{}}`))
		case strings.HasPrefix(r.URL.Path, "/api/ext/v1/data/records/"):
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"rec-1","collection":"notification_log","data":{}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() []dataAPIReq {
		mu.Lock()
		defer mu.Unlock()
		return append([]dataAPIReq(nil), reqs...)
	}
}

// UC：配置平台数据 API 时写入 KV processed:<eventID> 与 Records notification_log；
// KV 写入失败时降级为内存去重（200，warn 日志），重放仍 409。
func TestWebhookPersistsKVAndRecords(t *testing.T) {
	var kvFail atomic.Bool
	fake, reqs := newFakePlatformAPI(t, &kvFail)
	var logBuf syncBuffer
	h := NewHandler(Config{
		WebhookSecret:   testSecret,
		PlatformAPIBase: fake.URL,
		AccessToken:     "nsat_test_access_token",
		Now:             func() time.Time { return fixedNow },
		Logger:          jsonLogger(&logBuf),
	})
	body := newEnvelope(testEventID, testEventType, testOrderID)
	resp := served(t, h, signedRequest(t, testSecret, fixedNow.Unix(), body, testEventID, testDeliveryID, testEventType), http.StatusOK)
	if resp["kv_persisted"] != true || resp["record_persisted"] != true {
		t.Fatalf("expected kv_persisted and record_persisted true, got %v", resp)
	}

	got := reqs()
	if len(got) != 2 {
		t.Fatalf("platform data API calls = %d, want 2: %+v", len(got), got)
	}
	kvReq, recReq := got[0], got[1]
	wantKVPath := "/api/ext/v1/data/kv/" + ProcessedKVKey(testEventID)
	if kvReq.method != http.MethodPut || kvReq.path != wantKVPath {
		t.Fatalf("kv request = %s %s, want PUT %s", kvReq.method, kvReq.path, wantKVPath)
	}
	if kvReq.auth != "Bearer nsat_test_access_token" {
		t.Fatalf("kv auth header = %q", kvReq.auth)
	}
	if len(kvReq.idem) < 16 || len(kvReq.idem) > 255 {
		t.Fatalf("kv Idempotency-Key length %d out of range 16..255: %q", len(kvReq.idem), kvReq.idem)
	}
	var kvBody struct {
		Value map[string]any `json:"value"`
	}
	if err := json.Unmarshal([]byte(kvReq.body), &kvBody); err != nil {
		t.Fatalf("kv body not JSON: %v: %s", err, kvReq.body)
	}
	if kvBody.Value["event_id"] != testEventID || kvBody.Value["order_id"] != testOrderID || kvBody.Value["event_type"] != testEventType {
		t.Fatalf("unexpected kv value: %v", kvBody.Value)
	}

	if recReq.method != http.MethodPost || recReq.path != "/api/ext/v1/data/records/"+NotificationCollection {
		t.Fatalf("records request = %s %s", recReq.method, recReq.path)
	}
	if recReq.auth != "Bearer nsat_test_access_token" || len(recReq.idem) < 16 || len(recReq.idem) > 255 {
		t.Fatalf("records auth/idem invalid: auth=%q idem=%q", recReq.auth, recReq.idem)
	}
	var recBody struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(recReq.body), &recBody); err != nil {
		t.Fatalf("records body not JSON: %v: %s", err, recReq.body)
	}
	if recBody.Data["event_id"] != testEventID || recBody.Data["event_type"] != testEventType || recBody.Data["order_id"] != testOrderID {
		t.Fatalf("unexpected record data: %v", recBody.Data)
	}
	if _, err := time.Parse(time.RFC3339, fmt.Sprint(recBody.Data["sent_at"])); err != nil {
		t.Fatalf("record sent_at is not RFC3339: %v", recBody.Data["sent_at"])
	}

	// KV 写入失败：仍返回 200 并记录 warn，Records 照常写入；内存去重保证重放 409。
	kvFail.Store(true)
	event2, delivery2 := "evt-0190a5b0-0000-7000-8000-000000000002", "dlv-0190a5b0-0000-7000-8000-000000000002"
	body2 := newEnvelope(event2, testEventType, testOrderID)
	req2 := signedRequest(t, testSecret, fixedNow.Unix(), body2, event2, delivery2, testEventType)
	resp2 := served(t, h, req2, http.StatusOK)
	if resp2["kv_persisted"] != false || resp2["record_persisted"] != true {
		t.Fatalf("kv failure must degrade gracefully: %v", resp2)
	}
	if !strings.Contains(logBuf.String(), `"msg":"kv_write_failed"`) {
		t.Fatalf("expected kv_write_failed warn log, got: %s", logBuf.String())
	}
	rec := serve(h, signedRequest(t, testSecret, fixedNow.Unix(), body2, event2, delivery2, testEventType))
	if rec.Code != http.StatusConflict {
		t.Fatalf("replay after degraded persistence status = %d, want 409", rec.Code)
	}
}

// UC：未配置平台数据 API 时启动记录 warn，处理仍成功（仅内存去重）。
func TestWebhookKVNotConfiguredDegradesGracefully(t *testing.T) {
	var logBuf syncBuffer
	h := NewHandler(Config{WebhookSecret: testSecret, Now: func() time.Time { return fixedNow }, Logger: jsonLogger(&logBuf)})
	if !strings.Contains(logBuf.String(), `"msg":"kv_persistence_disabled"`) {
		t.Fatalf("expected kv_persistence_disabled warn at construction, got: %s", logBuf.String())
	}
	body := newEnvelope(testEventID, testEventType, testOrderID)
	resp := served(t, h, signedRequest(t, testSecret, fixedNow.Unix(), body, testEventID, testDeliveryID, testEventType), http.StatusOK)
	if resp["kv_persisted"] != false || resp["record_persisted"] != false {
		t.Fatalf("unconfigured storage must report persisted=false: %v", resp)
	}
	rec := serve(h, signedRequest(t, testSecret, fixedNow.Unix(), body, testEventID, testDeliveryID, testEventType))
	if rec.Code != http.StatusConflict {
		t.Fatalf("replay with in-memory dedupe status = %d, want 409", rec.Code)
	}
}

// UC：签名合法但载荷非法 / envelope 与头不一致 → 400。
func TestWebhookInvalidPayloadRejected(t *testing.T) {
	h := NewHandler(Config{WebhookSecret: testSecret, Now: func() time.Time { return fixedNow }, Logger: jsonLogger(io.Discard)})

	notJSON := []byte("not-json")
	rec := serve(h, signedRequest(t, testSecret, fixedNow.Unix(), notJSON, testEventID, testDeliveryID, testEventType))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("non-JSON payload status = %d, want 400", rec.Code)
	}

	arrayBody := []byte(`[1,2,3]`)
	rec = serve(h, signedRequest(t, testSecret, fixedNow.Unix(), arrayBody, testEventID, testDeliveryID, testEventType))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("array payload status = %d, want 400", rec.Code)
	}

	body := newEnvelope("evt-other", testEventType, testOrderID)
	rec = serve(h, signedRequest(t, testSecret, fixedNow.Unix(), body, testEventID, testDeliveryID, testEventType))
	if rec.Code != http.StatusBadRequest || decodeMap(t, rec)["error"] != "event_id_mismatch" {
		t.Fatalf("event id mismatch status = %d body=%s, want 400 event_id_mismatch", rec.Code, rec.Body.String())
	}

	body = newEnvelope(testEventID, "order.created", testOrderID)
	rec = serve(h, signedRequest(t, testSecret, fixedNow.Unix(), body, testEventID, testDeliveryID, testEventType))
	if rec.Code != http.StatusBadRequest || decodeMap(t, rec)["error"] != "event_type_mismatch" {
		t.Fatalf("event type mismatch status = %d body=%s, want 400 event_type_mismatch", rec.Code, rec.Body.String())
	}

	if len(h.Sent()) != 0 {
		t.Fatalf("invalid payloads must not notify")
	}
}

// UC：WebhookSecretFunc 支持 secret 轮换（启用/重新启用后读取新 secret）。
func TestWebhookSecretRotationFunc(t *testing.T) {
	var mu sync.Mutex
	secret := testSecret
	const rotated = "whsec_ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	h := NewHandler(Config{
		WebhookSecretFunc: func() string {
			mu.Lock()
			defer mu.Unlock()
			return secret
		},
		Now:    func() time.Time { return fixedNow },
		Logger: jsonLogger(io.Discard),
	})
	body1 := newEnvelope("evt-rot-1", testEventType, testOrderID)
	served(t, h, signedRequest(t, testSecret, fixedNow.Unix(), body1, "evt-rot-1", "dlv-rot-1", testEventType), http.StatusOK)

	mu.Lock()
	secret = rotated
	mu.Unlock()

	body2 := newEnvelope("evt-rot-2", testEventType, testOrderID)
	served(t, h, signedRequest(t, rotated, fixedNow.Unix(), body2, "evt-rot-2", "dlv-rot-2", testEventType), http.StatusOK)

	body3 := newEnvelope("evt-rot-3", testEventType, testOrderID)
	rec := serve(h, signedRequest(t, testSecret, fixedNow.Unix(), body3, "evt-rot-3", "dlv-rot-3", testEventType))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("old secret after rotation status = %d, want 401", rec.Code)
	}
	if len(h.Sent()) != 2 {
		t.Fatalf("Sent() len = %d, want 2", len(h.Sent()))
	}
}

// UC：并发安全——并发不同事件全部 200；并发重复事件恰好 1 个 200、其余 409。
func TestWebhookConcurrentSafety(t *testing.T) {
	h := NewHandler(Config{WebhookSecret: testSecret, Now: func() time.Time { return fixedNow }, Logger: jsonLogger(io.Discard)})

	const distinct = 24
	codes := make([]int, distinct)
	var wg sync.WaitGroup
	for i := 0; i < distinct; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			eventID := fmt.Sprintf("evt-conc-%03d", i)
			deliveryID := fmt.Sprintf("dlv-conc-%03d", i)
			body := newEnvelope(eventID, testEventType, testOrderID)
			req := signedRequest(t, testSecret, fixedNow.Unix(), body, eventID, deliveryID, testEventType)
			codes[i] = serve(h, req).Code
		}(i)
	}
	wg.Wait()
	for i, code := range codes {
		if code != http.StatusOK {
			t.Fatalf("distinct concurrent request %d status = %d, want 200", i, code)
		}
	}
	if got := len(h.Sent()); got != distinct {
		t.Fatalf("Sent() len = %d, want %d", got, distinct)
	}

	const dupGoroutines = 16
	dupCodes := make([]int, dupGoroutines)
	body := newEnvelope("evt-dup-concurrent", testEventType, testOrderID)
	for i := 0; i < dupGoroutines; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			req := signedRequest(t, testSecret, fixedNow.Unix(), body, "evt-dup-concurrent", "dlv-dup-concurrent", testEventType)
			dupCodes[i] = serve(h, req).Code
		}(i)
	}
	wg.Wait()
	ok, conflict := 0, 0
	for _, code := range dupCodes {
		switch code {
		case http.StatusOK:
			ok++
		case http.StatusConflict:
			conflict++
		default:
			t.Fatalf("unexpected concurrent duplicate status %d", code)
		}
	}
	if ok != 1 || conflict != dupGoroutines-1 {
		t.Fatalf("concurrent duplicates: ok=%d conflict=%d, want 1/%d", ok, conflict, dupGoroutines-1)
	}
	if got := len(h.Sent()); got != distinct+1 {
		t.Fatalf("Sent() len = %d, want %d", got, distinct+1)
	}
}
