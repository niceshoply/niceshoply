package sidecar

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestHelperSidecarProcess is the self-exec helper process used by supervisor tests. It is
// a no-op in normal test runs; when GO_WANT_SIDECAR_HELPER=1 is set it serves a minimal
// Sidecar RPC v1 HTTP JSON endpoint on SIDECAR_ADDR and validates SIDECAR_TOKEN.
func TestHelperSidecarProcess(t *testing.T) {
	if os.Getenv("GO_WANT_SIDECAR_HELPER") != "1" {
		return
	}
	os.Exit(runHelperSidecar())
}

type helperServer struct {
	token       string
	tag         string
	unhealthy   atomic.Bool
	inFlight    atomic.Int64
	maxInFlight atomic.Int64
	invocations atomic.Int64
}

func runHelperSidecar() int {
	if f := os.Getenv("HELPER_PID_FILE"); f != "" {
		_ = os.WriteFile(f, []byte(strconv.Itoa(os.Getpid())), 0o600)
	}
	if os.Getenv("HELPER_EXIT_IMMEDIATELY") == "1" {
		return 3
	}
	addr := os.Getenv("SIDECAR_ADDR")
	token := os.Getenv("SIDECAR_TOKEN")
	if addr == "" || token == "" {
		fmt.Fprintln(os.Stderr, "helper: SIDECAR_ADDR and SIDECAR_TOKEN are required")
		return 2
	}
	if os.Getenv("HELPER_NOISY") == "1" {
		fmt.Fprint(os.Stdout, strings.Repeat("x", 5000)+"NOISE-END\n")
		// Give the exec stdout copier time to drain so the final 4 KiB tail is deterministic
		// (stderr is written last and its tail must survive in the bounded buffer).
		time.Sleep(50 * time.Millisecond)
		fmt.Fprint(os.Stderr, strings.Repeat("y", 5000)+"ERR-END\n")
		time.Sleep(20 * time.Millisecond)
	}

	h := &helperServer{token: token, tag: os.Getenv("HELPER_TAG")}
	if os.Getenv("HELPER_UNHEALTHY") == "1" {
		h.unhealthy.Store(true)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "helper: listen failed:", err)
		return 4
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+rpcPathPrefix+methodHealth, h.handleHealth)
	mux.HandleFunc("POST "+rpcPathPrefix+methodInvokeHook, h.handleInvokeHook)
	mux.HandleFunc("POST "+rpcPathPrefix+methodDeliverEvent, h.handleDeliverEvent)
	mux.HandleFunc("POST "+rpcPathPrefix+methodShutdown, h.handleShutdown)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	_ = srv.Serve(ln)
	return 0
}

func (h *helperServer) authorizeHeader(w http.ResponseWriter, r *http.Request) bool {
	const prefix = "Bearer "
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, prefix) ||
		subtle.ConstantTimeCompare([]byte(strings.TrimPrefix(auth, prefix)), []byte(h.token)) != 1 {
		writeHelperError(w, http.StatusForbidden, "PERMISSION_DENIED", "invalid bearer token")
		return false
	}
	return true
}

func (h *helperServer) authorizeBody(w http.ResponseWriter, r *http.Request, bodyToken string) bool {
	if !h.authorizeHeader(w, r) {
		return false
	}
	if subtle.ConstantTimeCompare([]byte(bodyToken), []byte(h.token)) != 1 {
		writeHelperError(w, http.StatusForbidden, "PERMISSION_DENIED", "invalid request token")
		return false
	}
	return true
}

func writeHelperJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeHelperError(w http.ResponseWriter, status int, code, message string) {
	writeHelperJSON(w, status, ErrorResponse{Code: code, Message: message})
}

func (h *helperServer) handleHealth(w http.ResponseWriter, r *http.Request) {
	if !h.authorizeHeader(w, r) {
		return
	}
	if h.unhealthy.Load() {
		writeHelperError(w, http.StatusServiceUnavailable, "UNAVAILABLE", "helper is unhealthy")
		return
	}
	sum := sha256.Sum256([]byte(h.token))
	version := fmt.Sprintf("helper|%s|%s|%d", hex.EncodeToString(sum[:4]), h.tag, h.invocations.Load())
	writeHelperJSON(w, http.StatusOK, HealthResponse{Status: "ok", Version: version})
}

