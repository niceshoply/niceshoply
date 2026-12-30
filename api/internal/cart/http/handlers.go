// Package http 暴露购物车 HTTP 处理器（游客 X-Cart-Token / 会员 Bearer）。
package http

import (
	"context"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	cartapp "niceshoply/api/internal/cart/app"
	catalogapp "niceshoply/api/internal/catalog/app"
	pub "niceshoply/api/internal/gen/contracts/publicapi"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/authctx"
	"niceshoply/api/internal/platform/httpx"
	"niceshoply/api/internal/platform/idem"
)

// Handler 购物车 HTTP 处理器。
type Handler struct {
	Svc *cartapp.Service
}

func localeFrom(r *http.Request) string {
	al := strings.TrimSpace(r.Header.Get("Accept-Language"))
	if al == "" {
		return "en"
	}
	first := strings.TrimSpace(strings.Split(strings.Split(al, ",")[0], ";")[0])
	if first == "" || len(first) > 35 {
		return "en"
	}
	return first
}

func customerID(r *http.Request) string {
	if p, ok := authctx.FromContext(r.Context()); ok && p.Kind == authctx.KindCustomer {
		return p.ID
	}
	return ""
}

func guestToken(r *http.Request) string { return strings.TrimSpace(r.Header.Get("X-Cart-Token")) }

func toPubCart(v *cartapp.View) pub.Cart {
	out := pub.Cart{
		Id: httpx.ToUUID(v.ID), CartToken: v.CartToken, Currency: v.Currency,
		Subtotal:       pub.Money{AmountMinor: v.SubtotalMinor, Currency: v.Currency},
		DiscountTotal:  pub.Money{AmountMinor: v.DiscountTotalMinor, Currency: v.Currency},
		TaxTotal:       pub.Money{AmountMinor: v.TaxTotalMinor, Currency: v.Currency},
		ShippingTotal:  pub.Money{AmountMinor: v.ShippingTotalMinor, Currency: v.Currency},
		GrandTotal:     pub.Money{AmountMinor: v.GrandTotalMinor, Currency: v.Currency},
		PricingVersion: v.PricingVersion, UpdatedAt: v.UpdatedAt, Items: make([]pub.CartItem, 0, len(v.Items)),
	}
	for _, it := range v.Items {
		opts := make([]pub.OptionSelection, 0, len(it.Options))
		for _, s := range it.Options {
			o := pub.OptionSelection{OptionId: httpx.ToUUID(s.OptionID), OptionName: s.OptionName, Value: s.Value}
			if s.ValueID != nil && *s.ValueID != "" {
				u := httpx.ToUUID(*s.ValueID)
				o.ValueId = &u
			}
			opts = append(opts, o)
		}
		out.Items = append(out.Items, pub.CartItem{
			Id: httpx.ToUUID(it.ID), ProductId: httpx.ToUUID(it.ProductID), ProductName: it.ProductName,
			SkuId: httpx.ToUUID(it.SkuID), SkuCode: it.SkuCode, ImageUrl: it.ImageURL, Options: opts,
			Quantity: it.Quantity, UnitPrice: pub.Money{AmountMinor: it.UnitPriceMinor, Currency: it.Currency},
			LineTotal: pub.Money{AmountMinor: it.UnitPriceMinor * int64(it.Quantity), Currency: it.Currency},
			Available: it.Available, PriceChanged: it.PriceChanged,
		})
	}
	return out
}

// RegisterPublicRoutes 注册购物车路由。
func (h *Handler) RegisterPublicRoutes(r chi.Router, optionalCustomer, requireCustomer func(http.Handler) http.Handler) {
	r.With(optionalCustomer).Get("/api/v1/cart", h.getCart)
	r.With(optionalCustomer).Post("/api/v1/cart/items", h.addItem)
	r.With(optionalCustomer).Patch("/api/v1/cart/items/{itemId}", h.updateItem)
	r.With(optionalCustomer).Delete("/api/v1/cart/items/{itemId}", h.removeItem)
	r.With(requireCustomer).Post("/api/v1/cart/merge", h.merge)
}

func (h *Handler) getCart(w http.ResponseWriter, r *http.Request) {
	v, err := h.Svc.GetOrCreate(r.Context(), customerID(r), guestToken(r), localeFrom(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, toPubCart(v))
}

func (h *Handler) addItem(w http.ResponseWriter, r *http.Request) {
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var req pub.AddCartItemRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	skuID := req.SkuId.String()
	inputs := make([]catalogapp.OptionSelectionInput, 0)
	if req.Options != nil {
		for _, o := range *req.Options {
			in := catalogapp.OptionSelectionInput{OptionID: o.OptionId.String(), Value: o.Value}
			if o.ValueId != nil {
				in.ValueID = o.ValueId.String()
			}
			inputs = append(inputs, in)
		}
	}
	custID := customerID(r)
	gt := guestToken(r)
	locale := localeFrom(r)
	fp := idem.Fingerprint("cart.add", custID, gt, skuID, req.Quantity, req.Options)
	httpx.RunIdempotent(w, r, h.Svc.D, "cart.add", key, fp, func(ctx context.Context) (int, any, error) {
		v, err := h.Svc.AddItem(ctx, custID, gt, skuID, req.Quantity, inputs, locale)
		if err != nil {
			return 0, nil, err
		}
		return http.StatusCreated, toPubCart(v), nil
	})
}

func (h *Handler) updateItem(w http.ResponseWriter, r *http.Request) {
	itemID, err := httpx.UUIDParam(r, "itemId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var req pub.UpdateCartItemRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	custID := customerID(r)
	gt := guestToken(r)
	locale := localeFrom(r)
	fp := idem.Fingerprint("cart.update", custID, gt, itemID, req.Quantity)
	httpx.RunIdempotent(w, r, h.Svc.D, "cart.update", key, fp, func(ctx context.Context) (int, any, error) {
		v, err := h.Svc.UpdateItem(ctx, custID, gt, itemID, req.Quantity, locale)
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, toPubCart(v), nil
	})
}

func (h *Handler) removeItem(w http.ResponseWriter, r *http.Request) {
	itemID, err := httpx.UUIDParam(r, "itemId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if _, err := httpx.IdempotencyKey(r); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := h.Svc.RemoveItem(r.Context(), customerID(r), guestToken(r), itemID); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) merge(w http.ResponseWriter, r *http.Request) {
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var req pub.MergeCartRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	custID := customerID(r)
	if custID == "" {
		httpx.WriteError(w, r, apperr.New(apperr.CodeUnauthenticated, "login required"))
		return
	}
	locale := localeFrom(r)
	fp := idem.Fingerprint("cart.merge", custID, req.GuestCartToken)
	httpx.RunIdempotent(w, r, h.Svc.D, "cart.merge", key, fp, func(ctx context.Context) (int, any, error) {
		v, err := h.Svc.Merge(ctx, custID, req.GuestCartToken, locale)
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, toPubCart(v), nil
	})
}

// New 创建购物车 HTTP 处理器。
func New(svc *cartapp.Service) *Handler { return &Handler{Svc: svc} }
