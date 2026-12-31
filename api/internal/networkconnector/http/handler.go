// Package http 暴露 Network Connector 管理 API（/api/admin/v1/network-connector*，需 network-connector:manage）。
// 契约见 niceshoply-shared/contracts/openapi/niceshoply-admin-v1.yaml tag `network-connector`（RFC-2027-007）。
package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	ncapp "niceshoply/api/internal/networkconnector/app"
	"niceshoply/api/internal/networkconnector/domain"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/authctx"
	"niceshoply/api/internal/platform/httpx"
	"niceshoply/api/internal/platform/idem"
)

// Handler Network Connector 管理 HTTP 处理器。
type Handler struct {
	Svc *ncapp.Service
}

// New 创建 Network Connector 管理 HTTP 处理器。
func New(svc *ncapp.Service) *Handler { return &Handler{Svc: svc} }

// RegisterRoutes 注册 Network Connector 管理端路由（管理员 JWT，权限 network-connector:manage）。
func (h *Handler) RegisterRoutes(r chi.Router, requireAdmin func(string) func(http.Handler) http.Handler) {
	mw := requireAdmin(domain.PermNetworkConnectorManage)
	r.With(mw).Get("/api/admin/v1/network-connector", h.getStatus)
	r.With(mw).Post("/api/admin/v1/network-connector/connect", h.connect)
	r.With(mw).Post("/api/admin/v1/network-connector/disconnect", h.disconnect)
	r.With(mw).Post("/api/admin/v1/network-connector/sync", h.sync)
}

// statusJSON 与 OpenAPI NetworkConnectorStatus 逐字段一致（显式输出 null，additionalProperties: false）。
type statusJSON struct {
	Enabled            bool    `json:"enabled"`
	State              string  `json:"state"`
	NodeID             *string `json:"node_id"`
	NodeName           *string `json:"node_name"`
	NetworkBaseURL     *string `json:"network_base_url"`
	ConnectedAt        *string `json:"connected_at"`
	LastHeartbeatAt    *string `json:"last_heartbeat_at"`
	LastSyncAt         *string `json:"last_sync_at"`
	PendingOutbox      int     `json:"pending_outbox"`
	LastError          *string `json:"last_error"`
	FullSyncGeneration *int64  `json:"full_sync_generation"`
}

func formatTimePtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format(time.RFC3339Nano)
	return &s
}

func toStatusJSON(st *ncapp.Status) statusJSON {
	if st == nil {
		return statusJSON{Enabled: false, State: domain.StateDisabled}
	}
	out := statusJSON{
		Enabled:            st.Enabled,
		State:              st.State,
		NodeID:             st.NodeID,
		NodeName:           st.NodeName,
		NetworkBaseURL:     st.NetworkBaseURL,
		ConnectedAt:        formatTimePtr(st.ConnectedAt),
		LastHeartbeatAt:    formatTimePtr(st.LastHeartbeatAt),
		LastSyncAt:         formatTimePtr(st.LastSyncAt),
		PendingOutbox:      st.PendingOutbox,
		LastError:          st.LastError,
		FullSyncGeneration: st.FullSyncGeneration,
	}
	if out.State == "" {
		out.State = domain.StateDisconnected
	}
	if out.PendingOutbox < 0 {
		out.PendingOutbox = 0
	}
	return out
}

func actorIDFrom(ctx context.Context) string {
	if p, ok := authctx.FromContext(ctx); ok {
		return p.ID
	}
	return ""
}

func auditMetaFrom(ctx context.Context, r *http.Request) ncapp.AuditMeta {
	return ncapp.AuditMeta{
		ActorID:   actorIDFrom(ctx),
		RequestID: httpx.RequestIDFrom(ctx),
		IP:        httpx.ClientIPFrom(ctx),
	}
}

// decodeStrict 严格解码 JSON 请求体（拒绝未知字段、限制 1MiB）；空请求体返回 io.EOF 由调用方决定是否允许。
func decodeStrict(r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(nil, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if errors.Is(err, io.EOF) {
			return io.EOF
		}
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return apperr.New(apperr.CodeOutOfRange, "request body too large")
		}
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			field := typeErr.Field
			if field == "" {
				field = "body"
			}
			return apperr.InvalidFormat(field, "invalid type")
		}
		if strings.HasPrefix(err.Error(), "json: unknown field ") {
			field := strings.Trim(strings.TrimPrefix(err.Error(), "json: unknown field "), `"`)
			return apperr.Validation(field, "unknown field")
		}
		return apperr.InvalidFormat("body", "malformed JSON")
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return apperr.InvalidFormat("body", "malformed JSON")
	}
	return nil
}

