package http

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	extapp "niceshoply/api/internal/extension/app"
	"niceshoply/api/internal/extension/domain"
	adm "niceshoply/api/internal/gen/contracts/adminapi"
	extapi "niceshoply/api/internal/gen/contracts/extensionapi"
	"niceshoply/api/internal/platform/httpx"
)

// RegisterSlotRoutes 注册 Admin Slot session 与扩展 Webhook 管理端路由（均为管理员 bearer JWT + extensions:manage）：
//   - POST /api/ext/v1/slot-session（冻结契约 createAdminSlotSession；管理员 JWT 调用，不是扩展 access token）
//   - GET  /api/admin/v1/admin-slots（RFC-2027-004：返回 enabled 且声明该 slot 的扩展条目 + 现场签发 session token）
//   - GET  /api/admin/v1/extensions/{installationId}/webhooks（RFC-2027-004：扩展 Webhook 订阅摘要，不返回 secret）
func (h *Handler) RegisterSlotRoutes(r chi.Router, requireAdmin func(string) func(http.Handler) http.Handler) {
	manage := requireAdmin(domain.PermExtensionManage)
	r.With(manage).Post("/api/ext/v1/slot-session", h.createSlotSession)
	r.With(manage).Get("/api/admin/v1/admin-slots", h.adminListSlots)
	r.With(manage).Get("/api/admin/v1/extensions/{installationId}/webhooks", h.adminListExtensionWebhooks)
}

func (h *Handler) createSlotSession(w http.ResponseWriter, r *http.Request) {
	var req extapi.SlotSessionRequest
	if err := decodeStrict(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, err := h.Svc.IssueSlotSession(r.Context(), extapp.SlotSessionInput{
		PluginID:   req.PluginId,
		Slot:       string(req.Slot),
		ResourceID: req.ResourceId,
		ActorID:    actorIDFrom(r.Context()),
		RequestID:  httpx.RequestIDFrom(r.Context()),
		IP:         httpx.ClientIPFrom(r.Context()),
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, extapi.SlotSession{
		SessionToken: res.SessionToken,
		ExpiresIn:    res.ExpiresIn,
		Scope:        extapi.SlotSessionScope(res.Scope),
		PluginId:     res.PluginID,
		Slot:         res.Slot,
		ResourceId:   res.ResourceID,
	})
}

func (h *Handler) adminListSlots(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	items, err := h.Svc.ListAdminSlots(r.Context(), extapp.ListAdminSlotsInput{
		Slot:       q.Get("slot"),
		ResourceID: q.Get("resource_id"),
		ActorID:    actorIDFrom(r.Context()),
		RequestID:  httpx.RequestIDFrom(r.Context()),
		IP:         httpx.ClientIPFrom(r.Context()),
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out := adm.AdminSlotList{Items: make([]adm.AdminSlot, 0, len(items))}
	for _, it := range items {
		out.Items = append(out.Items, adm.AdminSlot{
			PluginId:     it.PluginID,
			Slot:         adm.AdminSlotSlot(it.Slot),
			ResourceId:   it.ResourceID,
			EntryUrl:     it.EntryURL,
			SessionToken: it.SessionToken,
			ExpiresIn:    it.ExpiresIn,
			ExpiresAt:    it.ExpiresAt,
		})
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (h *Handler) adminListExtensionWebhooks(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.UUIDParam(r, "installationId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	items, err := h.Svc.ListExtensionWebhooks(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out := adm.ExtensionWebhookList{Items: make([]adm.ExtensionWebhook, 0, len(items))}
	for _, it := range items {
		topics := it.Topics
		if topics == nil {
			topics = []string{}
		}
		out.Items = append(out.Items, adm.ExtensionWebhook{
			Id:        httpx.ToUUID(it.ID),
			PluginId:  it.PluginID,
			Topics:    topics,
			Url:       it.URL,
			Active:    it.Active,
			CreatedAt: it.CreatedAt,
			UpdatedAt: it.UpdatedAt,
		})
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}
