package http

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	extdomain "niceshoply/api/internal/extension/domain"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/audit"
	"niceshoply/api/internal/platform/authctx"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/httpx"
	"niceshoply/api/internal/platform/marketclient"
	"niceshoply/api/internal/platform/tenant"
)

// permThemeManage 主题管理权限码（与 identity/domain.PermThemeManage 保持一致；跨模块禁止导入 domain，故本地声明）。
const permThemeManage = "themes:manage"

// Market 列表代理校验上限（admin 契约 GET /api/admin/v1/market/listings）。
const (
	marketListingsDefaultLimit = 20
	marketListingsMaxLimit     = 100 // admin 契约 1..100；Market Public API 上限 50，超出时由 Market 返回 400 → 映射 400 VALIDATION_FAILED
	marketListingsMaxQ         = 200
)

// MarketHandler 代理 Market Public API 公开浏览（GET /api/admin/v1/market/listings，RFC-2027-008 §4.8.2）。
// 只读代理：透传 type/q/cursor/limit，不落库、不写审计；Market 不可达/未配置 → 503 MARKET_UNAVAILABLE。
type MarketHandler struct {
	DB     *db.DB
	Market *marketclient.Client
	Log    *slog.Logger
}

// NewMarketHandler 创建 Market 列表代理处理器。
func NewMarketHandler(d *db.DB, market *marketclient.Client) *MarketHandler {
	return &MarketHandler{DB: d, Market: market, Log: slog.Default()}
}

func (h *MarketHandler) logger() *slog.Logger {
	if h.Log != nil {
		return h.Log
	}
	return slog.Default()
}

// RegisterRoutes 注册 Market 代理路由。
// 权限：管理员 JWT 且具备 extensions:manage 或 themes:manage 任一权限（super_admin 由 HasPermission 放行）；
// 因此这里仅要求已认证管理员，再在处理器内做「任一权限」判定。
func (h *MarketHandler) RegisterRoutes(r chi.Router, requireAdmin func(string) func(http.Handler) http.Handler) {
	r.With(requireAdmin("")).Get("/api/admin/v1/market/listings", h.listListings)
}

// authorize 校验管理员具备 extensions:manage 或 themes:manage 任一权限；无权限时写 403 并记录安全审计。
func (h *MarketHandler) authorize(w http.ResponseWriter, r *http.Request) bool {
	ctx := r.Context()
	p, ok := authctx.FromContext(ctx)
	if !ok {
		httpx.WriteError(w, r, apperr.New(apperr.CodeUnauthenticated, "missing bearer token"))
		return false
	}
	if p.HasPermission(extdomain.PermExtensionManage) || p.HasPermission(permThemeManage) {
		return true
	}
	perm := extdomain.PermExtensionManage + "|" + permThemeManage
	h.logger().Warn("security_denied", "actor_id", p.ID, "permission", perm, "path", r.URL.Path, "request_id", httpx.RequestIDFrom(ctx))
	if h.DB != nil {
		_ = audit.Write(ctx, h.DB, audit.Entry{
			TenantID: tenant.FromContext(ctx), ActorType: audit.ActorAdmin, ActorID: p.ID,
			Action: "security.access_denied", ResourceType: "permission", ResourceID: perm,
			After: map[string]any{"path": r.URL.Path, "method": r.Method}, RequestID: httpx.RequestIDFrom(ctx), IP: httpx.ClientIPFrom(ctx),
		})
	}
	httpx.WriteError(w, r, apperr.New(apperr.CodeForbidden, "permission denied: "+extdomain.PermExtensionManage+" or "+permThemeManage))
	return false
}

type marketDeveloperJSON struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// marketListingJSON 与 admin 契约 MarketListing 逐字段一致（additionalProperties: false；latest_version 可空显式输出 null）。
type marketListingJSON struct {
	ID            string              `json:"id"`
	Type          string              `json:"type"`
	Identifier    string              `json:"identifier"`
	Name          string              `json:"name"`
	Summary       string              `json:"summary"`
	Category      string              `json:"category"`
	Developer     marketDeveloperJSON `json:"developer"`
	LatestVersion *string             `json:"latest_version"`
	CompatRange   string              `json:"compat_range"`
	License       string              `json:"license"`
	UpdatedAt     string              `json:"updated_at"`
}

type marketListingListJSON struct {
	Items      []marketListingJSON `json:"items"`
	NextCursor *string             `json:"next_cursor"`
}

func toMarketListingJSON(it marketclient.ListingSummary) marketListingJSON {
	return marketListingJSON{
		ID: it.ID, Type: it.Type, Identifier: it.Identifier, Name: it.Name, Summary: it.Summary,
		Category: it.Category, Developer: marketDeveloperJSON{ID: it.Developer.ID, Name: it.Developer.Name},
		LatestVersion: it.LatestVersion, CompatRange: it.CompatRange, License: it.License, UpdatedAt: it.UpdatedAt,
	}
}

func (h *MarketHandler) listListings(w http.ResponseWriter, r *http.Request) {
	if !h.authorize(w, r) {
		return
	}
	query := r.URL.Query()
	typ := strings.TrimSpace(query.Get("type"))
	if typ != "" && typ != "plugin" && typ != "theme" {
		httpx.WriteError(w, r, apperr.Validation("type", "must be one of plugin, theme"))
		return
	}
	kw := query.Get("q")
	if len([]rune(kw)) > marketListingsMaxQ {
		httpx.WriteError(w, r, apperr.Validation("q", "must be at most 200 characters"))
		return
	}
	limit := marketListingsDefaultLimit
	if raw := strings.TrimSpace(query.Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > marketListingsMaxLimit {
			httpx.WriteError(w, r, apperr.Validation("limit", "must be between 1 and 100"))
			return
		}
		limit = n
	}
	cursor := strings.TrimSpace(query.Get("cursor"))

	if h.Market == nil || !h.Market.Configured() {
		httpx.WriteError(w, r, apperr.MarketUnavailable("market is not configured (MARKET_BASE_URL)"))
		return
	}
	list, err := h.Market.ListListings(r.Context(), marketclient.ListQuery{Type: typ, Q: kw, Cursor: cursor, Limit: limit})
	if err != nil {
		h.writeListError(w, r, err)
		return
	}
	out := marketListingListJSON{Items: make([]marketListingJSON, 0, len(list.Items)), NextCursor: list.NextCursor}
	for _, it := range list.Items {
		out.Items = append(out.Items, toMarketListingJSON(it))
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// writeListError 映射 Market 列表代理错误（RFC-2027-008 §4.8.2）：
// Market 400 → 400 VALIDATION_FAILED；429 → 429 RATE_LIMITED；未配置/不可达/超时/5xx/非预期响应 → 503 MARKET_UNAVAILABLE。
func (h *MarketHandler) writeListError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, marketclient.ErrBadRequest):
		httpx.WriteError(w, r, apperr.New(apperr.CodeValidationFailed, "market rejected the listing query"))
	case errors.Is(err, marketclient.ErrRateLimited):
		httpx.WriteError(w, r, apperr.New(apperr.CodeRateLimited, "market rate limited the request"))
	default:
		h.logger().Warn("market_listings_proxy_unavailable", "error", err.Error())
		httpx.WriteError(w, r, apperr.MarketUnavailable("market is unavailable"))
	}
}