// decodeOptionalStrict 允许空请求体；非空时严格解码 JSON。
func decodeOptionalStrict(r *http.Request, v any) error {
	if r.Body == nil {
		return nil
	}
	raw, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, 1<<20))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return apperr.New(apperr.CodeOutOfRange, "request body too large")
		}
		return apperr.InvalidFormat("body", "cannot read body")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if strings.HasPrefix(err.Error(), "json: unknown field ") {
			field := strings.Trim(strings.TrimPrefix(err.Error(), "json: unknown field "), `"`)
			return apperr.Validation(field, "unknown field")
		}
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			field := typeErr.Field
			if field == "" {
				field = "body"
			}
			return apperr.InvalidFormat(field, "invalid type")
		}
		return apperr.InvalidFormat("body", "malformed JSON")
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return apperr.InvalidFormat("body", "malformed JSON")
	}
	return nil
}

func writeIdemResult(w http.ResponseWriter, res *ncapp.IdemResult) {
	if res == nil {
		w.WriteHeader(http.StatusOK)
		return
	}
	if res.Replayed {
		w.Header().Set("Idempotency-Replayed", "true")
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(res.Status)
	_, _ = w.Write(res.Body)
}

func (h *Handler) getStatus(w http.ResponseWriter, r *http.Request) {
	st, err := h.Svc.Status(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, toStatusJSON(st))
}

// connectRequest 与 OpenAPI NetworkConnectorConnectRequest 一致（additionalProperties: false）。
type connectRequest struct {
	NetworkBaseURL string  `json:"network_base_url"`
	BindingCode    string  `json:"binding_code"`
	NodeName       string  `json:"node_name"`
	OfficialDomain *string `json:"official_domain,omitempty"`
}

// connect POST /api/admin/v1/network-connector/connect（Idempotency-Key 必填）。
func (h *Handler) connect(w http.ResponseWriter, r *http.Request) {
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var payload connectRequest
	if err := decodeStrict(r, &payload); err != nil {
		if errors.Is(err, io.EOF) {
			httpx.WriteError(w, r, apperr.Required("body"))
			return
		}
		httpx.WriteError(w, r, err)
		return
	}
	official := ""
	if payload.OfficialDomain != nil {
		official = *payload.OfficialDomain
	}
	fp := idem.Fingerprint(ncapp.ScopeConnect, payload.NetworkBaseURL, payload.BindingCode, payload.NodeName, official)
	res, err := h.Svc.Connect(r.Context(), ncapp.ConnectRequest{
		NetworkBaseURL: payload.NetworkBaseURL,
		BindingCode:    payload.BindingCode,
		NodeName:       payload.NodeName,
		OfficialDomain: official,
	}, key, fp, auditMetaFrom(r.Context(), r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	writeIdemResult(w, res)
}

// disconnect POST /api/admin/v1/network-connector/disconnect（Idempotency-Key 必填；空请求体允许）。
func (h *Handler) disconnect(w http.ResponseWriter, r *http.Request) {
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var payload struct{}
	if err := decodeOptionalStrict(r, &payload); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	fp := idem.Fingerprint(ncapp.ScopeDisconnect)
	res, err := h.Svc.Disconnect(r.Context(), key, fp, auditMetaFrom(r.Context(), r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	writeIdemResult(w, res)
}

// sync POST /api/admin/v1/network-connector/sync（Idempotency-Key 必填；空请求体允许）。
func (h *Handler) sync(w http.ResponseWriter, r *http.Request) {
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var payload struct{}
	if err := decodeOptionalStrict(r, &payload); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	fp := idem.Fingerprint(ncapp.ScopeSync)
	res, err := h.Svc.RequestSync(r.Context(), key, fp, auditMetaFrom(r.Context(), r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	writeIdemResult(w, res)
}
