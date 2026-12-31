// Package server 实现示例 Sidecar 扩展「sidecar-fee」的 Sidecar RPC v1 HTTP 服务端。
//
// 该包只依赖 Go 标准库，可直接作为第三方 sidecar 进程的最小参考实现：
//   - POST /sidecar.v1.SidecarExtension/Health        健康探测（Bearer 校验）
//   - POST /sidecar.v1.SidecarExtension/InvokeHook    同步 Hook 调用（Bearer + 请求体 token 校验）
//   - POST /sidecar.v1.SidecarExtension/DeliverEvent  事件投递（Bearer + 请求体 token 校验）
//   - POST /sidecar.v1.SidecarExtension/Shutdown      优雅退出（Bearer 校验）
//   - GET  /healthz                                   Manifest healthcheck 路径（仅诊断用）
package server

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	// Version 是 Health 响应中的版本字符串。
	Version = "example-sidecar-fee/1.0.0"
	// RPCPathPrefix 是 Sidecar RPC v1 的路径前缀。
	RPCPathPrefix = "/sidecar.v1.SidecarExtension/"
	// HealthzPath 是 Manifest runtime.healthcheck 声明的诊断路径。
	HealthzPath = "/healthz"

	// MethodHealth Sidecar RPC v1 方法名。
	MethodHealth = "Health"
	// MethodInvokeHook Sidecar RPC v1 方法名。
	MethodInvokeHook = "InvokeHook"
	// MethodDeliverEvent Sidecar RPC v1 方法名。
	MethodDeliverEvent = "DeliverEvent"
	// MethodShutdown Sidecar RPC v1 方法名。
	MethodShutdown = "Shutdown"

	// HookCheckoutFee 示例实现的唯一 Hook。
	HookCheckoutFee = "checkout.fee"
	// FeeCode 费用条目 code。
	FeeCode = "example-sidecar-fee"
	// FeeLabel 费用条目 label。
	FeeLabel = "Small order fee"
	// SmallOrderThresholdMinor 小额订单阈值（最小货币单位，5000 = 50.00）。
	SmallOrderThresholdMinor int64 = 5000
	// SmallOrderFeeMinor 小额订单附加费（最小货币单位，200 = 2.00）。
	SmallOrderFeeMinor int64 = 200

	// FaultHang 故障注入：InvokeHook 睡眠 HangDelay（默认 5s），用于触发 Supervisor 超时。
	FaultHang = "hang"
	// FaultCrashOnInvoke 故障注入：首次 InvokeHook 直接 os.Exit(2)。
	FaultCrashOnInvoke = "crash-on-invoke"
	// FaultCrashOnStart 故障注入：进程启动后立刻 os.Exit(3)（由 main 处理）。
	FaultCrashOnStart = "crash-on-start"
	// FaultBadToken 故障注入：接受任意令牌（用于令牌注入测试）。
	FaultBadToken = "bad-token"

	defaultHangDelay     = 5 * time.Second
	defaultShutdownDelay = 50 * time.Millisecond
	maxBodyBytes         = 1 << 20
	minDeadlineMs        = 1
	maxDeadlineMs        = 2000
)

// Config 是示例 sidecar 服务端的配置。
type Config struct {
	// Token 会话令牌（env SIDECAR_TOKEN）；除 Fault=bad-token 外所有 RPC 都必须携带匹配令牌。
	Token string
	// Fault 故障注入开关（env EXAMPLE_FAULT）：""（正常）/ hang / crash-on-invoke / bad-token。
	Fault string
	// HangDelay hang 故障时的睡眠时长，默认 5s（单测可缩短）。
	HangDelay time.Duration
	// ShutdownDelay Shutdown 响应后延迟退出的时长，默认 50ms。
	ShutdownDelay time.Duration
	// Exit 退出函数，默认 os.Exit（单测注入记录函数以避免真的退出）。
	Exit func(code int)
	// Logger 结构化日志；默认 slog.Default()。
	Logger *slog.Logger
	// Now 时钟注入；默认 time.Now。
	Now func() time.Time
}

// Server 是并发安全的 Sidecar RPC v1 处理器。
type Server struct {
	cfg           Config
	log           *slog.Logger
	now           func() time.Time
	hangDelay     time.Duration
	shutdownDelay time.Duration
	exit          func(int)
	mux           *http.ServeMux
	crashOnce     sync.Once
}

// NewHandler 创建示例 sidecar 的 HTTP 处理器（http.Handler）。
func NewHandler(cfg Config) http.Handler { return NewServer(cfg) }

