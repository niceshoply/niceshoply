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

// RegisterSlotRoutes 注册 Admin Slot session、Theme Block session 与扩展 Webhook 管理端路由：
//   - POST /api/ext/v1/slot-session（冻结契约 createAdminSlotSession；管理员 JWT + extensions:manage，不是扩展 access token）
//   - POST /api/ext/v1/theme-block-session（冻结契约 createThemeBlockSession；契约无 security，公开端点，由 Storefront 服务端调用）
//   - GET  /api/admin/v1/admin-slots（RFC-2027-004：管理员 JWT + extensions:manage；返回 enabled 且声明该 slot 的扩展条目 + 现场签发 session token）
//   - GET  /api/admin/v1/extensions/{installationId}/webhooks（RFC-2027-004：管理员 JWT + extensions:manage；扩展 Webhook 订阅摘要，不返回 secret）
func (h *Handler) RegisterSlotRoutes(r chi.Router, requireAdmin func(string) func(http.Handler) http.Handler) {
	manage := requireAdmin(domain.PermExtensionManage)
	r.With(manage).Post("/api/ext/v1/slot-session", h.createSlotSession)
	r.Post("/api/ext/v1/theme-block-session", h.createThemeBlockSession)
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

// createThemeBlockSession 处理公开端点 POST /api/ext/v1/theme-block-session（Storefront 服务端渲染 app-block iframe 时调用）。
// 请求体严格 JSON（ThemeBlockSessionRequest）；成功 200 返回契约 ThemeBlockSession（scope=theme_ext，仅含
// session_token/expires_in/scope/plugin_id/block_id）。
func (h *Handler) createThemeBlockSession(w http.ResponseWriter, r *http.Request) {
	var req extapi.ThemeBlockSessionRequest
	if err := decodeStrict(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, err := h.Svc.IssueThemeBlockSession(r.Context(), extapp.ThemeBlockSessionInput{
		PluginID:   req.PluginId,
		BlockID:    req.BlockId,
		Template:   string(req.Template),
		ResourceID: req.ResourceId,
		RequestID:  httpx.RequestIDFrom(r.Context()),
		IP:         httpx.ClientIPFrom(r.Context()),
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, extapi.ThemeBlockSession{
		SessionToken: res.SessionToken,
		ExpiresIn:    res.ExpiresIn,
		Scope:        extapi.ThemeBlockSessionScope(res.Scope),
		PluginId:     res.PluginID,
		BlockId:      res.BlockID,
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
