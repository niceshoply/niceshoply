// Package handler 实现示例 Remote App 扩展「remote-notify」的 HTTP 处理器：
//   - GET  /healthz                健康检查
//   - POST /webhooks/order-paid    接收平台签名的 order.paid Webhook
//
// 该包只依赖 Go 标准库：Webhook 验签、重放去重、可选下游转发以及扩展数据 API（KV / Records）
// 调用全部按 NiceShoply 公开协议直接实现，可作为第三方 Remote App 的最小可运行参考实现。
package handler

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// HeaderEventID 平台 Webhook 事件 ID 头。
	HeaderEventID = "X-NiceShoply-Event-Id"
	// HeaderDeliveryID 平台 Webhook 投递 ID 头。
	HeaderDeliveryID = "X-NiceShoply-Delivery-Id"
	// HeaderTimestamp 平台 Webhook 签名时间戳头（Unix 秒）。
	HeaderTimestamp = "X-NiceShoply-Timestamp"
	// HeaderSignature 平台 Webhook 签名头（v1=<hex>）。
	HeaderSignature = "X-NiceShoply-Signature"
	// HeaderEventType 平台 Webhook 事件类型头。
	HeaderEventType = "X-NiceShoply-Event-Type"

	// SignatureVersion 当前平台签名版本前缀。
	SignatureVersion = "v1="
	// MaxSkewSeconds 防重放时间窗口（±300 秒，与平台签名规范一致）。
	MaxSkewSeconds = 300

	// HealthPath 健康检查路径。
	HealthPath = "/healthz"
	// WebhookPath order.paid 投递路径（与 plugin.json webhooks[0].path 一致）。
	WebhookPath = "/webhooks/order-paid"

	// NotificationCollection 通知日志 Records 集合（与 plugin.json data.records[0].collection 一致）。
	NotificationCollection = "notification_log"
	// ProcessedKeyPrefix 已处理事件在扩展 KV 中的键前缀。
	ProcessedKeyPrefix = "processed:"

	defaultMaxBodyBytes = 1 << 20
	defaultHTTPTimeout  = 5 * time.Second
)

// ProcessedKVKey 返回记录已处理事件 ID 的扩展 KV 键：processed:<eventID>。
// 平台 KV key 字符集为 [A-Za-z0-9_.:-]，不允许 "/"，因此使用冒号前缀而非路径分隔符。
func ProcessedKVKey(eventID string) string { return ProcessedKeyPrefix + eventID }

// Config 是 remote-notify 处理器的配置。
type Config struct {
	// WebhookSecret 平台下发的 Webhook 签名密钥（whsec_ 前缀）。与 WebhookSecretFunc 二选一；函数优先，
	// 用于启用/重新启用导致 secret 轮换时动态读取。
	WebhookSecret string
	// WebhookSecretFunc 动态返回 Webhook 签名密钥（优先于 WebhookSecret）。
	WebhookSecretFunc func() string

	// PlatformAPIBase 平台 API 根地址（如 http://127.0.0.1:8080）；配置后默认 KV / Records 端点由它派生。
	PlatformAPIBase string
	// KVBase 可选覆盖 KV 数据 API 根地址（默认 PlatformAPIBase + "/api/ext/v1/data/kv"）。
	KVBase string
	// RecordsBase 可选覆盖 Records 数据 API 根地址（默认 PlatformAPIBase + "/api/ext/v1/data/records"）。
	RecordsBase string

	// AccessToken 扩展 OAuth access token（nsat_ 前缀）；AccessTokenFunc 优先（用于令牌轮换/刷新）。
	AccessToken string
	// AccessTokenFunc 动态返回扩展 access token（优先于 AccessToken）。
	AccessTokenFunc func() string

	// NotifyURL 可选：收到通知后转发到的下游地址（POST JSON）。
	NotifyURL string

	// Logger 结构化日志；默认 slog.Default()。
	Logger *slog.Logger
	// HTTPClient 调用 NotifyURL / 平台数据 API 的客户端；默认 5s 超时。
	HTTPClient *http.Client
	// Now 时钟注入（单测用）；默认 time.Now。
	Now func() time.Time
	// MaxBodyBytes 请求体上限；默认 1 MiB。
	MaxBodyBytes int64
}

// SentRecord 是一次成功通知的结构化记录（同时写入日志、KV 与 Records）。
type SentRecord struct {
	EventID    string    `json:"event_id"`
	EventType  string    `json:"event_type"`
	OrderID    string    `json:"order_id"`
	DeliveryID string    `json:"delivery_id,omitempty"`
	SentAt     time.Time `json:"sent_at"`
}

