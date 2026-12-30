// Package http 暴露身份模块的 HTTP 处理器与认证中间件（会员 / 管理员 RBAC）。
package http

import (
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	openapi_types "github.com/oapi-codegen/runtime/types"

	adm "niceshoply/api/internal/gen/contracts/adminapi"
	pub "niceshoply/api/internal/gen/contracts/publicapi"
	"niceshoply/api/internal/identity/app"
	"niceshoply/api/internal/identity/domain"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/audit"
	"niceshoply/api/internal/platform/authctx"
	"niceshoply/api/internal/platform/httpx"
	"niceshoply/api/internal/platform/tenant"
)

// Handler 身份 HTTP 处理器。
type Handler struct {
	Svc *app.Service
}

func New(svc *app.Service) *Handler { return &Handler{Svc: svc} }

func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if len(h) > 7 && strings.EqualFold(h[:7], "Bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

// RequireCustomer 中间件：要求有效会员令牌。
func (h *Handler) RequireCustomer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := bearerToken(r)
		if tok == "" {
			httpx.WriteError(w, r, apperr.New(apperr.CodeUnauthenticated, "missing bearer token"))
			return
		}
		p, err := h.Svc.VerifyAccessToken(r.Context(), tok)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		if p.Kind != authctx.KindCustomer {
			httpx.WriteError(w, r, apperr.New(apperr.CodeForbidden, "customer token required"))
			return
		}
		next.ServeHTTP(w, r.WithContext(authctx.WithPrincipal(r.Context(), p)))
	})
}

// OptionalCustomer 中间件：有令牌则校验并注入主体（无效令牌返回 401），无令牌则匿名放行。
func (h *Handler) OptionalCustomer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := bearerToken(r)
		if tok == "" {
			next.ServeHTTP(w, r)
			return
		}
		p, err := h.Svc.VerifyAccessToken(r.Context(), tok)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		if p.Kind != authctx.KindCustomer {
			httpx.WriteError(w, r, apperr.New(apperr.CodeForbidden, "customer token required"))
			return
		}
		next.ServeHTTP(w, r.WithContext(authctx.WithPrincipal(r.Context(), p)))
	})
}

// RequireAdmin 中间件：要求管理员令牌并校验权限（perm 为空表示仅需登录）。
func (h *Handler) RequireAdmin(perm string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tok := bearerToken(r)
			if tok == "" {
				httpx.WriteError(w, r, apperr.New(apperr.CodeUnauthenticated, "missing bearer token"))
				return
			}
			p, err := h.Svc.VerifyAccessToken(r.Context(), tok)
			if err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			if p.Kind != authctx.KindAdmin {
				httpx.WriteError(w, r, apperr.New(apperr.CodeForbidden, "admin token required"))
				return
			}
			if perm != "" && !p.HasPermission(perm) {
				h.recordDenied(r, p, perm)
				httpx.WriteError(w, r, apperr.New(apperr.CodeForbidden, "permission denied: "+perm))
				return
			}
			next.ServeHTTP(w, r.WithContext(authctx.WithPrincipal(r.Context(), p)))
		})
	}
}

func (h *Handler) recordDenied(r *http.Request, p authctx.Principal, perm string) {
	ctx := r.Context()
	slog.Warn("security_denied", "actor_id", p.ID, "permission", perm, "path", r.URL.Path, "request_id", httpx.RequestIDFrom(ctx))
	_ = audit.Write(ctx, h.Svc.D, audit.Entry{
		TenantID: tenant.FromContext(ctx), ActorType: audit.ActorAdmin, ActorID: p.ID,
		Action: "security.access_denied", ResourceType: "permission", ResourceID: perm,
		After: map[string]any{"path": r.URL.Path, "method": r.Method}, RequestID: httpx.RequestIDFrom(ctx), IP: httpx.ClientIPFrom(ctx),
	})
}

func tokenPairToPublic(p *domain.TokenPair) pub.TokenResponse {
	out := pub.TokenResponse{
		AccessToken: p.AccessToken, ExpiresIn: p.ExpiresIn, Scope: p.Scope,
		TokenType: pub.TokenResponseTokenType(p.TokenType),
	}
	if p.RefreshToken != "" {
		rt := p.RefreshToken
		out.RefreshToken = &rt
	}
	if p.IDToken != "" {
		it := p.IDToken
		out.IdToken = &it
	}
	return out
}

