// Package http 暴露订单模块 HTTP 处理器：结算报价、下单（幂等）、订单查询/取消/确认、管理端订单/发货/退款。
package http

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	openapi_types "github.com/oapi-codegen/runtime/types"

	cartapp "niceshoply/api/internal/cart/app"
	catalogapp "niceshoply/api/internal/catalog/app"
	adm "niceshoply/api/internal/gen/contracts/adminapi"
	pub "niceshoply/api/internal/gen/contracts/publicapi"
	ordersapp "niceshoply/api/internal/orders/app"
	paymentapp "niceshoply/api/internal/payment/app"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/authctx"
	"niceshoply/api/internal/platform/httpx"
	"niceshoply/api/internal/platform/idem"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
	pricingapp "niceshoply/api/internal/pricing/app"
)

// 权限码（与 identity RBAC 一致）。
const (
	PermOrderRead   = "order:read"
	PermOrderWrite  = "order:write"
	PermOrderRefund = "order:refund"
)

// Handler 订单 HTTP 处理器。
type Handler struct {
	Svc     *ordersapp.Service
	Cart    *cartapp.Service
	Pricing *pricingapp.Service
	Payment *paymentapp.Service
}

func localeFrom(r *http.Request) string {
	al := strings.TrimSpace(r.Header.Get("Accept-Language"))
	if al == "" {
		return "en"
	}
	first := strings.Split(strings.Split(al, ",")[0], ";")[0]
	first = strings.TrimSpace(first)
	if first == "" || len(first) > 35 {
		return "en"
	}
	return first
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

type optSel struct {
	OptionID   string  `json:"option_id"`
	OptionName string  `json:"option_name"`
	Value      string  `json:"value"`
	ValueID    *string `json:"value_id,omitempty"`
}

func pubOptions(raw []byte) []pub.OptionSelection {
	var sel []optSel
	_ = json.Unmarshal(raw, &sel)
	out := make([]pub.OptionSelection, 0, len(sel))
	for _, s := range sel {
		o := pub.OptionSelection{OptionId: httpx.ToUUID(s.OptionID), OptionName: s.OptionName, Value: s.Value}
		if s.ValueID != nil && *s.ValueID != "" {
			u := httpx.ToUUID(*s.ValueID)
			o.ValueId = &u
		}
		out = append(out, o)
	}
	return out
}

func admOptions(raw []byte) []adm.OptionValueRef {
	var sel []optSel
	_ = json.Unmarshal(raw, &sel)
	out := make([]adm.OptionValueRef, 0, len(sel))
	for _, s := range sel {
		o := adm.OptionValueRef{OptionName: s.OptionName, Value: s.Value}
		if s.OptionID != "" {
			u := httpx.ToUUID(s.OptionID)
			o.OptionId = &u
		}
		if s.ValueID != nil && *s.ValueID != "" {
			u := httpx.ToUUID(*s.ValueID)
			o.ValueId = &u
		}
		out = append(out, o)
	}
	return out
}

func pubAddress(a ordersapp.Address) pub.Address {
	return pub.Address{
		Id: openapi_types.UUID{}, RecipientName: a.RecipientName, Line1: a.Line1, Line2: strPtr(a.Line2),
		City: a.City, Province: strPtr(a.Province), PostalCode: strPtr(a.PostalCode), Phone: strPtr(a.Phone), CountryCode: a.CountryCode,
	}
}

func admAddress(a ordersapp.Address) adm.Address {
	return adm.Address{
		Id: openapi_types.UUID{}, RecipientName: a.RecipientName, Line1: a.Line1, Line2: strPtr(a.Line2),
		City: a.City, Province: strPtr(a.Province), PostalCode: strPtr(a.PostalCode), Phone: strPtr(a.Phone), CountryCode: a.CountryCode,
	}
}

func addressFromInput(a pub.AddressInput) ordersapp.Address {
	out := ordersapp.Address{
		RecipientName: a.RecipientName, Line1: a.Line1, City: a.City, CountryCode: strings.ToUpper(a.CountryCode),
	}
	if a.Phone != nil {
		out.Phone = *a.Phone
	}
	if a.Line2 != nil {
		out.Line2 = *a.Line2
	}
	if a.Province != nil {
		out.Province = *a.Province
	}
	if a.PostalCode != nil {
		out.PostalCode = *a.PostalCode
	}
	return out
}

// PubOrder 转换订单为公开 API 模型。
func PubOrder(o *ordersapp.Order) pub.Order {
	items := make([]pub.OrderItem, 0, len(o.Items))
	for _, it := range o.Items {
		ls := pub.Money{AmountMinor: it.LineSubtotalMinor, Currency: it.Currency}
		dt := pub.Money{AmountMinor: it.DiscountMinor, Currency: it.Currency}
		tt := pub.Money{AmountMinor: it.TaxMinor, Currency: it.Currency}
		opts := pubOptions(it.OptionsJSON)
		var attrs *[]pub.ProductAttribute
		if len(it.Attributes) > 0 {
			lst := make([]pub.ProductAttribute, 0, len(it.Attributes))
			for _, a := range it.Attributes {
				lst = append(lst, pub.ProductAttribute{Name: a.Name, Value: a.Value})
			}
			attrs = &lst
		}
		items = append(items, pub.OrderItem{
			Id: httpx.ToUUID(it.ID), SkuId: httpx.ToUUID(it.SkuID), ProductId: httpx.ToUUID(it.ProductID),
			ProductName: it.ProductName, SkuCode: it.SkuCode, Quantity: it.Quantity,
			UnitPrice:    pub.Money{AmountMinor: it.UnitPriceMinor, Currency: it.Currency},
			LineSubtotal: &ls, DiscountTotal: &dt, TaxTotal: &tt, LineTotal: pub.Money{AmountMinor: it.LineTotalMinor, Currency: it.Currency},
			Options: opts, Attributes: attrs,
		})
	}
	shipments := make([]pub.Shipment, 0, len(o.Shipments))
	for _, sh := range o.Shipments {
		shipments = append(shipments, pub.Shipment{Id: httpx.ToUUID(sh.ID), Carrier: sh.Carrier, TrackingNumber: sh.TrackingNumber, ShippedAt: sh.ShippedAt})
	}
	out := pub.Order{
		Id: httpx.ToUUID(o.ID), OrderNumber: o.OrderNumber, Email: openapi_types.Email(o.Email),
		Status: pub.OrderStatus(o.Status), PaymentStatus: pub.PaymentStatus(o.PaymentStatus),
		FulfillmentStatus: pub.FulfillmentStatus(o.FulfillmentStatus), RefundStatus: pub.RefundStatus(o.RefundStatus),
		Currency: o.Currency, Subtotal: pub.Money{AmountMinor: o.SubtotalMinor, Currency: o.Currency},
		DiscountTotal:   pub.Money{AmountMinor: o.DiscountTotalMinor, Currency: o.Currency},
		TaxTotal:        pub.Money{AmountMinor: o.TaxTotalMinor, Currency: o.Currency},
		ShippingTotal:   pub.Money{AmountMinor: o.ShippingTotalMinor, Currency: o.Currency},
		GrandTotal:      pub.Money{AmountMinor: o.GrandTotalMinor, Currency: o.Currency},
		ShippingAddress: pubAddress(o.ShippingAddress), ShippingMethodId: o.ShippingMethodID, Items: items, Shipments: &shipments,
		PaidAt: o.PaidAt, FulfilledAt: o.FulfilledAt, CompletedAt: o.CompletedAt, CancelledAt: o.CancelledAt,
		CreatedAt: o.CreatedAt, UpdatedAt: o.UpdatedAt, Version: o.Version,
	}
	if o.BillingAddress != nil {
		b := pubAddress(*o.BillingAddress)
		out.BillingAddress = &b
	}
	return out
}

// AdmRefund 转换退款单为管理端模型。
func AdmRefund(r *paymentapp.Refund) adm.Refund {
	out := adm.Refund{
		Id: httpx.ToUUID(r.ID), RefundNumber: r.RefundNumber, OrderId: httpx.ToUUID(r.OrderID), PaymentId: httpx.ToUUID(r.PaymentID),
		Status: adm.RefundRecordStatus(r.Status), Amount: adm.Money{AmountMinor: r.AmountMinor, Currency: r.Currency},
		Reason: r.Reason, FailureReason: r.FailureReason, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, SucceededAt: r.SucceededAt,
	}
	if len(r.Allocations) > 0 {
		allocs := make([]struct {
			Amount      adm.Money          `json:"amount"`
			OrderItemId openapi_types.UUID `json:"order_item_id"`
		}, 0, len(r.Allocations))
		for _, a := range r.Allocations {
			allocs = append(allocs, struct {
				Amount      adm.Money          `json:"amount"`
				OrderItemId openapi_types.UUID `json:"order_item_id"`
			}{Amount: adm.Money{AmountMinor: a.AmountMinor, Currency: r.Currency}, OrderItemId: httpx.ToUUID(a.OrderItemID)})
		}
		out.Allocations = &allocs
	}
	return out
}

// AdminOrder 转换订单为管理端模型。
func AdminOrder(o *ordersapp.Order) adm.AdminOrder {
	items := make([]adm.AdminOrderItem, 0, len(o.Items))
	for _, it := range o.Items {
		var attrs *[]struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		}
		if len(it.Attributes) > 0 {
			list := make([]struct {
				Name  string `json:"name"`
				Value string `json:"value"`
			}, 0, len(it.Attributes))
			for _, a := range it.Attributes {
				list = append(list, struct {
					Name  string `json:"name"`
					Value string `json:"value"`
				}{Name: a.Name, Value: a.Value})
			}
			attrs = &list
		}
		items = append(items, adm.AdminOrderItem{
			Id: httpx.ToUUID(it.ID), SkuId: httpx.ToUUID(it.SkuID), ProductId: httpx.ToUUID(it.ProductID),
			ProductName: it.ProductName, SkuCode: it.SkuCode, Quantity: it.Quantity,
			UnitPrice:     adm.Money{AmountMinor: it.UnitPriceMinor, Currency: it.Currency},
			LineSubtotal:  adm.Money{AmountMinor: it.LineSubtotalMinor, Currency: it.Currency},
			DiscountTotal: adm.Money{AmountMinor: it.DiscountMinor, Currency: it.Currency},
			TaxTotal:      adm.Money{AmountMinor: it.TaxMinor, Currency: it.Currency},
			LineTotal:     adm.Money{AmountMinor: it.LineTotalMinor, Currency: it.Currency},
			Options:       admOptions(it.OptionsJSON), Attributes: attrs,
		})
	}
	payments := make([]adm.PaymentSummary, 0, len(o.Payments))
	for _, p := range o.Payments {
		payments = append(payments, adm.PaymentSummary{
			Id: httpx.ToUUID(p.ID), Provider: p.Provider, Status: adm.PaymentSummaryStatus(p.Status),
			Amount: adm.Money{AmountMinor: p.AmountMinor, Currency: p.Currency}, ExternalTxnId: p.ExternalTxnID,
			SucceededAt: p.SucceededAt, CreatedAt: p.CreatedAt,
		})
	}
	refunds := make([]adm.Refund, 0, len(o.Refunds))
	for i := range o.Refunds {
		r := o.Refunds[i]
		ref := adm.Refund{
			Id: httpx.ToUUID(r.ID), RefundNumber: r.RefundNumber, OrderId: httpx.ToUUID(r.OrderID), PaymentId: httpx.ToUUID(r.PaymentID),
			Status: adm.RefundRecordStatus(r.Status), Amount: adm.Money{AmountMinor: r.AmountMinor, Currency: r.Currency},
			Reason: r.Reason, FailureReason: r.FailureReason, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, SucceededAt: r.SucceededAt,
		}
		if len(r.Allocations) > 0 {
			allocs := make([]struct {
				Amount      adm.Money          `json:"amount"`
				OrderItemId openapi_types.UUID `json:"order_item_id"`
			}, 0, len(r.Allocations))
			for _, a := range r.Allocations {
				allocs = append(allocs, struct {
					Amount      adm.Money          `json:"amount"`
					OrderItemId openapi_types.UUID `json:"order_item_id"`
				}{Amount: adm.Money{AmountMinor: a.AmountMinor, Currency: r.Currency}, OrderItemId: httpx.ToUUID(a.OrderItemID)})
			}
			ref.Allocations = &allocs
		}
		refunds = append(refunds, ref)
	}
	history := make([]adm.StatusHistoryEntry, 0, len(o.History))
	for _, h := range o.History {
		history = append(history, adm.StatusHistoryEntry{
			Field: adm.StatusHistoryField(h.Field), From: h.From, To: h.To, Reason: strPtr(h.Reason), ChangedBy: h.ChangedBy, ChangedAt: h.ChangedAt,
		})
	}
	shipments := make([]adm.Shipment, 0, len(o.Shipments))
	for _, sh := range o.Shipments {
		shipments = append(shipments, adm.Shipment{Id: httpx.ToUUID(sh.ID), Carrier: sh.Carrier, TrackingNumber: sh.TrackingNumber, ShippedAt: sh.ShippedAt})
	}
	out := adm.AdminOrder{
		Id: httpx.ToUUID(o.ID), OrderNumber: o.OrderNumber, Email: openapi_types.Email(o.Email),
		Status: adm.OrderStatus(o.Status), PaymentStatus: adm.PaymentStatus(o.PaymentStatus),
		FulfillmentStatus: adm.FulfillmentStatus(o.FulfillmentStatus), RefundStatus: adm.RefundStatus(o.RefundStatus),
		Currency: o.Currency, Subtotal: adm.Money{AmountMinor: o.SubtotalMinor, Currency: o.Currency},
		DiscountTotal:   adm.Money{AmountMinor: o.DiscountTotalMinor, Currency: o.Currency},
		TaxTotal:        adm.Money{AmountMinor: o.TaxTotalMinor, Currency: o.Currency},
		ShippingTotal:   adm.Money{AmountMinor: o.ShippingTotalMinor, Currency: o.Currency},
		GrandTotal:      adm.Money{AmountMinor: o.GrandTotalMinor, Currency: o.Currency},
		ShippingAddress: admAddress(o.ShippingAddress), ShippingMethodId: o.ShippingMethodID,
		Items: items, Payments: payments, Refunds: refunds, StatusHistory: history, Shipments: &shipments,
		PaidAt: o.PaidAt, FulfilledAt: o.FulfilledAt, CompletedAt: o.CompletedAt, CancelledAt: o.CancelledAt,
		CreatedAt: o.CreatedAt, UpdatedAt: o.UpdatedAt, Version: o.Version,
	}
	if o.CustomerID != nil && *o.CustomerID != "" {
		u := httpx.ToUUID(*o.CustomerID)
		out.CustomerId = &u
	}
	if o.BillingAddress != nil {
		b := admAddress(*o.BillingAddress)
		out.BillingAddress = &b
	}
	return out
}