// Handler 是并发安全的 remote-notify HTTP 处理器。
type Handler struct {
	cfg        Config
	log        *slog.Logger
	now        func() time.Time
	client     *http.Client
	secretFn   func() string
	tokenFn    func() string
	kvBase     string
	recordBase string
	maxBody    int64
	mux        *http.ServeMux

	mu         sync.Mutex
	events     map[string]bool // 已受理（处理中或已完成）的事件 ID
	deliveries map[string]bool // 已受理（处理中或已完成）的投递 ID
	sent       []SentRecord
	duplicates int
}

// New 创建 remote-notify 处理器（返回 http.Handler）。
func New(cfg Config) http.Handler { return NewHandler(cfg) }

// NewHandler 创建 remote-notify 处理器并返回具体类型（集成测试 / 嵌入式使用可读取观测数据）。
func NewHandler(cfg Config) *Handler {
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: defaultHTTPTimeout}
	}
	maxBody := cfg.MaxBodyBytes
	if maxBody <= 0 {
		maxBody = defaultMaxBodyBytes
	}
	base := strings.TrimRight(cfg.PlatformAPIBase, "/")
	kvBase := strings.TrimRight(cfg.KVBase, "/")
	if kvBase == "" && base != "" {
		kvBase = base + "/api/ext/v1/data/kv"
	}
	recordBase := strings.TrimRight(cfg.RecordsBase, "/")
	if recordBase == "" && base != "" {
		recordBase = base + "/api/ext/v1/data/records"
	}
	secretFn := func() string { return cfg.WebhookSecret }
	if cfg.WebhookSecretFunc != nil {
		secretFn = cfg.WebhookSecretFunc
	}
	tokenFn := func() string { return cfg.AccessToken }
	if cfg.AccessTokenFunc != nil {
		tokenFn = cfg.AccessTokenFunc
	}

	h := &Handler{
		cfg:        cfg,
		log:        log,
		now:        now,
		client:     client,
		secretFn:   secretFn,
		tokenFn:    tokenFn,
		kvBase:     kvBase,
		recordBase: recordBase,
		maxBody:    maxBody,
		events:     make(map[string]bool),
		deliveries: make(map[string]bool),
	}
	h.mux = http.NewServeMux()
	h.mux.HandleFunc(HealthPath, h.handleHealthz)
	h.mux.HandleFunc(WebhookPath, h.handleOrderPaid)
	if kvBase == "" || cfg.AccessToken == "" && cfg.AccessTokenFunc == nil {
		log.Warn("kv_persistence_disabled",
			"reason", "platform_api_base or extension access token not configured; falling back to in-memory dedupe only")
	}
	return h
}

// ServeHTTP 实现 http.Handler，并兜底 recover 保证任何内部错误不会 panic 崩溃进程。
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if rec := recover(); rec != nil {
			h.log.Error("panic_recovered", "panic", fmt.Sprint(rec))
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error", "message": "unexpected server error"})
		}
	}()
	h.mux.ServeHTTP(w, r)
}

// Sent 返回已成功通知的记录副本（按受理顺序）。
func (h *Handler) Sent() []SentRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]SentRecord, len(h.sent))
	copy(out, h.sent)
	return out
}

// DuplicateCount 返回因重复（同 event id 或同 delivery id）被 409 拒绝的请求数。
func (h *Handler) DuplicateCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.duplicates
}

