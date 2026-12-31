// Package http 暴露主题管理 API（/api/admin/v1/themes*，需 themes:manage）与公开主题读取 API
// （/api/v1/theme/active、/api/v1/theme/active/assets/*）。契约见 RFC-2027-006。
package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/authctx"
	"niceshoply/api/internal/platform/httpx"
	"niceshoply/api/internal/platform/idem"
	"niceshoply/api/internal/platform/ids"
	themeapp "niceshoply/api/internal/theme/app"
	"niceshoply/api/internal/theme/domain"
)

// Handler 主题管理 HTTP 处理器。
type Handler struct {
	Svc *themeapp.Service
	Log *slog.Logger
}

// New 创建主题管理 HTTP 处理器。
func New(svc *themeapp.Service) *Handler {
	l := slog.Default()
	if svc != nil && svc.Log != nil {
		l = svc.Log
	}
	return &Handler{Svc: svc, Log: l}
}

// RegisterRoutes 注册主题管理端路由（管理员 JWT，权限 themes:manage）。
func (h *Handler) RegisterRoutes(r chi.Router, requireAdmin func(string) func(http.Handler) http.Handler) {
	mw := requireAdmin(domain.PermThemeManage)
	r.With(mw).Get("/api/admin/v1/themes", h.listThemes)
	r.With(mw).Post("/api/admin/v1/themes", h.publishTheme)
	// 从 Market 安装主题版本（RFC-2027-008 §4.8.3；不自动激活）。静态路径优先于 /themes/{themeId}。
	r.With(mw).Post("/api/admin/v1/themes/market", h.installFromMarket)
	r.With(mw).Get("/api/admin/v1/themes/state", h.getState)
	r.With(mw).Post("/api/admin/v1/themes/rollback", h.rollback)
	r.With(mw).Get("/api/admin/v1/themes/{themeId}", h.getTheme)
	r.With(mw).Post("/api/admin/v1/themes/{themeId}/preview", h.preview)
	r.With(mw).Post("/api/admin/v1/themes/{themeId}/activate", h.activate)
}

// RegisterPublicRoutes 注册公开主题读取路由（无鉴权，租户由公开路由上下文解析，参考 media）。
func (h *Handler) RegisterPublicRoutes(r chi.Router) {
	r.Get("/api/v1/theme/active", h.publicActive)
	r.Get("/api/v1/theme/active/assets/*", h.publicAsset)
}

func actorIDFrom(ctx context.Context) string {
	if p, ok := authctx.FromContext(ctx); ok {
		return p.ID
	}
	return ""
}

func decodeStrict(r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(nil, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if errors.Is(err, io.EOF) {
			return apperr.Required("body")
		}
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return apperr.New(apperr.CodeOutOfRange, "request body too large")
		}
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			field := typeErr.Field
			if field == "" {
				field = "body"
			}
			return apperr.InvalidFormat(field, "invalid type")
		}
		if strings.HasPrefix(err.Error(), "json: unknown field ") {
			field := strings.Trim(strings.TrimPrefix(err.Error(), "json: unknown field "), `"`)
			return apperr.Validation(field, "unknown field")
		}
		return apperr.InvalidFormat("body", "malformed JSON")
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return apperr.InvalidFormat("body", "malformed JSON")
	}
	return nil
}

// decodeOptionalStrict 允许空请求体；非空时严格解码 JSON。
func decodeOptionalStrict(r *http.Request, v any) error {
	if r.Body == nil {
		return nil
	}
	raw, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, 1<<20))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return apperr.New(apperr.CodeOutOfRange, "request body too large")
		}
		return apperr.InvalidFormat("body", "cannot read body")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if strings.HasPrefix(err.Error(), "json: unknown field ") {
			field := strings.Trim(strings.TrimPrefix(err.Error(), "json: unknown field "), `"`)
			return apperr.Validation(field, "unknown field")
		}
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			field := typeErr.Field
			if field == "" {
				field = "body"
			}
			return apperr.InvalidFormat(field, "invalid type")
		}
		return apperr.InvalidFormat("body", "malformed JSON")
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return apperr.InvalidFormat("body", "malformed JSON")
	}
	return nil
}

// --- 响应结构：显式输出 null 字段，与 OpenAPI 契约逐字段一致 ---

type themeSummaryJSON struct {
	ID              string    `json:"id"`
	ThemeKey        string    `json:"theme_key"`
	Name            string    `json:"name"`
	Vendor          string    `json:"vendor"`
	ActiveVersion   *string   `json:"active_version"`
	PreviousVersion *string   `json:"previous_version"`
	PreviewVersion  *string   `json:"preview_version"`
	VersionCount    int       `json:"version_count"`
	UpdatedAt       time.Time `json:"updated_at"`
}

