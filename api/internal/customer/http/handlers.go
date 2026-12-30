// Package http 暴露会员资料与地址簿 HTTP 处理器（仅本人）。
package http

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"
	openapi_types "github.com/oapi-codegen/runtime/types"

	customerapp "niceshoply/api/internal/customer/app"
	pub "niceshoply/api/internal/gen/contracts/publicapi"
	identityapp "niceshoply/api/internal/identity/app"
	"niceshoply/api/internal/platform/authctx"
	"niceshoply/api/internal/platform/httpx"
	"niceshoply/api/internal/platform/idem"
	"niceshoply/api/internal/platform/ids"
)

// Handler 会员 HTTP 处理器。
type Handler struct {
	Addresses *customerapp.Service
	Identity  *identityapp.Service
}

func customerID(r *http.Request) string {
	p, _ := authctx.FromContext(r.Context())
	return p.ID
}

func toPubAddress(a customerapp.Address) pub.Address {
	out := pub.Address{
		Id: httpx.ToUUID(a.ID), RecipientName: a.RecipientName, Line1: a.Line1, City: a.City,
		CountryCode: a.CountryCode, IsDefault: a.IsDefault, Phone: a.Phone, Line2: a.Line2,
		Province: a.Province, PostalCode: a.PostalCode,
	}
	c, u := a.CreatedAt, a.UpdatedAt
	out.CreatedAt, out.UpdatedAt = &c, &u
	return out
}

func inputFromReq(in pub.AddressInput) customerapp.Input {
	return customerapp.Input{
		RecipientName: in.RecipientName, Phone: in.Phone, Line1: in.Line1, Line2: in.Line2,
		City: in.City, Province: in.Province, PostalCode: in.PostalCode, CountryCode: in.CountryCode, IsDefault: in.IsDefault,
	}
}

// RegisterPublicRoutes 注册会员路由（全部要求会员登录）。
func (h *Handler) RegisterPublicRoutes(r chi.Router, requireCustomer func(http.Handler) http.Handler) {
	r.With(requireCustomer).Get("/api/v1/customers/me", h.getProfile)
	r.With(requireCustomer).Patch("/api/v1/customers/me", h.updateProfile)
	r.With(requireCustomer).Get("/api/v1/customers/me/addresses", h.listAddresses)
	r.With(requireCustomer).Post("/api/v1/customers/me/addresses", h.createAddress)
	r.With(requireCustomer).Patch("/api/v1/customers/me/addresses/{addressId}", h.updateAddress)
	r.With(requireCustomer).Delete("/api/v1/customers/me/addresses/{addressId}", h.deleteAddress)
}

func (h *Handler) getProfile(w http.ResponseWriter, r *http.Request) {
	c, err := h.Identity.FindCustomerByID(r.Context(), customerID(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	u := c.UpdatedAt
	out := pub.CustomerProfile{
		Id: httpx.ToUUID(c.ID), Email: openapi_types.Email(c.Email), Name: c.Name, CreatedAt: c.CreatedAt,
		Phone: c.Phone, Locale: &c.Locale, Currency: &c.Currency, UpdatedAt: &u,
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (h *Handler) updateProfile(w http.ResponseWriter, r *http.Request) {
	var req pub.UpdateCustomerRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	c, err := h.Identity.UpdateCustomerProfile(r.Context(), customerID(r), req.Name, req.Phone, req.Locale, req.Currency)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	u := c.UpdatedAt
	out := pub.CustomerProfile{
		Id: httpx.ToUUID(c.ID), Email: openapi_types.Email(c.Email), Name: c.Name, CreatedAt: c.CreatedAt,
		Phone: c.Phone, Locale: &c.Locale, Currency: &c.Currency, UpdatedAt: &u,
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (h *Handler) listAddresses(w http.ResponseWriter, r *http.Request) {
	list, err := h.Addresses.List(r.Context(), customerID(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	items := make([]pub.Address, 0, len(list))
	for _, a := range list {
		items = append(items, toPubAddress(a))
	}
	httpx.WriteJSON(w, http.StatusOK, pub.AddressList{Items: items})
}

func (h *Handler) createAddress(w http.ResponseWriter, r *http.Request) {
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var req pub.AddressInput
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	cid := customerID(r)
	in := inputFromReq(req)
	fp := idem.Fingerprint("addresses.create", cid, req)
	httpx.RunIdempotent(w, r, h.Addresses.D, "addresses.create", key, fp, func(ctx context.Context) (int, any, error) {
		a, err := h.Addresses.Create(ctx, cid, in)
		if err != nil {
			return 0, nil, err
		}
		return http.StatusCreated, toPubAddress(*a), nil
	})
}

func (h *Handler) updateAddress(w http.ResponseWriter, r *http.Request) {
	addressID, err := httpx.UUIDParam(r, "addressId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var req pub.AddressInput
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	cid := customerID(r)
	in := inputFromReq(req)
	fp := idem.Fingerprint("addresses.update", cid, addressID, req)
	httpx.RunIdempotent(w, r, h.Addresses.D, "addresses.update", key, fp, func(ctx context.Context) (int, any, error) {
		a, err := h.Addresses.Update(ctx, cid, addressID, in)
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, toPubAddress(*a), nil
	})
}

func (h *Handler) deleteAddress(w http.ResponseWriter, r *http.Request) {
	addressID, err := httpx.UUIDParam(r, "addressId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if _, err := httpx.IdempotencyKey(r); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := h.Addresses.Delete(r.Context(), customerID(r), addressID); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

var _ = ids.Valid
