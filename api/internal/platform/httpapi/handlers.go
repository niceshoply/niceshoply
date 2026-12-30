// Package httpapi 暴露平台能力的 HTTP 处理器：特性开关（公开/管理端）、审计日志查询、Webhook 投递与重放。
package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	openapi_types "github.com/oapi-codegen/runtime/types"

	adm "niceshoply/api/internal/gen/contracts/adminapi"
	pub "niceshoply/api/internal/gen/contracts/publicapi"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/audit"
	"niceshoply/api/internal/platform/authctx"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/flags"
	"niceshoply/api/internal/platform/httpx"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
	"niceshoply/api/internal/platform/webhook"
)

// 权限码（与 identity RBAC 一致）。
const (
	PermFlagsWrite    = "platform:flags.write"
	PermAuditRead     = "audit:read"
	PermWebhookReplay = "webhook:replay"
)

// Handler 平台 HTTP 处理器。
type Handler struct {
	D          *db.DB
	Flags      *flags.Service
	Dispatcher *webhook.Dispatcher
}

// New 创建平台 HTTP 处理器。
func New(d *db.DB, fl *flags.Service, disp *webhook.Dispatcher) *Handler {
	return &Handler{D: d, Flags: fl, Dispatcher: disp}
}

// RegisterPublicRoutes 注册客户端可见开关端点。
func (h *Handler) RegisterPublicRoutes(r chi.Router) {
	r.Get("/api/v1/meta/flags", h.clientFlags)
}

// RegisterAdminRoutes 注册管理端路由。
func (h *Handler) RegisterAdminRoutes(r chi.Router, require func(perm string) func(http.Handler) http.Handler) {
	r.With(require("")).Get("/api/admin/v1/feature-flags", h.listFlags)
	r.With(require(PermFlagsWrite)).Put("/api/admin/v1/feature-flags/{key}", h.updateFlag)
	r.With(require(PermAuditRead)).Get("/api/admin/v1/audit-logs", h.listAuditLogs)
	r.With(require(PermWebhookReplay)).Get("/api/admin/v1/webhook-deliveries", h.listDeliveries)
	r.With(require(PermWebhookReplay)).Post("/api/admin/v1/webhook-deliveries/{deliveryId}/replay", h.replayDelivery)
}