func toThemeSummary(s themeapp.ThemeSummary) themeSummaryJSON {
	return themeSummaryJSON{
		ID: s.ID, ThemeKey: s.ThemeKey, Name: s.Name, Vendor: s.Vendor,
		ActiveVersion: s.ActiveVersion, PreviousVersion: s.PreviousVersion, PreviewVersion: s.PreviewVersion,
		VersionCount: s.VersionCount, UpdatedAt: s.UpdatedAt,
	}
}

type themeVersionJSON struct {
	ID        string    `json:"id"`
	ThemeID   string    `json:"theme_id"`
	ThemeKey  string    `json:"theme_key"`
	Version   string    `json:"version"`
	Checksum  string    `json:"checksum"`
	FileCount int       `json:"file_count"`
	SizeBytes int64     `json:"size_bytes"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy *string   `json:"created_by"`
}

func toThemeVersion(v themeapp.ThemeVersion) themeVersionJSON {
	return themeVersionJSON{
		ID: v.ID, ThemeID: v.ThemeID, ThemeKey: v.ThemeKey, Version: v.Version,
		Checksum: v.Checksum, FileCount: v.FileCount, SizeBytes: v.SizeBytes,
		CreatedAt: v.CreatedAt, CreatedBy: v.CreatedBy,
	}
}

type themePointerJSON struct {
	ThemeID      string          `json:"theme_id"`
	ThemeKey     string          `json:"theme_key"`
	Version      string          `json:"version"`
	VersionID    string          `json:"version_id"`
	Checksum     string          `json:"checksum"`
	SettingsData json.RawMessage `json:"settings_data"`
	UpdatedAt    time.Time       `json:"updated_at"`
	UpdatedBy    *string         `json:"updated_by"`
}

func toThemePointer(p *themeapp.ThemePointer) *themePointerJSON {
	if p == nil {
		return nil
	}
	settings := p.SettingsData
	if len(bytes.TrimSpace(settings)) == 0 {
		settings = json.RawMessage(`{}`)
	}
	return &themePointerJSON{
		ThemeID: p.ThemeID, ThemeKey: p.ThemeKey, Version: p.Version, VersionID: p.VersionID,
		Checksum: p.Checksum, SettingsData: settings, UpdatedAt: p.UpdatedAt, UpdatedBy: p.UpdatedBy,
	}
}

type themePointersJSON struct {
	Active   *themePointerJSON `json:"active"`
	Previous *themePointerJSON `json:"previous"`
	Preview  *themePointerJSON `json:"preview"`
}

func toThemePointers(p themeapp.ThemePointers) themePointersJSON {
	return themePointersJSON{
		Active: toThemePointer(p.Active), Previous: toThemePointer(p.Previous), Preview: toThemePointer(p.Preview),
	}
}

type themeListJSON struct {
	Items      []themeSummaryJSON `json:"items"`
	NextCursor *string            `json:"next_cursor"`
}

type themeDetailJSON struct {
	Theme    themeSummaryJSON   `json:"theme"`
	Versions []themeVersionJSON `json:"versions"`
	Pointers themePointersJSON  `json:"pointers"`
}

// --- 管理端处理器 ---

func (h *Handler) listThemes(w http.ResponseWriter, r *http.Request) {
	limit := httpx.QueryInt(r, "limit", 20)
	cursor := strings.TrimSpace(r.URL.Query().Get("cursor"))
	items, next, err := h.Svc.List(r.Context(), limit, cursor)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out := themeListJSON{Items: make([]themeSummaryJSON, 0, len(items)), NextCursor: next}
	for _, it := range items {
		out.Items = append(out.Items, toThemeSummary(it))
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (h *Handler) getState(w http.ResponseWriter, r *http.Request) {
	pointers, err := h.Svc.State(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, toThemePointers(*pointers))
}

func (h *Handler) getTheme(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.UUIDParam(r, "themeId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	detail, err := h.Svc.Get(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out := themeDetailJSON{
		Theme:    toThemeSummary(detail.Theme),
		Versions: make([]themeVersionJSON, 0, len(detail.Versions)),
		Pointers: toThemePointers(detail.Pointers),
	}
	for _, v := range detail.Versions {
		out.Versions = append(out.Versions, toThemeVersion(v))
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (h *Handler) publishTheme(w http.ResponseWriter, r *http.Request) {
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, domain.MaxUploadBytes+(1<<20))
	mr, err := r.MultipartReader()
	if err != nil {
		httpx.WriteError(w, r, apperr.Validation("file", "multipart/form-data with file field is required"))
		return
	}
	var data []byte
	found := false
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				httpx.WriteError(w, r, apperr.Validation("file", "uploaded theme package too large"))
				return
			}
			httpx.WriteError(w, r, apperr.Validation("file", "malformed multipart body"))
			return
		}
		if part.FormName() != "file" {
			_ = part.Close()
			continue
		}
		buf, readErr := io.ReadAll(io.LimitReader(part, domain.MaxUploadBytes+1))
		_ = part.Close()
		if readErr != nil {
			var maxErr *http.MaxBytesError
			if errors.As(readErr, &maxErr) {
				httpx.WriteError(w, r, apperr.Validation("file", "uploaded theme package too large"))
				return
			}
			httpx.WriteError(w, r, apperr.InvalidFormat("file", "cannot read uploaded file"))
			return
		}
		found = true
		if len(buf) > domain.MaxUploadBytes {
			httpx.WriteError(w, r, apperr.Validation("file", "uploaded theme package too large"))
			return
		}
		data = buf
		break
	}
	if !found {
		httpx.WriteError(w, r, apperr.Required("file"))
		return
	}
	fp := idem.Fingerprint("admin.theme.publish", domain.SHA256Hex(data))
	httpx.RunIdempotent(w, r, h.Svc.D, "admin.theme.publish", key, fp, func(ctx context.Context) (int, any, error) {
		out, err := h.Svc.Publish(ctx, data, actorIDFrom(ctx), httpx.RequestIDFrom(ctx), httpx.ClientIPFrom(ctx))
		if err != nil {
			return 0, nil, err
		}
		status := http.StatusOK
		if out.Created {
			status = http.StatusCreated
		}
		return status, toThemeVersion(out.Version), nil
	})
}

type marketInstallPayload struct {
	MarketListingID string `json:"market_listing_id"`
	Version         string `json:"version"`
}

// installFromMarket 从 Market 安装主题版本（POST /api/admin/v1/themes/market，RFC-2027-008 §4.8.3）：
//   - 201 首次写入主题版本库（不自动激活，需再调用 activate/preview）；200 同 theme_key+version 且规范化 checksum 相同幂等；
//   - 400 VALIDATION_FAILED（缺字段/非法 UUID/非法 SemVer/主题包静态校验失败）；404 MARKET_LISTING_NOT_FOUND；
//   - 409 THEME_CHECKSUM_MISMATCH / CONFLICT_DUPLICATE / CONFLICT_IDEMPOTENCY；503 MARKET_UNAVAILABLE / THEME_STORAGE_UNAVAILABLE。
//
// 幂等与事务边界：事务外只读检查幂等记录（命中即回放）→ 事务外执行 Market 下载与 checksum 校验
// （FetchMarketTheme，外部 HTTP 不进入数据库事务）→ 幂等事务内发布并保存首次响应。
func (h *Handler) installFromMarket(w http.ResponseWriter, r *http.Request) {
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var payload marketInstallPayload
	if err := decodeStrict(r, &payload); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	rawListingID := strings.TrimSpace(payload.MarketListingID)
	if rawListingID == "" {
		httpx.WriteError(w, r, apperr.Required("market_listing_id"))
		return
	}
	listingID := ids.Normalize(rawListingID)
	if listingID == "" {
		httpx.WriteError(w, r, apperr.InvalidFormat("market_listing_id", "must be a UUID"))
		return
	}
	version := strings.TrimSpace(payload.Version)
	if version == "" {
		httpx.WriteError(w, r, apperr.Required("version"))
		return
	}
	if !domain.ValidSemVer(version) {
		httpx.WriteError(w, r, apperr.Validation("version", "must be a valid SemVer"))
		return
	}
	scope := "admin.theme.market_install"
	fp := idem.Fingerprint(scope, listingID, version)
	ctx := r.Context()
	rep, err := httpx.ReplayIdempotent(ctx, h.Svc.D, scope, key, fp)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if rep != nil {
		httpx.WriteIdempotentReplay(w, rep)
		return
	}
	// 外部 HTTP 下载与 checksum 校验在数据库事务外完成；失败不写幂等记录、不产生任何本地状态。
	pkg, err := h.Svc.FetchMarketTheme(ctx, listingID, version)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.RunIdempotent(w, r, h.Svc.D, scope, key, fp, func(ctx context.Context) (int, any, error) {
		out, err := h.Svc.PublishMarketTheme(ctx, pkg, actorIDFrom(ctx), httpx.RequestIDFrom(ctx), httpx.ClientIPFrom(ctx))
		if err != nil {
			return 0, nil, err
		}
		status := http.StatusOK
		if out.Created {
			status = http.StatusCreated
		}
		return status, toThemeVersion(out.Version), nil
	})
}

type versionRequestPayload struct {
	Version      string          `json:"version"`
	SettingsData json.RawMessage `json:"settings_data,omitempty"`
}

func (h *Handler) preview(w http.ResponseWriter, r *http.Request) {
	h.versionAction(w, r, "preview")
}

func (h *Handler) activate(w http.ResponseWriter, r *http.Request) {
	h.versionAction(w, r, "activate")
}

func (h *Handler) versionAction(w http.ResponseWriter, r *http.Request, action string) {
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	id, err := httpx.UUIDParam(r, "themeId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var payload versionRequestPayload
	if err := decodeStrict(r, &payload); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	version := strings.TrimSpace(payload.Version)
	if version == "" {
		httpx.WriteError(w, r, apperr.Required("version"))
		return
	}
	scope := "admin.theme." + action
	fp := idem.Fingerprint(scope, id, version, string(bytes.TrimSpace(payload.SettingsData)))
	httpx.RunIdempotent(w, r, h.Svc.D, scope, key, fp, func(ctx context.Context) (int, any, error) {
		var pointers *themeapp.ThemePointers
		var err error
		if action == "preview" {
			pointers, err = h.Svc.Preview(ctx, id, version, payload.SettingsData, actorIDFrom(ctx), httpx.RequestIDFrom(ctx), httpx.ClientIPFrom(ctx))
		} else {
			pointers, err = h.Svc.Activate(ctx, id, version, payload.SettingsData, actorIDFrom(ctx), httpx.RequestIDFrom(ctx), httpx.ClientIPFrom(ctx))
		}
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, toThemePointers(*pointers), nil
	})
}

type rollbackPayload struct {
	SettingsData json.RawMessage `json:"settings_data,omitempty"`
}

func (h *Handler) rollback(w http.ResponseWriter, r *http.Request) {
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var payload rollbackPayload
	if err := decodeOptionalStrict(r, &payload); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	fp := idem.Fingerprint("admin.theme.rollback", string(bytes.TrimSpace(payload.SettingsData)))
	httpx.RunIdempotent(w, r, h.Svc.D, "admin.theme.rollback", key, fp, func(ctx context.Context) (int, any, error) {
		pointers, err := h.Svc.Rollback(ctx, payload.SettingsData, actorIDFrom(ctx), httpx.RequestIDFrom(ctx), httpx.ClientIPFrom(ctx))
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, toThemePointers(*pointers), nil
	})
}

// --- 公开读取处理器 ---

type publicAssetJSON struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
	URL       string `json:"url"`
}

type activeThemeJSON struct {
	ThemeKey       string            `json:"theme_key"`
	Version        string            `json:"version"`
	Checksum       string            `json:"checksum"`
	Manifest       any               `json:"manifest"`
	SettingsSchema any               `json:"settings_schema"`
	SettingsData   json.RawMessage   `json:"settings_data"`
	Templates      map[string]any    `json:"templates"`
	Locales        map[string]any    `json:"locales"`
	Assets         []publicAssetJSON `json:"assets"`
}

func (h *Handler) publicActive(w http.ResponseWriter, r *http.Request) {
	out, err := h.Svc.PublicActive(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	resp := activeThemeJSON{
		ThemeKey: out.ThemeKey, Version: out.Version, Checksum: out.Checksum,
		Manifest: out.Manifest, SettingsSchema: out.SettingsSchema, SettingsData: out.SettingsData,
		Templates: out.Templates, Locales: out.Locales,
		Assets: make([]publicAssetJSON, 0, len(out.Assets)),
	}
	if resp.Templates == nil {
		resp.Templates = map[string]any{}
	}
	if resp.Locales == nil {
		resp.Locales = map[string]any{}
	}
	for _, a := range out.Assets {
		resp.Assets = append(resp.Assets, publicAssetJSON{Path: a.Path, SizeBytes: a.SizeBytes, SHA256: a.SHA256, URL: a.URL})
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}

func (h *Handler) publicAsset(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(chi.URLParam(r, "*"), "/")
	asset, err := h.Svc.PublicAsset(r.Context(), rel)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	etag := `"` + asset.SHA256 + `"`
	hdr := w.Header()
	hdr.Set("Content-Type", asset.ContentType)
	hdr.Set("Content-Length", strconv.Itoa(len(asset.Data)))
	hdr.Set("ETag", etag)
	hdr.Set("Cache-Control", "public, max-age=31536000, immutable")
	hdr.Set("X-Content-Type-Options", "nosniff")
	if inm := r.Header.Get("If-None-Match"); inm != "" {
		for _, part := range strings.Split(inm, ",") {
			tag := strings.TrimSpace(part)
			tag = strings.TrimPrefix(tag, "W/")
			if tag == "*" || tag == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(asset.Data)
}