// CustomerProfile 转换会员资料为公开 API 模型。
func CustomerProfile(c *domain.Customer) pub.CustomerProfile {
	out := pub.CustomerProfile{
		Id: httpx.ToUUID(c.ID), Email: openapi_types.Email(c.Email), Name: c.Name,
		CreatedAt: c.CreatedAt, Locale: &c.Locale, Currency: &c.Currency,
	}
	if c.Phone != nil {
		out.Phone = c.Phone
	}
	u := c.UpdatedAt
	out.UpdatedAt = &u
	return out
}

// RegisterPublicRoutes 注册公开认证与 OIDC 路由（无需认证）。
func (h *Handler) RegisterPublicRoutes(r chi.Router) {
	r.Post("/api/v1/auth/register", h.register)
	r.Post("/api/v1/auth/login", h.login)
	r.Post("/api/v1/auth/refresh", h.refresh)
	r.With(h.RequireCustomer).Post("/api/v1/auth/logout", h.logout)
	r.With(h.RequireCustomer).Get("/api/v1/auth/me", h.me)

	r.Get("/.well-known/openid-configuration", h.discovery)
	r.Get("/.well-known/jwks.json", h.jwks)
	r.With(h.RequireCustomer).Get("/oauth2/authorize", h.authorize)
	r.Post("/oauth2/token", h.token)
	r.Post("/oauth2/revoke", h.revoke)
	r.Get("/oauth2/userinfo", h.userinfo)
}

// RegisterAdminRoutes 注册管理后台认证路由。
func (h *Handler) RegisterAdminRoutes(r chi.Router) {
	r.Post("/api/admin/v1/auth/login", h.adminLogin)
	r.With(h.RequireAdmin("")).Get("/api/admin/v1/auth/me", h.adminMe)
}

func (h *Handler) register(w http.ResponseWriter, r *http.Request) {
	var req pub.RegisterRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	pair, err := h.Svc.RegisterCustomer(r.Context(), string(req.Email), req.Name, req.Password)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, tokenPairToPublic(pair))
}

func (h *Handler) login(w http.ResponseWriter, r *http.Request) {
	var req pub.LoginRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	pair, err := h.Svc.LoginCustomer(r.Context(), httpx.ClientIPFrom(r.Context()), string(req.Email), req.Password)
	if err != nil {
		if ae := apperr.As(err); ae != nil && ae.Code == apperr.CodeRateLimited && len(ae.Details) > 0 {
			w.Header().Set("Retry-After", ae.Details[0].Reason)
		}
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, tokenPairToPublic(pair))
}

func (h *Handler) refresh(w http.ResponseWriter, r *http.Request) {
	var req pub.RefreshRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	pair, err := h.Svc.RefreshCustomer(r.Context(), req.RefreshToken)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, tokenPairToPublic(pair))
}

func (h *Handler) logout(w http.ResponseWriter, r *http.Request) {
	var req pub.RefreshRequest
	if r.ContentLength > 0 {
		_ = httpx.DecodeJSON(r, &req)
	}
	if err := h.Svc.Logout(r.Context(), req.RefreshToken); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) me(w http.ResponseWriter, r *http.Request) {
	p, _ := authctx.FromContext(r.Context())
	c, err := h.Svc.FindCustomerByID(r.Context(), p.ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, CustomerProfile(c))
}

func (h *Handler) discovery(w http.ResponseWriter, r *http.Request) {
	d := h.Svc.Discovery()
	out := map[string]any{
		"issuer":                                d.Issuer,
		"authorization_endpoint":                d.AuthorizationEndpoint,
		"token_endpoint":                        d.TokenEndpoint,
		"userinfo_endpoint":                     d.UserinfoEndpoint,
		"jwks_uri":                              d.JwksURI,
		"revocation_endpoint":                   d.RevocationEndpoint,
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"EdDSA"},
		"code_challenge_methods_supported":      []string{"S256"},
		"scopes_supported":                      []string{"openid", "profile", "email", "offline_access"},
		"token_endpoint_auth_methods_supported": []string{"none"},
		"claims_supported":                      []string{"sub", "iss", "aud", "exp", "iat", "email", "email_verified", "name", "locale"},
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (h *Handler) jwks(w http.ResponseWriter, r *http.Request) {
	keys, err := h.Svc.JWKS(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"keys": keys})
}