// RegisterPublicRoutes 注册公开订单与结算路由。
func (h *Handler) RegisterPublicRoutes(r chi.Router, optionalCustomer, requireCustomer func(http.Handler) http.Handler) {
	r.With(optionalCustomer).Post("/api/v1/checkout/quote", h.quote)
	r.With(optionalCustomer).Post("/api/v1/orders", h.createOrder)
	r.With(requireCustomer).Get("/api/v1/orders", h.listOrders)
	r.With(requireCustomer).Get("/api/v1/orders/{orderId}", h.getOrder)
	r.With(requireCustomer).Post("/api/v1/orders/{orderId}/cancel", h.cancelOrder)
	r.With(requireCustomer).Post("/api/v1/orders/{orderId}/confirm", h.confirmOrder)
	r.Post("/api/v1/orders/lookup", h.lookupOrder)
}

// RegisterAdminRoutes 注册管理端订单路由。
func (h *Handler) RegisterAdminRoutes(r chi.Router, require func(perm string) func(http.Handler) http.Handler) {
	r.With(require(PermOrderRead)).Get("/api/admin/v1/orders", h.adminListOrders)
	r.With(require(PermOrderRead)).Get("/api/admin/v1/orders/{orderId}", h.adminGetOrder)
	r.With(require(PermOrderWrite)).Post("/api/admin/v1/orders/{orderId}/cancel", h.adminCancelOrder)
	r.With(require(PermOrderWrite)).Post("/api/admin/v1/orders/{orderId}/shipments", h.adminShip)
	r.With(require(PermOrderRefund)).Post("/api/admin/v1/orders/{orderId}/refunds", h.adminCreateRefund)
	r.With(require(PermOrderRead)).Get("/api/admin/v1/refunds/{refundId}", h.adminGetRefund)
}