// NewServer 创建示例 sidecar 的处理器并返回具体类型。
func NewServer(cfg Config) *Server {
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	hangDelay := cfg.HangDelay
	if hangDelay <= 0 {
		hangDelay = defaultHangDelay
	}
	shutdownDelay := cfg.ShutdownDelay
	if shutdownDelay <= 0 {
		shutdownDelay = defaultShutdownDelay
	}
	exit := cfg.Exit
	if exit == nil {
		exit = os.Exit
	}
	s := &Server{
		cfg:           cfg,
		log:           log,
		now:           now,
		hangDelay:     hangDelay,
		shutdownDelay: shutdownDelay,
		exit:          exit,
	}
	s.mux = http.NewServeMux()
	s.mux.HandleFunc(HealthzPath, s.handleHealthz)
	s.mux.HandleFunc(RPCPathPrefix, s.handleRPC)
	return s
}

// ServeHTTP 实现 http.Handler，兜底 recover 保证任何内部错误不会 panic 崩溃进程。
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if rec := recover(); rec != nil {
			s.log.Error("sidecar_fee_panic_recovered", "panic", rec)
			writeError(w, http.StatusInternalServerError, "INTERNAL", "unexpected server error")
		}
	}()
	s.mux.ServeHTTP(w, r)
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "INVALID_ARGUMENT", "GET required")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (s *Server) handleRPC(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "INVALID_ARGUMENT", "POST required")
		return
	}
	method := strings.TrimPrefix(r.URL.Path, RPCPathPrefix)
	if method == "" || strings.Contains(method, "/") {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "unknown method: "+method)
		return
	}
	switch method {
	case MethodHealth:
		s.handleHealth(w, r)
	case MethodInvokeHook:
		s.handleInvokeHook(w, r)
	case MethodDeliverEvent:
		s.handleDeliverEvent(w, r)
	case MethodShutdown:
		s.handleShutdown(w, r)
	default:
		writeError(w, http.StatusNotFound, "NOT_FOUND", "unknown method: "+method)
	}
}

// authBearer 校验 Authorization: Bearer <token> 头。
func (s *Server) authBearer(r *http.Request) bool {
	if s.cfg.Fault == FaultBadToken {
		return true
	}
	if s.cfg.Token == "" {
		return false
	}
	const prefix = "Bearer "
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, prefix) {
		return false
	}
	got := strings.TrimSpace(strings.TrimPrefix(auth, prefix))
	return subtle.ConstantTimeCompare([]byte(got), []byte(s.cfg.Token)) == 1
}

// authBodyToken 校验请求体中的 token 字段（InvokeHook / DeliverEvent 额外要求）。
func (s *Server) authBodyToken(bodyToken string) bool {
	if s.cfg.Fault == FaultBadToken {
		return true
	}
	if s.cfg.Token == "" || bodyToken == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(bodyToken), []byte(s.cfg.Token)) == 1
}

func unauthorized(w http.ResponseWriter) {
	writeError(w, http.StatusUnauthorized, "UNAUTHENTICATED", "invalid or missing sidecar token")
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	// Health 请求体为空对象（无 token 字段），仅校验 Bearer。
	if !s.authBearer(r) {
		unauthorized(w)
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 4096))
	writeJSON(w, http.StatusOK, map[string]any{"status": "SERVING", "version": Version})
}

type invokeHookRequest struct {
	Hook         string          `json:"hook"`
	InvocationID string          `json:"invocationId"`
	DeadlineMS   int             `json:"deadlineMs"`
	Token        string          `json:"token"`
	Input        json.RawMessage `json:"input"`
}

type explanation struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type feeEntry struct {
	Code        string `json:"code"`
	Label       string `json:"label"`
	AmountMinor int64  `json:"amountMinor"`
}

type hookOutput struct {
	Fees []feeEntry `json:"fees"`
}

type invokeHookResponse struct {
	Output      hookOutput    `json:"output"`
	Explanation []explanation `json:"explanation"`
}