// clientFlags 仅返回 client_visible=true 的布尔值与变体，不含内部说明（UC-FLAG-003）。
func (h *Handler) clientFlags(w http.ResponseWriter, r *http.Request) {
	m, err := h.Flags.ClientFlags(r.Context(), tenant.FromContext(r.Context()))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out := pub.ClientFlags{Flags: map[string]struct {
		Enabled bool            `json:"enabled"`
		Variant *map[string]any `json:"variant,omitempty"`
	}{}}
	for k, v := range m {
		var variant *map[string]any
		if len(v.Variant) > 0 {
			vv := v.Variant
			variant = &vv
		}
		out.Flags[k] = struct {
			Enabled bool            `json:"enabled"`
			Variant *map[string]any `json:"variant,omitempty"`
		}{Enabled: v.Enabled, Variant: variant}
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func flagToAdmin(f flags.Flag) adm.FeatureFlag {
	out := adm.FeatureFlag{
		Key: f.Key, Description: f.Description, Enabled: f.Enabled, ClientVisible: f.ClientVisible,
		Owner: f.Owner, ExpiresAt: f.ExpiresAt, UpdatedAt: f.UpdatedAt,
	}
	if len(f.Variant) > 0 {
		v := f.Variant
		out.Variant = &v
	}
	if f.UpdatedBy != nil && *f.UpdatedBy != "" && ids.Valid(*f.UpdatedBy) {
		u := httpx.ToUUID(*f.UpdatedBy)
		out.UpdatedBy = &u
	}
	return out
}

func (h *Handler) listFlags(w http.ResponseWriter, r *http.Request) {
	list, err := h.Flags.List(r.Context(), tenant.FromContext(r.Context()))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	items := make([]adm.FeatureFlag, 0, len(list))
	for _, f := range list {
		items = append(items, flagToAdmin(f))
	}
	httpx.WriteJSON(w, http.StatusOK, adm.FeatureFlagList{Items: items})
}

func (h *Handler) updateFlag(w http.ResponseWriter, r *http.Request) {
	key := chi.URLParam(r, "key")
	var req adm.UpdateFeatureFlagRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if strings.TrimSpace(req.Reason) == "" {
		httpx.WriteError(w, r, apperr.Required("reason"))
		return
	}
	p, _ := authctx.FromContext(r.Context())
	tenantID := tenant.FromContext(r.Context())
	in := flags.UpdateInput{
		Enabled: req.Enabled, Description: req.Description, Owner: req.Owner, ClientVisible: req.ClientVisible,
		ExpiresAt: req.ExpiresAt, UpdatedBy: p.ID,
	}
	if req.Variant != nil {
		in.Variant = *req.Variant
	} else {
		in.ClearVariant = true
	}
	var updated *flags.Flag
	err := h.D.InTx(r.Context(), func(ctx context.Context) error {
		var err error
		updated, err = h.Flags.Update(ctx, tenantID, key, in)
		if err != nil {
			return err
		}
		return audit.Write(ctx, h.D, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorAdmin, ActorID: p.ID,
			Action: "feature_flag.updated", ResourceType: "feature_flag", ResourceID: key,
			After:     map[string]any{"enabled": req.Enabled, "client_visible": updated.ClientVisible, "variant": updated.Variant, "reason": req.Reason},
			RequestID: httpx.RequestIDFrom(ctx), IP: httpx.ClientIPFrom(ctx),
		})
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, flagToAdmin(*updated))
}

func (h *Handler) listAuditLogs(w http.ResponseWriter, r *http.Request) {
	tenantID := tenant.FromContext(r.Context())
	q := r.URL.Query()
	resourceType, action, cursor := q.Get("resource_type"), q.Get("action"), q.Get("cursor")
	limit := httpx.QueryInt(r, "limit", 50)
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var curTime time.Time
	curID := "00000000-0000-0000-0000-000000000000"
	if cursor != "" {
		b, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil {
			httpx.WriteError(w, r, apperr.InvalidFormat("cursor", "invalid cursor"))
			return
		}
		parts := strings.SplitN(string(b), "|", 2)
		if len(parts) != 2 || !ids.Valid(parts[1]) {
			httpx.WriteError(w, r, apperr.InvalidFormat("cursor", "invalid cursor"))
			return
		}
		t, err := time.Parse(time.RFC3339Nano, parts[0])
		if err != nil {
			httpx.WriteError(w, r, apperr.InvalidFormat("cursor", "invalid cursor"))
			return
		}
		curTime, curID = t, parts[1]
	}
	rows, err := h.D.Q(r.Context()).Query(r.Context(), `
		SELECT id::text, actor_type, actor_id::text, action, resource_type, resource_id, before_summary, after_summary, request_id, created_at
		FROM platform.audit_logs
		WHERE tenant_id = $1::uuid
		  AND ($2 = '' OR resource_type = $2)
		  AND ($3 = '' OR action = $3)
		  AND ($4 = '' OR (created_at, id) < ($5, $6::uuid))
		ORDER BY created_at DESC, id DESC LIMIT $7`, tenantID, resourceType, action, cursor, curTime, curID, limit+1)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	defer rows.Close()
	type row struct {
		item      adm.AuditLog
		createdAt time.Time
	}
	var list []row
	for rows.Next() {
		var a adm.AuditLog
		var actorType string
		var actorID *string
		var beforeRaw, afterRaw []byte
		var createdAt time.Time
		if err := rows.Scan(&a.Id, &actorType, &actorID, &a.Action, &a.ResourceType, &a.ResourceId, &beforeRaw, &afterRaw, &a.RequestId, &createdAt); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		a.ActorType = adm.AuditLogActorType(actorType)
		if actorID != nil && ids.Valid(*actorID) {
			u := httpx.ToUUID(*actorID)
			a.ActorId = &u
		}
		if len(beforeRaw) > 0 && string(beforeRaw) != "null" {
			var m map[string]any
			if json.Unmarshal(beforeRaw, &m) == nil {
				a.BeforeSummary = &m
			}
		}
		if len(afterRaw) > 0 && string(afterRaw) != "null" {
			var m map[string]any
			if json.Unmarshal(afterRaw, &m) == nil {
				a.AfterSummary = &m
			}
		}
		a.CreatedAt = createdAt
		list = append(list, row{item: a, createdAt: createdAt})
	}
	if err := rows.Err(); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	next := ""
	if len(list) > limit {
		list = list[:limit]
		last := list[len(list)-1]
		next = base64.RawURLEncoding.EncodeToString([]byte(last.createdAt.UTC().Format(time.RFC3339Nano) + "|" + last.item.Id.String()))
	}
	items := make([]adm.AuditLog, 0, len(list))
	for _, x := range list {
		items = append(items, x.item)
	}
	httpx.WriteJSON(w, http.StatusOK, adm.AuditLogList{Items: items, NextCursor: next})
}

func deliveryToAdmin(dl webhook.Delivery) adm.WebhookDelivery {
	out := adm.WebhookDelivery{
		Id: httpx.ToUUID(dl.ID), EventId: httpx.ToUUID(dl.EventID), EventType: dl.EventType, Url: dl.URL,
		Status: adm.WebhookDeliveryStatus(dl.Status), Attempts: dl.Attempts, LastStatusCode: dl.LastStatusCode,
		LastError: dl.LastError, NextAttemptAt: dl.NextAttemptAt, CreatedAt: dl.CreatedAt, DeliveredAt: dl.DeliveredAt,
	}
	return out
}

func (h *Handler) listDeliveries(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	list, next, err := h.Dispatcher.ListDeliveries(r.Context(), q.Get("status"), httpx.QueryInt(r, "limit", 50), q.Get("cursor"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	items := make([]adm.WebhookDelivery, 0, len(list))
	for _, dl := range list {
		items = append(items, deliveryToAdmin(dl))
	}
	httpx.WriteJSON(w, http.StatusOK, adm.WebhookDeliveryList{Items: items, NextCursor: next})
}

func (h *Handler) replayDelivery(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.UUIDParam(r, "deliveryId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	p, _ := authctx.FromContext(r.Context())
	tenantID := tenant.FromContext(r.Context())
	var updated *webhook.Delivery
	var oldID string
	err = h.D.InTx(r.Context(), func(ctx context.Context) error {
		var err error
		oldID = id
		updated, err = h.Dispatcher.ReplayDelivery(ctx, id)
		if err != nil {
			return err
		}
		return audit.Write(ctx, h.D, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorAdmin, ActorID: p.ID,
			Action: "webhook.delivery.replayed", ResourceType: "webhook_delivery", ResourceID: updated.ID,
			Before: map[string]any{"delivery_id": oldID, "status": "dead"}, After: map[string]any{"delivery_id": updated.ID, "status": "pending", "event_id": updated.EventID},
			RequestID: httpx.RequestIDFrom(ctx), IP: httpx.ClientIPFrom(ctx),
		})
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, deliveryToAdmin(*updated))
}

var _ = openapi_types.UUID{}
