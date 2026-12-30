// Package http 暴露库存管理端 HTTP 处理器（列表 / 调整）。
package http

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"

	adm "niceshoply/api/internal/gen/contracts/adminapi"
	inventoryapp "niceshoply/api/internal/inventory/app"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/authctx"
	"niceshoply/api/internal/platform/httpx"
	"niceshoply/api/internal/platform/idem"
)

// PermInventoryWrite 库存写权限码（与 identity RBAC 一致）。
const PermInventoryWrite = "inventory:write"

// Handler 库存 HTTP 处理器。
type Handler struct {
	Svc *inventoryapp.Service
}

func levelToAdmin(r inventoryapp.LevelRow) adm.InventoryLevel {
	return adm.InventoryLevel{
		SkuId: httpx.ToUUID(r.SkuID), SkuCode: r.SkuCode, WarehouseId: r.WarehouseID,
		OnHand: r.OnHand, Reserved: r.Reserved, Available: r.OnHand - r.Reserved, UpdatedAt: r.UpdatedAt,
	}
}

// RegisterAdminRoutes 注册库存管理端路由。
func (h *Handler) RegisterAdminRoutes(r chi.Router, require func(perm string) func(http.Handler) http.Handler) {
	r.With(require(PermInventoryWrite)).Get("/api/admin/v1/inventory", h.list)
	r.With(require(PermInventoryWrite)).Post("/api/admin/v1/inventory/{skuId}/adjust", h.adjust)
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	rows, next, err := h.Svc.List(r.Context(), httpx.QueryInt(r, "limit", 50), r.URL.Query().Get("cursor"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	items := make([]adm.InventoryLevel, 0, len(rows))
	for _, x := range rows {
		items = append(items, levelToAdmin(x))
	}
	httpx.WriteJSON(w, http.StatusOK, adm.InventoryList{Items: items, NextCursor: next})
}

func (h *Handler) adjust(w http.ResponseWriter, r *http.Request) {
	skuID, err := httpx.UUIDParam(r, "skuId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var req adm.InventoryAdjustRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	p, _ := authctx.FromContext(r.Context())
	fp := idem.Fingerprint("inventory.adjust", p.ID, skuID, req.DeltaOnHand, req.Reason)
	httpx.RunIdempotent(w, r, h.Svc.D, "inventory.adjust", key, fp, func(ctx context.Context) (int, any, error) {
		if _, _, err := h.Svc.Adjust(ctx, skuID, inventoryapp.AdjustInput{
			DeltaOnHand: req.DeltaOnHand, Reason: req.Reason, ActorID: p.ID,
			RequestID: httpx.RequestIDFrom(ctx), IP: httpx.ClientIPFrom(ctx),
		}); err != nil {
			return 0, nil, err
		}
		row, err := h.Svc.GetLevelRow(ctx, skuID)
		if err != nil {
			return 0, nil, err
		}
		if row == nil {
			return 0, nil, apperr.NotFound("sku inventory not found")
		}
		return http.StatusOK, levelToAdmin(*row), nil
	})
}

// New 创建库存 HTTP 处理器。
func New(svc *inventoryapp.Service) *Handler { return &Handler{Svc: svc} }