func (h *Handler) authorize(w http.ResponseWriter, r *http.Request) {
	p, _ := authctx.FromContext(r.Context())
	q := r.URL.Query()
	in := app.AuthorizeInput{
		ResponseType: q.Get("response_type"), ClientID: q.Get("client_id"), RedirectURI: q.Get("redirect_uri"),
		Scope: q.Get("scope"), State: q.Get("state"), CodeChallenge: q.Get("code_challenge"),
		CodeChallengeMethod: q.Get("code_challenge_method"), Nonce: q.Get("nonce"),
	}
	if in.ClientID == "" {
		httpx.WriteError(w, r, apperr.Required("client_id"))
		return
	}
	if in.RedirectURI == "" {
		httpx.WriteError(w, r, apperr.Required("redirect_uri"))
		return
	}
	target, err := h.Svc.Authorize(r.Context(), p.ID, in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.Header().Set("Location", target)
	w.WriteHeader(http.StatusFound)
}

func (h *Handler) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		httpx.WriteError(w, r, apperr.InvalidFormat("body", "invalid form body"))
		return
	}
	req := app.TokenRequest{
		GrantType: r.PostForm.Get("grant_type"), Code: r.PostForm.Get("code"),
		CodeVerifier: r.PostForm.Get("code_verifier"), RedirectURI: r.PostForm.Get("redirect_uri"),
		ClientID: r.PostForm.Get("client_id"), RefreshToken: r.PostForm.Get("refresh_token"),
		Scope: r.PostForm.Get("scope"),
	}
	if req.GrantType == "" {
		httpx.WriteError(w, r, apperr.Required("grant_type"))
		return
	}
	pair, err := h.Svc.Token(r.Context(), req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, tokenPairToPublic(pair))
}

func (h *Handler) revoke(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		httpx.WriteError(w, r, apperr.InvalidFormat("body", "invalid form body"))
		return
	}
	tok := r.PostForm.Get("token")
	if tok == "" {
		httpx.WriteError(w, r, apperr.Required("token"))
		return
	}
	if err := h.Svc.Revoke(r.Context(), tok); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) userinfo(w http.ResponseWriter, r *http.Request) {
	tok := bearerToken(r)
	if tok == "" {
		httpx.WriteError(w, r, apperr.New(apperr.CodeUnauthenticated, "missing bearer token"))
		return
	}
	ui, err := h.Svc.UserInfo(r.Context(), tok)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	email := openapi_types.Email(ui.Email)
	ev := ui.EmailVerified
	out := pub.UserClaims{Sub: ui.Sub, Email: &email, EmailVerified: &ev, Name: &ui.Name, Locale: &ui.Locale}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (h *Handler) adminLogin(w http.ResponseWriter, r *http.Request) {
	var req adm.LoginRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	pair, _, err := h.Svc.AdminLogin(r.Context(), httpx.ClientIPFrom(r.Context()), string(req.Email), req.Password)
	if err != nil {
		if ae := apperr.As(err); ae != nil && ae.Code == apperr.CodeRateLimited && len(ae.Details) > 0 {
			w.Header().Set("Retry-After", ae.Details[0].Reason)
		}
		httpx.WriteError(w, r, err)
		return
	}
	out := adm.TokenResponse{AccessToken: pair.AccessToken, ExpiresIn: pair.ExpiresIn, Scope: pair.Scope, TokenType: adm.TokenResponseTokenType(pair.TokenType)}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (h *Handler) adminMe(w http.ResponseWriter, r *http.Request) {
	p, _ := authctx.FromContext(r.Context())
	prof, err := h.Svc.GetAdminProfile(r.Context(), p.ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, adm.AdminProfile{
		Id: httpx.ToUUID(prof.ID), Email: openapi_types.Email(prof.Email), Name: prof.Name,
		Roles: prof.Roles, Permissions: prof.Permissions,
	})
}
