// Package http 暴露支付模块公开 HTTP 处理器：创建/查询支付意图、支付回调（验签 + 幂等）。
package http

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	pub "niceshoply/api/internal/gen/contracts/publicapi"
	paymentapp "niceshoply/api/internal/payment/app"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/authctx"
	"niceshoply/api/internal/platform/httpx"
	"niceshoply/api/internal/platform/idem"
)

// Handler 支付 HTTP 处理器。
type Handler struct {
	Svc *paymentapp.Service
}

// RegisterPublicRoutes 注册支付公开路由。
func (h *Handler) RegisterPublicRoutes(r chi.Router, optionalCustomer func(http.Handler) http.Handler) {
	r.With(optionalCustomer).Post("/api/v1/orders/{orderId}/payments", h.createPayment)
	r.With(optionalCustomer).Get("/api/v1/payments/{paymentId}", h.getPayment)
	r.Post("/api/v1/payments/callbacks/{provider}", h.callback)
}

func customerID(r *http.Request) string {
	if p, ok := authctx.FromContext(r.Context()); ok && p.Kind == authctx.KindCustomer {
		return p.ID
	}
	return ""
}

func toPubPayment(p *paymentapp.Payment) pub.Payment {
	out := pub.Payment{
		Id: httpx.ToUUID(p.ID), OrderId: httpx.ToUUID(p.OrderID), Provider: p.Provider,
		Status:      pub.PaymentIntentStatus(p.Status),
		Amount:      pub.Money{AmountMinor: p.AmountMinor, Currency: p.Currency},
		RedirectUrl: p.RedirectURL, FailureReason: p.FailureReason, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt, SucceededAt: p.SucceededAt,
	}
	if len(p.ClientParams) > 0 {
		m := p.ClientParams
		out.ClientParams = &m
	}
	return out
}

func (h *Handler) createPayment(w http.ResponseWriter, r *http.Request) {
	orderID, err := httpx.UUIDParam(r, "orderId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var req pub.CreatePaymentRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	provider := ""
	if req.Provider != nil {
		provider = *req.Provider
	}
	custID := customerID(r)
	fp := idem.Fingerprint("payments.create", custID, orderID, provider, req.ReturnUrl)
	httpx.RunIdempotent(w, r, h.Svc.D, "payments.create", key, fp, func(ctx context.Context) (int, any, error) {
		p, err := h.Svc.CreatePayment(ctx, orderID, custID, provider, req.ReturnUrl, key, httpx.RequestIDFrom(ctx), httpx.ClientIPFrom(ctx))
		if err != nil {
			return 0, nil, err
		}
		return http.StatusCreated, toPubPayment(p), nil
	})
}

func (h *Handler) getPayment(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.UUIDParam(r, "paymentId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	p, err := h.Svc.GetPayment(r.Context(), id, customerID(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, toPubPayment(p))
}

// callback 支付网关回调：原始请求体验签（X-Sandbox-Timestamp + X-Sandbox-Signature），
// 事件 ID 幂等，金额/币种/订单归属校验；重复回调返回 200 且不重复入账。
func (h *Handler) callback(w http.ResponseWriter, r *http.Request) {
	provider := chi.URLParam(r, "provider")
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		httpx.WriteError(w, r, apperr.InvalidFormat("body", "cannot read body"))
		return
	}
	tsStr := strings.TrimSpace(r.Header.Get("X-Sandbox-Timestamp"))
	sig := strings.TrimSpace(r.Header.Get("X-Sandbox-Signature"))
	if len(tsStr) != 10 || sig == "" {
		httpx.WriteError(w, r, apperr.New(apperr.CodeUnauthenticated, "missing or invalid callback signature headers"))
		return
	}
	ts, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil {
		httpx.WriteError(w, r, apperr.New(apperr.CodeUnauthenticated, "invalid callback timestamp"))
		return
	}
	var evt paymentapp.CallbackEvent
	if err := json.Unmarshal(raw, &evt); err != nil {
		httpx.WriteError(w, r, apperr.InvalidFormat("body", "malformed JSON"))
		return
	}
	res, err := h.Svc.HandleCallback(r.Context(), provider, ts, sig, raw, evt, time.Now().UTC(), httpx.ClientIPFrom(r.Context()))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, pub.PaymentCallbackAck{Received: res.Received, Duplicate: res.Duplicate})
}

// New 创建支付 HTTP 处理器。
func New(svc *paymentapp.Service) *Handler { return &Handler{Svc: svc} }