func (s *Server) handleInvokeHook(w http.ResponseWriter, r *http.Request) {
	if !s.authBearer(r) {
		unauthorized(w)
		return
	}
	var req invokeHookRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "invalid JSON request body")
		return
	}
	if !s.authBodyToken(req.Token) {
		unauthorized(w)
		return
	}

	// 故障注入：首次 InvokeHook 直接退出码 2（Supervisor 应观察到进程崩溃并重启）。
	if s.cfg.Fault == FaultCrashOnInvoke {
		s.log.Error("sidecar_fee_simulated_crash", "exit_code", 2, "hook", req.Hook, "invocation_id", req.InvocationID)
		s.crashOnce.Do(func() { s.exit(2) })
		// 仅当测试注入的 Exit 返回时才会走到这里。
		writeError(w, http.StatusInternalServerError, "INTERNAL", "simulated crash")
		return
	}

	if req.Hook != HookCheckoutFee {
		writeError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "unknown hook: "+req.Hook)
		return
	}
	if req.DeadlineMS < minDeadlineMs || req.DeadlineMS > maxDeadlineMs {
		writeError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "deadlineMs must be within 1..2000")
		return
	}
	var in struct {
		SubtotalMinor *int64 `json:"subtotalMinor"`
	}
	if len(req.Input) == 0 || json.Unmarshal(req.Input, &in) != nil || in.SubtotalMinor == nil {
		writeError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "input.subtotalMinor (integer minor units) is required")
		return
	}
	if *in.SubtotalMinor < 0 {
		writeError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "input.subtotalMinor must be >= 0")
		return
	}

	// 故障注入：hang 睡眠 HangDelay（默认 5s），触发 Supervisor 的超时与 onFailure 降级；
	// 请求上下文取消（Supervisor 已超时放弃）时立即返回，不留下长期挂起的 goroutine。
	if s.cfg.Fault == FaultHang {
		s.log.Warn("sidecar_fee_simulated_hang", "delay_ms", s.hangDelay.Milliseconds(), "hook", req.Hook)
		timer := time.NewTimer(s.hangDelay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-r.Context().Done():
			return
		}
	}

	// deadline 预算内的计算（示例为纯计算，耗时近似为 0；若调用方已取消则直接放弃响应）。
	if err := r.Context().Err(); err != nil {
		s.log.Warn("sidecar_fee_invoke_aborted", "hook", req.Hook, "error", err.Error())
		return
	}

	amount := int64(0)
	explanations := make([]explanation, 0, 1)
	if *in.SubtotalMinor < SmallOrderThresholdMinor {
		amount = SmallOrderFeeMinor
		explanations = append(explanations, explanation{Code: "SMALL_ORDER", Message: "subtotal < 5000 minor units"})
	}
	resp := invokeHookResponse{
		Output:      hookOutput{Fees: []feeEntry{{Code: FeeCode, Label: FeeLabel, AmountMinor: amount}}},
		Explanation: explanations,
	}
	s.log.Info("sidecar_fee_invoked",
		"hook", req.Hook,
		"invocation_id", req.InvocationID,
		"subtotal_minor", *in.SubtotalMinor,
		"amount_minor", amount,
	)
	writeJSON(w, http.StatusOK, resp)
}

type eventEnvelope struct {
	ID          string          `json:"id"`
	Type        string          `json:"type"`
	Source      string          `json:"source"`
	Time        string          `json:"time"`
	Subject     string          `json:"subject"`
	DataVersion int             `json:"data_version"`
	TenantID    string          `json:"tenant_id"`
	Data        json.RawMessage `json:"data"`
}

type deliverEventRequest struct {
	Event      eventEnvelope `json:"event"`
	DeliveryID string        `json:"deliveryId"`
	Token      string        `json:"token"`
}

func (s *Server) handleDeliverEvent(w http.ResponseWriter, r *http.Request) {
	if !s.authBearer(r) {
		unauthorized(w)
		return
	}
	var req deliverEventRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "invalid JSON request body")
		return
	}
	if !s.authBodyToken(req.Token) {
		unauthorized(w)
		return
	}
	if req.DeliveryID == "" || req.Event.ID == "" {
		writeError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "deliveryId and event.id are required")
		return
	}
	s.log.Info("sidecar_fee_event_received",
		"delivery_id", req.DeliveryID,
		"event_id", req.Event.ID,
		"event_type", req.Event.Type,
		"subject", req.Event.Subject,
	)
	writeJSON(w, http.StatusOK, map[string]any{"accepted": true})
}

func (s *Server) handleShutdown(w http.ResponseWriter, r *http.Request) {
	// Shutdown 请求体为空对象（无 token 字段），仅校验 Bearer。
	if !s.authBearer(r) {
		unauthorized(w)
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 4096))
	s.log.Info("sidecar_fee_shutdown_requested")
	writeJSON(w, http.StatusOK, map[string]any{"accepted": true})
	// 响应写出后异步优雅退出，给调用方留出读取响应的时间。
	go func() {
		time.Sleep(s.shutdownDelay)
		s.exit(0)
	}()
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"code": code, "message": message})
}