type helperHookInput struct {
	Behavior string          `json:"behavior"`
	DelayMs  int             `json:"delayMs"`
	Value    json.RawMessage `json:"value"`
}

func (h *helperServer) handleInvokeHook(w http.ResponseWriter, r *http.Request) {
	var req InvokeHookRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeHelperError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "invalid JSON request")
		return
	}
	if !h.authorizeBody(w, r, req.Token) {
		return
	}
	if req.Hook == "" || req.InvocationID == "" || req.DeadlineMS < 1 || req.DeadlineMS > 2000 {
		writeHelperError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "hook, invocationId and deadlineMs (1..2000) are required")
		return
	}

	h.invocations.Add(1)
	cur := h.inFlight.Add(1)
	defer h.inFlight.Add(-1)
	for {
		max := h.maxInFlight.Load()
		if cur <= max || h.maxInFlight.CompareAndSwap(max, cur) {
			break
		}
	}

	var in helperHookInput
	if len(req.Input) > 0 {
		_ = json.Unmarshal(req.Input, &in)
	}
	switch in.Behavior {
	case "sleep":
		delay := time.Duration(in.DelayMs) * time.Millisecond
		if delay <= 0 {
			delay = 500 * time.Millisecond
		}
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-r.Context().Done():
			writeHelperError(w, http.StatusGatewayTimeout, "DEADLINE_EXCEEDED", "request cancelled")
			return
		case <-timer.C:
		}
	case "error500":
		writeHelperError(w, http.StatusInternalServerError, "INTERNAL", "helper induced failure")
		return
	case "permission":
		writeHelperError(w, http.StatusForbidden, "PERMISSION_DENIED", "helper induced permission error")
		return
	case "badjson":
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("{not-json"))
		return
	case "crash":
		os.Exit(1)
	case "sicken":
		h.unhealthy.Store(true)
	}

	out, err := json.Marshal(map[string]any{
		"hook":         req.Hook,
		"invocationId": req.InvocationID,
		"deadlineMs":   req.DeadlineMS,
		"value":        in.Value,
		"inFlight":     cur,
		"maxInFlight":  h.maxInFlight.Load(),
	})
	if err != nil {
		writeHelperError(w, http.StatusInternalServerError, "INTERNAL", "encode response")
		return
	}
	writeHelperJSON(w, http.StatusOK, InvokeHookResponse{
		Output:      out,
		Explanation: []Explanation{{Code: "HELPER_OK", Message: "helper echoed hook result"}},
	})
}

func (h *helperServer) handleDeliverEvent(w http.ResponseWriter, r *http.Request) {
	var req DeliverEventRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeHelperError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "invalid JSON request")
		return
	}
	if !h.authorizeBody(w, r, req.Token) {
		return
	}
	if req.Event.ID == "" || req.DeliveryID == "" {
		writeHelperError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "event.id and deliveryId are required")
		return
	}
	switch req.Event.Type {
	case "helper.reject":
		writeHelperJSON(w, http.StatusOK, DeliverEventResponse{Accepted: false})
	case "helper.error":
		writeHelperError(w, http.StatusInternalServerError, "INTERNAL", "helper induced event failure")
	case "helper.sleep":
		var d struct {
			DelayMs int `json:"delayMs"`
		}
		_ = json.Unmarshal(req.Event.Data, &d)
		delay := time.Duration(d.DelayMs) * time.Millisecond
		if delay <= 0 {
			delay = 500 * time.Millisecond
		}
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-r.Context().Done():
			writeHelperError(w, http.StatusGatewayTimeout, "DEADLINE_EXCEEDED", "request cancelled")
		case <-timer.C:
			writeHelperJSON(w, http.StatusOK, DeliverEventResponse{Accepted: true})
		}
	default:
		writeHelperJSON(w, http.StatusOK, DeliverEventResponse{Accepted: true})
	}
}

func (h *helperServer) handleShutdown(w http.ResponseWriter, r *http.Request) {
	var req ShutdownRequest
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req)
	if !h.authorizeHeader(w, r) {
		return
	}
	writeHelperJSON(w, http.StatusOK, ShutdownResponse{Accepted: true})
	go func() {
		time.Sleep(30 * time.Millisecond)
		os.Exit(0)
	}()
}
