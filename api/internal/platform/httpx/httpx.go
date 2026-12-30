// Package httpx 提供 HTTP 中间件、JSON 响应与统一错误输出。
package httpx

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"go.opentelemetry.io/otel/trace"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
)

type ctxKey int

const (
	ctxRequestID ctxKey = iota
	ctxClientIP
)

// RequestIDFrom 读取当前请求 ID。
func RequestIDFrom(ctx context.Context) string {
	if v, ok := ctx.Value(ctxRequestID).(string); ok {
		return v
	}
	return ""
}

// ClientIPFrom 读取客户端 IP。
func ClientIPFrom(ctx context.Context) string {
	if v, ok := ctx.Value(ctxClientIP).(string); ok {
		return v
	}
	return ""
}

// RequestID 中间件：读取或生成 X-Request-Id 并回传；写入 tenant 上下文（首期默认租户）。
func RequestID(defaultTenantID string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rid := strings.TrimSpace(r.Header.Get("X-Request-Id"))
			if !ids.Valid(rid) {
				rid = ids.New()
			} else {
				rid = strings.ToLower(rid)
			}
			w.Header().Set("X-Request-Id", rid)
			ctx := context.WithValue(r.Context(), ctxRequestID, rid)
			ctx = tenant.WithTenant(ctx, defaultTenantID)
			ctx = context.WithValue(ctx, ctxClientIP, clientIP(r))
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		if ip := strings.TrimSpace(parts[0]); ip != "" {
			return ip
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// Recover 中间件：捕获 panic 返回 INTERNAL_ERROR。
func Recover(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if rec := recover(); rec != nil {
					if logger != nil {
						logger.Error("panic recovered", "panic", rec, "stack", string(debug.Stack()), "request_id", RequestIDFrom(r.Context()))
					}
					WriteError(w, r, errors.New("internal panic"))
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
}

// CORS 中间件：允许配置的前端来源。
func CORS(allowedOrigins []string) func(http.Handler) http.Handler {
	allow := map[string]bool{}
	for _, o := range allowedOrigins {
		allow[o] = true
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin := r.Header.Get("Origin")
			if origin != "" && (allow[origin] || allow["*"]) {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Vary", "Origin")
				w.Header().Set("Access-Control-Allow-Credentials", "true")
				w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Idempotency-Key, X-Cart-Token, X-Request-Id")
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
				w.Header().Set("Access-Control-Expose-Headers", "X-Request-Id, Idempotency-Replayed")
			}
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// AccessLog 中间件：结构化访问日志。
func AccessLog(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			sw := &statusWriter{ResponseWriter: w, status: 200}
			next.ServeHTTP(sw, r)
			if logger != nil {
				args := []any{
					"method", r.Method, "path", r.URL.Path, "status", sw.status,
					"duration_ms", time.Since(start).Milliseconds(), "request_id", RequestIDFrom(r.Context()),
				}
				if sc := trace.SpanFromContext(r.Context()).SpanContext(); sc.IsValid() {
					args = append(args, "trace_id", sc.TraceID().String(), "span_id", sc.SpanID().String())
				}
				logger.Info("http_request", args...)
			}
		})
	}
}

type statusWriter struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (s *statusWriter) WriteHeader(code int) {
	if !s.wrote {
		s.status = code
		s.wrote = true
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	s.wrote = true
	return s.ResponseWriter.Write(b)
}

// WriteJSON 输出 JSON 响应。
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if v == nil {
		return
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

// ErrorBody 错误响应结构。
type ErrorBody struct {
	Code      string          `json:"code"`
	Message   string          `json:"message"`
	RequestID string          `json:"request_id"`
	Details   []apperr.Detail `json:"details,omitempty"`
}

// WriteError 将错误映射为统一错误响应。
func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	rid := RequestIDFrom(r.Context())
	var ae *apperr.Error
	if errors.As(err, &ae) {
		body := ErrorBody{Code: ae.Code, Message: ae.Message, RequestID: rid, Details: ae.Details}
		WriteJSON(w, ae.Status, body)
		return
	}
	slog.Error("unhandled error", "error", err, "request_id", rid, "path", r.URL.Path)
	WriteJSON(w, http.StatusInternalServerError, ErrorBody{Code: apperr.CodeInternal, Message: "internal server error", RequestID: rid})
}

// WriteErrorCode 直接按错误码输出。
func WriteErrorCode(w http.ResponseWriter, r *http.Request, err *apperr.Error) {
	WriteError(w, r, err)
}

// DecodeJSON 解析请求体（限制 1MiB，拒绝未知字段的宽松模式关闭由调用方决定）。
func DecodeJSON(r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(nil, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(v); err != nil {
		if errors.Is(err, io.EOF) {
			return apperr.Required("body")
		}
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return apperr.New(apperr.CodeOutOfRange, "request body too large")
		}
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			return apperr.InvalidFormat(typeErr.Field, "invalid type")
		}
		return apperr.InvalidFormat("body", "malformed JSON")
	}
	return nil
}

// URLParam 返回路径参数（小写 UUID 归一化）。
func URLParam(r *http.Request, name string) string {
	return chi.URLParam(r, name)
}

// UUIDParam 读取路径中的 UUID 参数。
func UUIDParam(r *http.Request, name string) (string, error) {
	v := ids.Normalize(chi.URLParam(r, name))
	if v == "" {
		return "", apperr.InvalidFormat(name, "must be a UUID")
	}
	return v, nil
}

// QueryInt 读取整数查询参数。
func QueryInt(r *http.Request, name string, def int) int {
	v := strings.TrimSpace(r.URL.Query().Get(name))
	if v == "" {
		return def
	}
	n := 0
	neg := false
	for i, c := range v {
		if i == 0 && c == '-' {
			neg = true
			continue
		}
		if c < '0' || c > '9' {
			return def
		}
		n = n*10 + int(c-'0')
		if n > 1_000_000 {
			return def
		}
	}
	if neg {
		return def
	}
	return n
}

// ToUUID 将 UUID 文本转换为生成契约使用的 UUID 类型（非法输入返回零值）。
func ToUUID(s string) openapi_types.UUID {
	u, err := uuid.Parse(s)
	if err != nil {
		return openapi_types.UUID{}
	}
	return openapi_types.UUID(u)
}
