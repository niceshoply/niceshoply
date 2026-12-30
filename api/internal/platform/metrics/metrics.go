// Package metrics 提供最小 Prometheus 文本格式指标端点（/metrics）与 HTTP 计数中间件（TASK-M1-09）。
// 复杂指标归 OpenTelemetry MeterProvider；此端点保证无 OTLP 后端时也可被 Prometheus 抓取。
package metrics

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"time"
)

// Metrics 进程内计数器。
type Metrics struct {
	requests atomic.Int64
	errors   atomic.Int64
	inFlight atomic.Int64
	started  time.Time
}

// New 创建指标收集器。
func New() *Metrics { return &Metrics{started: time.Now()} }

// Middleware 统计请求总数、5xx 错误数与并发请求数。
func (m *Metrics) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.requests.Add(1)
		m.inFlight.Add(1)
		defer m.inFlight.Add(-1)
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)
		if sw.status >= 500 {
			m.errors.Add(1)
		}
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// Handler 输出 Prometheus 文本格式指标。
func (m *Metrics) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = fmt.Fprintf(w, "# HELP niceshoply_http_requests_total Total HTTP requests received.\n# TYPE niceshoply_http_requests_total counter\nniceshoply_http_requests_total %d\n", m.requests.Load())
		_, _ = fmt.Fprintf(w, "# HELP niceshoply_http_errors_total Total HTTP responses with status >= 500.\n# TYPE niceshoply_http_errors_total counter\nniceshoply_http_errors_total %d\n", m.errors.Load())
		_, _ = fmt.Fprintf(w, "# HELP niceshoply_http_in_flight Current in-flight HTTP requests.\n# TYPE niceshoply_http_in_flight gauge\nniceshoply_http_in_flight %d\n", m.inFlight.Load())
		_, _ = fmt.Fprintf(w, "# HELP niceshoply_process_uptime_seconds Process uptime in seconds.\n# TYPE niceshoply_process_uptime_seconds gauge\nniceshoply_process_uptime_seconds %.0f\n", time.Since(m.started).Seconds())
	})
}