func (h *Handler) handleHealthz(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed", "message": "GET required"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (h *Handler) handleOrderPaid(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed", "message": "POST required"})
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, h.maxBody))
	if err != nil {
		var maxErr *http.MaxBytesError
		if ok := asMaxBytesError(err, &maxErr); ok {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "payload_too_large", "message": "request body exceeds limit"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_body", "message": "failed to read request body"})
		return
	}

	eventID := strings.TrimSpace(r.Header.Get(HeaderEventID))
	deliveryID := strings.TrimSpace(r.Header.Get(HeaderDeliveryID))
	tsRaw := strings.TrimSpace(r.Header.Get(HeaderTimestamp))
	sigRaw := strings.TrimSpace(r.Header.Get(HeaderSignature))
	eventType := strings.TrimSpace(r.Header.Get(HeaderEventType))

	missing := make([]string, 0, 5)
	if eventID == "" {
		missing = append(missing, HeaderEventID)
	}
	if deliveryID == "" {
		missing = append(missing, HeaderDeliveryID)
	}
	if tsRaw == "" {
		missing = append(missing, HeaderTimestamp)
	}
	if sigRaw == "" {
		missing = append(missing, HeaderSignature)
	}
	if eventType == "" {
		missing = append(missing, HeaderEventType)
	}
	if len(missing) > 0 {
		h.log.Warn("webhook_missing_headers", "missing", missing)
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"error":   "missing_headers",
			"message": "missing required webhook headers: " + strings.Join(missing, ", "),
		})
		return
	}

	ts, err := strconv.ParseInt(tsRaw, 10, 64)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_timestamp", "message": "timestamp header must be an integer unix seconds value"})
		return
	}
	now := h.now()
	secret := h.secretFn()
	if secret == "" {
		h.log.Warn("webhook_secret_not_configured", "event_id", eventID)
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "secret_not_configured", "message": "webhook signing secret is not configured"})
		return
	}
	if !verifySignature(secret, ts, body, sigRaw, now) {
		h.log.Warn("webhook_signature_rejected", "event_id", eventID, "delivery_id", deliveryID)
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_signature", "message": "webhook signature or timestamp is invalid"})
		return
	}

	var env struct {
		ID   string         `json:"id"`
		Type string         `json:"type"`
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_payload", "message": "request body must be a JSON event envelope object"})
		return
	}
	if env.ID != "" && env.ID != eventID {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "event_id_mismatch", "message": "body envelope id does not match X-NiceShoply-Event-Id"})
		return
	}
	if env.Type != "" && env.Type != eventType {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "event_type_mismatch", "message": "body envelope type does not match X-NiceShoply-Event-Type"})
		return
	}

	orderID := ""
	if env.Data != nil {
		if v, ok := env.Data["order_id"].(string); ok {
			orderID = v
		} else if v, ok := env.Data["orderId"].(string); ok {
			orderID = v
		}
	}

	// 去重预占：同 event id 或同 delivery id 在「处理中 / 已受理」时一律 409。
	if !h.reserve(eventID, deliveryID) {
		h.mu.Lock()
		h.duplicates++
		h.mu.Unlock()
		h.log.Warn("webhook_duplicate_rejected", "event_id", eventID, "delivery_id", deliveryID)
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":   "duplicate_delivery",
			"message": "event or delivery has already been processed",
		})
		return
	}
	committed := false
	defer func() {
		// 处理失败（如下游转发失败）时释放预占，允许平台重试再次受理。
		if !committed {
			h.release(eventID, deliveryID)
		}
	}()

	rec := SentRecord{
		EventID:    eventID,
		EventType:  eventType,
		OrderID:    orderID,
		DeliveryID: deliveryID,
		SentAt:     now.UTC().Truncate(time.Second),
	}

	// 可选：转发到下游通知接收器。失败返回 502，让平台按重试策略重投。
	if h.cfg.NotifyURL != "" {
		if err := h.forward(r.Context(), rec, body); err != nil {
			h.log.Error("notification_forward_failed", "event_id", eventID, "delivery_id", deliveryID, "error", err.Error())
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": "notify_failed", "message": "failed to forward notification to downstream"})
			return
		}
	}

	// 可选持久化：KV 记录已处理事件、Records 写通知日志；失败降级为内存去重（记录 warn），不影响 200。
	kvPersisted := h.persistKV(r.Context(), rec)
	recordPersisted := h.persistRecord(r.Context(), rec)

	h.mu.Lock()
	h.sent = append(h.sent, rec)
	h.mu.Unlock()
	committed = true

	// 结构化日志：notification_sent（JSON 字段 event id / type / order id；main.go 使用 slog.JSONHandler）。
	h.log.Info("notification_sent",
		"event_id", rec.EventID,
		"event_type", rec.EventType,
		"order_id", rec.OrderID,
		"delivery_id", rec.DeliveryID,
		"sent_at", rec.SentAt.Format(time.RFC3339),
		"kv_persisted", kvPersisted,
		"record_persisted", recordPersisted,
	)

	writeJSON(w, http.StatusOK, map[string]any{
		"status":           "ok",
		"notification":     "notification_sent",
		"event_id":         rec.EventID,
		"event_type":       rec.EventType,
		"order_id":         rec.OrderID,
		"delivery_id":      rec.DeliveryID,
		"sent_at":          rec.SentAt.Format(time.RFC3339),
		"kv_persisted":     kvPersisted,
		"record_persisted": recordPersisted,
	})
}