func customerIDFrom(ctx context.Context) string {
	if p, ok := authctx.FromContext(ctx); ok && p.Kind == authctx.KindCustomer {
		return p.ID
	}
	return ""
}

// quote 结算重新计价（服务端按最新价格/税率/运费计算，忽略客户端任何价格/优惠）。
func (h *Handler) quote(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req pub.CheckoutQuoteRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	custID := customerIDFrom(ctx)
	guestToken := strings.TrimSpace(r.Header.Get("X-Cart-Token"))
	view, err := h.Cart.GetOrCreate(ctx, custID, guestToken, localeFrom(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if len(view.Items) == 0 {
		httpx.WriteError(w, r, apperr.New(apperr.CodeConflictState, "cart is empty"))
		return
	}
	lines := make([]pricingapp.LineInput, 0, len(view.Items))
	priceChanged := false
	for _, it := range view.Items {
		if it.PriceChanged {
			priceChanged = true
		}
		lines = append(lines, pricingapp.LineInput{
			SkuID: it.SkuID, SkuCode: it.SkuCode, ProductName: it.ProductName, Quantity: it.Quantity,
			UnitPriceMinor: it.UnitPriceMinor, Currency: it.Currency, OptionsKey: it.OptionsKey,
		})
	}
	shipOpts, err := h.Pricing.ShippingOptions(ctx, view.Currency)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	taxBps, err := h.Pricing.TaxRateBps(ctx, strings.ToUpper(req.Address.CountryCode))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	method := ""
	if req.ShippingMethodId != nil {
		method = *req.ShippingMethodId
	}
	res, err := pricingapp.Calculate(pricingapp.CalcInput{Lines: lines, Currency: view.Currency, ShippingOptions: shipOpts, ShippingMethodID: method, TaxRateBps: taxBps})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var custPtr *string
	if custID != "" {
		custPtr = &custID
	}
	var emailPtr *string
	if req.Email != nil {
		e := string(*req.Email)
		emailPtr = &e
	}
	addr := map[string]any{
		"recipient_name": req.Address.RecipientName, "line1": req.Address.Line1, "city": req.Address.City,
		"country_code": strings.ToUpper(req.Address.CountryCode),
	}
	q := &pricingapp.Quote{
		CartID: view.ID, CustomerID: custPtr, PricingVersion: res.PricingVersion, Currency: res.Currency, Lines: res.Lines,
		ShippingOptions: shipOpts, ShippingMethodID: res.ShippingMethodID,
		SubtotalMinor: res.SubtotalMinor, DiscountTotalMinor: res.DiscountTotalMinor, TaxTotalMinor: res.TaxTotalMinor,
		ShippingTotalMinor: res.ShippingTotalMinor, GrandTotalMinor: res.GrandTotalMinor,
		Email: emailPtr, Address: addr, TaxCountryCode: strings.ToUpper(req.Address.CountryCode),
	}
	if _, err := h.Pricing.SaveQuote(ctx, q); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out := pub.CheckoutQuote{
		QuoteId: httpx.ToUUID(q.ID), Currency: res.Currency, PricingVersion: res.PricingVersion,
		Subtotal:      pub.Money{AmountMinor: res.SubtotalMinor, Currency: res.Currency},
		DiscountTotal: pub.Money{AmountMinor: res.DiscountTotalMinor, Currency: res.Currency},
		TaxTotal:      pub.Money{AmountMinor: res.TaxTotalMinor, Currency: res.Currency},
		ShippingTotal: pub.Money{AmountMinor: res.ShippingTotalMinor, Currency: res.Currency},
		GrandTotal:    pub.Money{AmountMinor: res.GrandTotalMinor, Currency: res.Currency},
		ExpiresAt:     q.ExpiresAt, PriceChanged: &priceChanged, Lines: []pub.QuoteLine{}, ShippingOptions: []pub.ShippingOption{},
	}
	for i, l := range res.Lines {
		opts := pubOptionsFromSel(view.Items[i].Options)
		out.Lines = append(out.Lines, pub.QuoteLine{
			SkuId: httpx.ToUUID(l.SkuID), SkuCode: l.SkuCode, ProductName: l.ProductName, Quantity: l.Quantity,
			UnitPrice:     pub.Money{AmountMinor: l.UnitPriceMinor, Currency: l.Currency},
			LineSubtotal:  pub.Money{AmountMinor: l.LineSubtotal, Currency: l.Currency},
			DiscountTotal: pub.Money{AmountMinor: l.DiscountMinor, Currency: l.Currency},
			TaxTotal:      pub.Money{AmountMinor: l.TaxMinor, Currency: l.Currency},
			LineTotal:     pub.Money{AmountMinor: l.LineTotalMinor, Currency: l.Currency},
			Options:       &opts,
			Adjustments:   []pub.PriceAdjustment{{Code: "tax", Label: "Tax", Amount: pub.Money{AmountMinor: l.TaxMinor, Currency: l.Currency}}},
		})
	}
	for _, o := range shipOpts {
		out.ShippingOptions = append(out.ShippingOptions, pub.ShippingOption{Id: o.ID, Label: o.Label, Amount: pub.Money{AmountMinor: o.AmountMinor, Currency: view.Currency}})
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func pubOptionsFromSel(sel []catalogapp.Selection) []pub.OptionSelection {
	out := make([]pub.OptionSelection, 0, len(sel))
	for _, s := range sel {
		o := pub.OptionSelection{OptionId: httpx.ToUUID(s.OptionID), OptionName: s.OptionName, Value: s.Value}
		if s.ValueID != nil && *s.ValueID != "" {
			u := httpx.ToUUID(*s.ValueID)
			o.ValueId = &u
		}
		out = append(out, o)
	}
	return out
}

func (h *Handler) createOrder(w http.ResponseWriter, r *http.Request) {
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var req pub.CreateOrderRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	custID := customerIDFrom(r.Context())
	guestToken := strings.TrimSpace(r.Header.Get("X-Cart-Token"))
	in := ordersapp.CreateOrderInput{
		CustomerID: custID, GuestToken: guestToken, Email: string(req.Email),
		ShippingAddress: addressFromInput(req.ShippingAddress), ShippingMethodID: req.ShippingMethodId,
		Note: req.Note, PricingVersion: req.PricingVersion, Locale: localeFrom(r),
	}
	if req.BillingAddress != nil {
		b := addressFromInput(*req.BillingAddress)
		in.BillingAddress = &b
	}
	fp := idem.Fingerprint("orders.create", custID, guestToken != "", req)
	httpx.RunIdempotent(w, r, h.Svc.D, "orders.create", key, fp, func(ctx context.Context) (int, any, error) {
		o, err := h.Svc.CreateOrder(ctx, in)
		if err != nil {
			return 0, nil, err
		}
		return http.StatusCreated, PubOrder(o), nil
	})
}

func (h *Handler) listOrders(w http.ResponseWriter, r *http.Request) {
	custID := customerIDFrom(r.Context())
	q := r.URL.Query()
	orders, next, err := h.Svc.ListForCustomer(r.Context(), custID, q.Get("status"), httpx.QueryInt(r, "limit", 20), q.Get("cursor"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	items := make([]pub.Order, 0, len(orders))
	for i := range orders {
		items = append(items, PubOrder(&orders[i]))
	}
	httpx.WriteJSON(w, http.StatusOK, pub.OrderList{Items: items, NextCursor: next})
}

func (h *Handler) getOrder(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.UUIDParam(r, "orderId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	o, err := h.Svc.GetForCustomer(r.Context(), customerIDFrom(r.Context()), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, PubOrder(o))
}

func (h *Handler) cancelOrder(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.UUIDParam(r, "orderId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var req pub.CancelOrderRequest
	if r.ContentLength > 0 {
		_ = httpx.DecodeJSON(r, &req)
	}
	custID := customerIDFrom(r.Context())
	reason := ""
	if req.Reason != nil {
		reason = *req.Reason
	}
	fp := idem.Fingerprint("orders.cancel", custID, id, reason)
	httpx.RunIdempotent(w, r, h.Svc.D, "orders.cancel", key, fp, func(ctx context.Context) (int, any, error) {
		o, err := h.Svc.CancelOrder(ctx, ordersapp.CancelInput{
			OrderID: id, Reason: reason, ActorKind: "customer", ActorID: custID,
			RequestID: httpx.RequestIDFrom(ctx), IP: httpx.ClientIPFrom(ctx),
		})
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, PubOrder(o), nil
	})
}

func (h *Handler) confirmOrder(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.UUIDParam(r, "orderId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	custID := customerIDFrom(r.Context())
	fp := idem.Fingerprint("orders.confirm", custID, id)
	httpx.RunIdempotent(w, r, h.Svc.D, "orders.confirm", key, fp, func(ctx context.Context) (int, any, error) {
		o, err := h.Svc.ConfirmReceipt(ctx, custID, id, httpx.RequestIDFrom(ctx), httpx.ClientIPFrom(ctx))
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, PubOrder(o), nil
	})
}

func (h *Handler) lookupOrder(w http.ResponseWriter, r *http.Request) {
	var req pub.OrderLookupRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	o, err := h.Svc.LookupByNumberAndEmail(r.Context(), req.OrderNumber, string(req.Email))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out := pub.OrderPublicStatus{
		OrderNumber: o.OrderNumber, Status: pub.OrderStatus(o.Status), PaymentStatus: pub.PaymentStatus(o.PaymentStatus),
		FulfillmentStatus: pub.FulfillmentStatus(o.FulfillmentStatus), Currency: o.Currency,
		GrandTotal: pub.Money{AmountMinor: o.GrandTotalMinor, Currency: o.Currency}, CreatedAt: o.CreatedAt,
	}
	for _, it := range o.Items {
		out.Items = append(out.Items, struct {
			LineTotal   pub.Money `json:"line_total"`
			ProductName string    `json:"product_name"`
			Quantity    int       `json:"quantity"`
			SkuCode     string    `json:"sku_code"`
		}{LineTotal: pub.Money{AmountMinor: it.LineTotalMinor, Currency: it.Currency}, ProductName: it.ProductName, Quantity: it.Quantity, SkuCode: it.SkuCode})
	}
	if out.Items == nil {
		out.Items = []struct {
			LineTotal   pub.Money `json:"line_total"`
			ProductName string    `json:"product_name"`
			Quantity    int       `json:"quantity"`
			SkuCode     string    `json:"sku_code"`
		}{}
	}
	shipments := make([]pub.Shipment, 0, len(o.Shipments))
	for _, sh := range o.Shipments {
		shipments = append(shipments, pub.Shipment{Id: httpx.ToUUID(sh.ID), Carrier: sh.Carrier, TrackingNumber: sh.TrackingNumber, ShippedAt: sh.ShippedAt})
	}
	out.Shipments = &shipments
	httpx.WriteJSON(w, http.StatusOK, out)
}

// ---------- 管理端 ----------

func (h *Handler) adminListOrders(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	orders, next, err := h.Svc.ListAdmin(r.Context(), q.Get("status"), q.Get("query"), httpx.QueryInt(r, "limit", 20), q.Get("cursor"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	items := make([]adm.AdminOrder, 0, len(orders))
	for i := range orders {
		items = append(items, AdminOrder(&orders[i]))
	}
	httpx.WriteJSON(w, http.StatusOK, adm.AdminOrderList{Items: items, NextCursor: next})
}

func (h *Handler) adminGetOrder(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.UUIDParam(r, "orderId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	o, err := h.Svc.GetAdminOrder(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, AdminOrder(o))
}

func (h *Handler) adminCancelOrder(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.UUIDParam(r, "orderId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var req adm.AdminCancelOrderRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	p, _ := authctx.FromContext(r.Context())
	fp := idem.Fingerprint("admin.orders.cancel", p.ID, id, req.Reason)
	httpx.RunIdempotent(w, r, h.Svc.D, "admin.orders.cancel", key, fp, func(ctx context.Context) (int, any, error) {
		o, err := h.Svc.CancelOrder(ctx, ordersapp.CancelInput{
			OrderID: id, Reason: req.Reason, ActorKind: "admin", ActorID: p.ID,
			RequestID: httpx.RequestIDFrom(ctx), IP: httpx.ClientIPFrom(ctx),
		})
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, AdminOrder(o), nil
	})
}

func (h *Handler) adminShip(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.UUIDParam(r, "orderId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var req adm.CreateShipmentRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	p, _ := authctx.FromContext(r.Context())
	var itemIDs []string
	if req.OrderItemIds != nil {
		for _, u := range *req.OrderItemIds {
			itemIDs = append(itemIDs, u.String())
		}
	}
	fp := idem.Fingerprint("admin.orders.ship", p.ID, id, req.Carrier, req.TrackingNumber, itemIDs)
	httpx.RunIdempotent(w, r, h.Svc.D, "admin.orders.ship", key, fp, func(ctx context.Context) (int, any, error) {
		o, err := h.Svc.Ship(ctx, ordersapp.ShipInput{
			OrderID: id, Carrier: req.Carrier, TrackingNumber: req.TrackingNumber, ItemIDs: itemIDs,
			ActorID: p.ID, RequestID: httpx.RequestIDFrom(ctx), IP: httpx.ClientIPFrom(ctx),
		})
		if err != nil {
			return 0, nil, err
		}
		return http.StatusCreated, AdminOrder(o), nil
	})
}

func (h *Handler) adminCreateRefund(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.UUIDParam(r, "orderId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var req adm.CreateRefundRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if strings.TrimSpace(req.Reason) == "" {
		httpx.WriteError(w, r, apperr.Required("reason"))
		return
	}
	p, _ := authctx.FromContext(r.Context())
	restock := false
	if req.Restock != nil {
		restock = *req.Restock
	}
	fp := idem.Fingerprint("admin.orders.refund", p.ID, id, req.AmountMinor, req.Currency, req.Reason, restock)
	httpx.RunIdempotent(w, r, h.Svc.D, "admin.orders.refund", key, fp, func(ctx context.Context) (int, any, error) {
		ref, err := h.Payment.CreateRefund(ctx, paymentapp.CreateRefundInput{
			OrderID: id, AmountMinor: req.AmountMinor, Currency: req.Currency, Reason: req.Reason, Restock: restock,
			IdempotencyKey: key, ActorID: p.ID, RequestID: httpx.RequestIDFrom(ctx), IP: httpx.ClientIPFrom(ctx),
		})
		if err != nil {
			return 0, nil, err
		}
		return http.StatusCreated, AdmRefund(ref), nil
	})
}

func (h *Handler) adminGetRefund(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.UUIDParam(r, "refundId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ref, err := h.Payment.GetRefund(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, AdmRefund(ref))
}

var (
	_ = chi.URLParam
	_ = tenant.FromContext
	_ = ids.Valid
)

// New 创建订单 HTTP 处理器。
func New(svc *ordersapp.Service, cart *cartapp.Service, pricing *pricingapp.Service, payment *paymentapp.Service) *Handler {
	return &Handler{Svc: svc, Cart: cart, Pricing: pricing, Payment: payment}
}