func asMaxBytesError(err error, target **http.MaxBytesError) bool {
	for err != nil {
		if mbe, ok := err.(*http.MaxBytesError); ok {
			*target = mbe
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// verifySignature 校验平台 Webhook 签名：v1=<hex(HMAC-SHA256(secret, "{ts}." + body))>。
// 常数时间比较（hmac.Equal）；支持逗号分隔的多签名（密钥轮换）；时间戳必须在 ±300 秒窗口内。
func verifySignature(secret string, ts int64, body []byte, signatureHeader string, now time.Time) bool {
	if secret == "" {
		return false
	}
	skew := now.Unix() - ts
	if skew < 0 {
		skew = -skew
	}
	if skew > MaxSkewSeconds {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(ts, 10)))
	mac.Write([]byte("."))
	mac.Write(body)
	expected := SignatureVersion + hex.EncodeToString(mac.Sum(nil))
	for _, part := range strings.Split(signatureHeader, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if hmac.Equal([]byte(expected), []byte(part)) {
			return true
		}
	}
	return false
}

func (h *Handler) reserve(eventID, deliveryID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.events[eventID] || h.deliveries[deliveryID] {
		return false
	}
	h.events[eventID] = true
	h.deliveries[deliveryID] = true
	return true
}

func (h *Handler) release(eventID, deliveryID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.events, eventID)
	delete(h.deliveries, deliveryID)
}

// forward 把通知转发到 NotifyURL（POST JSON）。非 2xx 或网络错误返回错误。
func (h *Handler) forward(ctx context.Context, rec SentRecord, rawBody []byte) error {
	payload, err := json.Marshal(map[string]any{
		"notification": "notification_sent",
		"event_id":     rec.EventID,
		"event_type":   rec.EventType,
		"order_id":     rec.OrderID,
		"delivery_id":  rec.DeliveryID,
		"sent_at":      rec.SentAt.Format(time.RFC3339),
		"event":        json.RawMessage(rawBody),
	})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, defaultHTTPTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.cfg.NotifyURL, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("notify downstream returned http %d", resp.StatusCode)
	}
	return nil
}

// storageConfigured 返回是否配置了平台数据 API（KV / Records）与扩展 access token。
func (h *Handler) storageConfigured() (token, kvBase, recordBase string) {
	token = strings.TrimSpace(h.tokenFn())
	return token, h.kvBase, h.recordBase
}

// persistKV 调用扩展数据 API 写入 processed:<eventID>；未配置或失败时记录 warn 并返回 false。
func (h *Handler) persistKV(ctx context.Context, rec SentRecord) bool {
	token, kvBase, _ := h.storageConfigured()
	if token == "" || kvBase == "" {
		return false
	}
	key := ProcessedKVKey(rec.EventID)
	value, err := json.Marshal(map[string]any{
		"event_id":    rec.EventID,
		"event_type":  rec.EventType,
		"order_id":    rec.OrderID,
		"delivery_id": rec.DeliveryID,
		"sent_at":     rec.SentAt.Format(time.RFC3339),
	})
	if err != nil {
		h.log.Warn("kv_write_failed", "event_id", rec.EventID, "error", err.Error())
		return false
	}
	// 直接拼接 {"value":<value>} 以保证 value 是 JSON 对象而非字符串。
	body := append([]byte(`{"value":`), value...)
	body = append(body, '}')
	if err := h.doDataAPI(ctx, http.MethodPut, kvBase+"/"+url.PathEscape(key), token, "remote-notify-kv-"+rec.EventID, body); err != nil {
		h.log.Warn("kv_write_failed", "event_id", rec.EventID, "key", key, "error", err.Error())
		return false
	}
	return true
}

// persistRecord 调用扩展数据 API 向 notification_log 集合写入通知日志；失败时记录 warn 并返回 false。
func (h *Handler) persistRecord(ctx context.Context, rec SentRecord) bool {
	token, _, recordBase := h.storageConfigured()
	if token == "" || recordBase == "" {
		return false
	}
	data, err := json.Marshal(map[string]any{
		"event_id":   rec.EventID,
		"event_type": rec.EventType,
		"order_id":   rec.OrderID,
		"sent_at":    rec.SentAt.Format(time.RFC3339),
	})
	if err != nil {
		h.log.Warn("record_write_failed", "event_id", rec.EventID, "error", err.Error())
		return false
	}
	body := append([]byte(`{"data":`), data...)
	body = append(body, '}')
	if err := h.doDataAPI(ctx, http.MethodPost, recordBase+"/"+NotificationCollection, token, "remote-notify-rec-"+rec.EventID, body); err != nil {
		h.log.Warn("record_write_failed", "event_id", rec.EventID, "error", err.Error())
		return false
	}
	return true
}

func (h *Handler) doDataAPI(ctx context.Context, method, endpoint, token, idemKey string, body []byte) error {
	ctx, cancel := context.WithTimeout(ctx, defaultHTTPTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Idempotency-Key", idemKey)
	resp, err := h.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("platform data api %s %s returned http %d: %s", method, endpoint, resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
