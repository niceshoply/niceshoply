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

	extapp "niceshoply/api/internal/extension/app"
	"niceshoply/api/internal/extension/domain"
	adm "niceshoply/api/internal/gen/contracts/adminapi"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/httpx"
	"niceshoply/api/internal/platform/idem"
)

// PackageHandler 扩展包管理与本地 Registry 的管理端 HTTP 处理器。
type PackageHandler struct {
	Svc *extapp.PackageService
	Log *slog.Logger
}

// NewPackageHandler 创建扩展包管理 HTTP 处理器。
func NewPackageHandler(svc *extapp.PackageService) *PackageHandler {
	l := slog.Default()
	if svc != nil && svc.Log != nil {
		l = svc.Log
	}
	return &PackageHandler{Svc: svc, Log: l}
}

// RegisterPackageRoutes 注册 M2-05 扩展包管理路由（管理员 JWT；写需 extensions:install，读需 extensions:manage）。
func (h *PackageHandler) RegisterPackageRoutes(r chi.Router, requireAdmin func(string) func(http.Handler) http.Handler) {
	manage := requireAdmin(domain.PermExtensionManage)
	install := requireAdmin(domain.PermExtensionInstall)

	r.With(install).Post("/api/admin/v1/extension-packages", h.installPackage)
	r.With(install).Post("/api/admin/v1/extension-packages/upload", h.uploadPackage)
	r.With(install).Post("/api/admin/v1/extensions/{installationId}/upgrade", h.upgradeExtension)
	r.With(install).Post("/api/admin/v1/extensions/{installationId}/rollback", h.rollbackExtension)
	r.With(manage).Get("/api/admin/v1/extensions/{installationId}/versions", h.listVersions)

	r.With(manage).Get("/api/admin/v1/extension-publisher-keys", h.listPublisherKeys)
	r.With(install).Post("/api/admin/v1/extension-publisher-keys", h.createPublisherKey)
	r.With(install).Delete("/api/admin/v1/extension-publisher-keys/{keyId}", h.revokePublisherKey)
}

type packageRequestPayload struct {
	SourceType          string    `json:"source_type"`
	Path                *string   `json:"path,omitempty"`
	URL                 *string   `json:"url,omitempty"`
	Ref                 *string   `json:"ref,omitempty"`
	Subdir              *string   `json:"subdir,omitempty"`
	ID                  *string   `json:"id,omitempty"`
	Version             *string   `json:"version,omitempty"`
	MarketListingID     *string   `json:"market_listing_id,omitempty"`
	MarketVersion       *string   `json:"market_version,omitempty"`
	AllowUnsigned       *bool     `json:"allow_unsigned,omitempty"`
	Signature           *string   `json:"signature,omitempty"`
	GrantedCapabilities *[]string `json:"granted_capabilities,omitempty"`
}

func derefString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func (p packageRequestPayload) toDomain() domain.PackageRequest {
	req := domain.PackageRequest{
		SourceType:      strings.TrimSpace(p.SourceType),
		Path:            strings.TrimSpace(derefString(p.Path)),
		URL:             strings.TrimSpace(derefString(p.URL)),
		Ref:             strings.TrimSpace(derefString(p.Ref)),
		Subdir:          strings.TrimSpace(derefString(p.Subdir)),
		ID:              strings.TrimSpace(derefString(p.ID)),
		Version:         strings.TrimSpace(derefString(p.Version)),
		MarketListingID: strings.TrimSpace(derefString(p.MarketListingID)),
		MarketVersion:   strings.TrimSpace(derefString(p.MarketVersion)),
		Signature:       derefString(p.Signature),
	}
	if p.AllowUnsigned != nil {
		req.AllowUnsigned = *p.AllowUnsigned
	}
	if p.GrantedCapabilities != nil {
		req.GrantedProvided = true
		req.GrantedCapabilities = append([]string(nil), (*p.GrantedCapabilities)...)
	}
	return req
}

type adminPackageResult struct {
	Installation    adm.ExtensionInstallation `json:"installation"`
	Version         string                    `json:"version"`
	Checksum        *string                   `json:"checksum"`
	SignatureStatus string                    `json:"signature_status"`
	SignatureKeyID  *string                   `json:"signature_key_id"`
}

func toPackageResult(out *extapp.PackageOutcome) adminPackageResult {
	return adminPackageResult{
		Installation:    toAdminInstallation(out.Installation),
		Version:         out.Version,
		Checksum:        out.Checksum,
		SignatureStatus: out.SignatureStatus,
		SignatureKeyID:  out.SignatureKeyID,
	}
}

type adminPackageVersion struct {
	ID              string    `json:"id"`
	InstallationID  string    `json:"installation_id"`
	PluginID        string    `json:"plugin_id"`
	Version         string    `json:"version"`
	RuntimeType     string    `json:"runtime_type"`
	Checksum        *string   `json:"checksum"`
	SignatureStatus string    `json:"signature_status"`
	SignatureKeyID  *string   `json:"signature_key_id"`
	SourceType      string    `json:"source_type"`
	SourceRef       *string   `json:"source_ref"`
	Status          string    `json:"status"`
	CreatedAt       time.Time `json:"created_at"`
}

func toPackageVersion(v *extapp.PackageVersion) adminPackageVersion {
	return adminPackageVersion{
		ID: v.ID, InstallationID: v.InstallationID, PluginID: v.PluginID, Version: v.Version,
		RuntimeType: v.RuntimeType, Checksum: strPointer(v.Checksum), SignatureStatus: v.SignatureStatus,
		SignatureKeyID: strPointer(v.SignatureKeyID), SourceType: v.SourceType,
		SourceRef: strPointer(v.SourceRef), Status: v.Status, CreatedAt: v.CreatedAt,
	}
}

func strPointer(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

type adminPackageVersionList struct {
	Items      []adminPackageVersion `json:"items"`
	NextCursor *string               `json:"next_cursor"`
}

func (h *PackageHandler) installPackage(w http.ResponseWriter, r *http.Request) {
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var payload packageRequestPayload
	if err := decodeStrict(r, &payload); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if strings.TrimSpace(payload.SourceType) == "" {
		httpx.WriteError(w, r, apperr.Required("source_type"))
		return
	}
	req := payload.toDomain()
	fp := idem.Fingerprint("admin.ext.package.install",
		req.SourceType, req.Path, req.URL, req.Ref, req.Subdir, req.ID, req.Version,
		req.MarketListingID, req.MarketVersion,
		req.AllowUnsigned, req.Signature, req.GrantedProvided, req.GrantedCapabilities)
	if req.SourceType == domain.SourceTypeMarket {
		runMarketPackageWrite(w, r, h.Svc.D, "admin.ext.package.install", key, fp, http.StatusCreated,
			func(ctx context.Context) (*extapp.PreparedPackage, error) { return h.Svc.Resolve(ctx, req) },
			func(ctx context.Context, prepared *extapp.PreparedPackage) (*extapp.PackageOutcome, error) {
				return h.Svc.InstallPrepared(ctx, prepared, req.GrantedCapabilities, req.GrantedProvided,
					actorIDFrom(ctx), httpx.RequestIDFrom(ctx), httpx.ClientIPFrom(ctx))
			})
		return
	}
	httpx.RunIdempotent(w, r, h.Svc.D, "admin.ext.package.install", key, fp, func(ctx context.Context) (int, any, error) {
		out, err := h.Svc.Install(ctx, req, actorIDFrom(ctx), httpx.RequestIDFrom(ctx), httpx.ClientIPFrom(ctx))
		if err != nil {
			return 0, nil, err
		}
		return http.StatusCreated, toPackageResult(out), nil
	})
}

// runMarketPackageWrite 处理 source_type=market 的幂等写流程（安装/升级，RFC-2027-008 §4.8.1）：
//  1. 事务外只读检查幂等记录（已完成且同键同请求直接回放并带 Idempotency-Replayed: true）；
//  2. 事务外执行 Market 下载与校验（Resolve：外部 HTTP 不得进入数据库事务）；
//  3. 在幂等事务内完成写入并保存首次响应（失败时事务回滚，幂等占位一并回滚，可重试；失败不缓存）。
func runMarketPackageWrite(w http.ResponseWriter, r *http.Request, d *db.DB, scope, key, fingerprint string, status int,
	prepare func(ctx context.Context) (*extapp.PreparedPackage, error),
	write func(ctx context.Context, prepared *extapp.PreparedPackage) (*extapp.PackageOutcome, error)) {
	ctx := r.Context()
	rep, err := httpx.ReplayIdempotent(ctx, d, scope, key, fingerprint)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if rep != nil {
		httpx.WriteIdempotentReplay(w, rep)
		return
	}
	prepared, err := prepare(ctx)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.RunIdempotent(w, r, d, scope, key, fingerprint, func(ctx context.Context) (int, any, error) {
		out, err := write(ctx, prepared)
		if err != nil {
			return 0, nil, err
		}
		return status, toPackageResult(out), nil
	})
}

func (h *PackageHandler) uploadPackage(w http.ResponseWriter, r *http.Request) {
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, domain.PackageMaxArchiveBytes+(2<<20))
	if err := r.ParseMultipartForm(16 << 20); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			httpx.WriteError(w, r, apperr.New(apperr.CodeOutOfRange, "uploaded package too large"))
			return
		}
		httpx.WriteError(w, r, apperr.InvalidFormat("multipart/form-data", "malformed multipart body"))
		return
	}
	if r.MultipartForm != nil {
		defer func() { _ = r.MultipartForm.RemoveAll() }()
	}
	file, _, err := r.FormFile("file")
	if err != nil {
		httpx.WriteError(w, r, apperr.Required("file"))
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, domain.PackageMaxArchiveBytes+1))
	if err != nil {
		httpx.WriteError(w, r, apperr.InvalidFormat("file", "cannot read uploaded file"))
		return
	}
	if len(data) > domain.PackageMaxArchiveBytes {
		httpx.WriteError(w, r, apperr.New(apperr.CodeOutOfRange, "uploaded package too large"))
		return
	}
	signature := r.FormValue("signature")
	allowUnsigned := false
	if raw := strings.TrimSpace(r.FormValue("allow_unsigned")); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			httpx.WriteError(w, r, apperr.InvalidFormat("allow_unsigned", "must be a boolean"))
			return
		}
		allowUnsigned = v
	}
	fp := idem.Fingerprint("admin.ext.package.upload", domain.PackageChecksum(data), signature, allowUnsigned)
	httpx.RunIdempotent(w, r, h.Svc.D, "admin.ext.package.upload", key, fp, func(ctx context.Context) (int, any, error) {
		out, err := h.Svc.InstallUploadedZip(ctx, data, signature, allowUnsigned, nil, false,
			actorIDFrom(ctx), httpx.RequestIDFrom(ctx), httpx.ClientIPFrom(ctx))
		if err != nil {
			return 0, nil, err
		}
		return http.StatusCreated, toPackageResult(out), nil
	})
}

func (h *PackageHandler) upgradeExtension(w http.ResponseWriter, r *http.Request) {
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	id, err := httpx.UUIDParam(r, "installationId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var payload packageRequestPayload
	if err := decodeStrict(r, &payload); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if strings.TrimSpace(payload.SourceType) == "" {
		httpx.WriteError(w, r, apperr.Required("source_type"))
		return
	}
	req := payload.toDomain()
	fp := idem.Fingerprint("admin.ext.package.upgrade", id,
		req.SourceType, req.Path, req.URL, req.Ref, req.Subdir, req.ID, req.Version,
		req.MarketListingID, req.MarketVersion,
		req.AllowUnsigned, req.Signature, req.GrantedProvided, req.GrantedCapabilities)
	if req.SourceType == domain.SourceTypeMarket {
		runMarketPackageWrite(w, r, h.Svc.D, "admin.ext.package.upgrade", key, fp, http.StatusOK,
			func(ctx context.Context) (*extapp.PreparedPackage, error) { return h.Svc.Resolve(ctx, req) },
			func(ctx context.Context, prepared *extapp.PreparedPackage) (*extapp.PackageOutcome, error) {
				return h.Svc.UpgradePrepared(ctx, id, prepared, req.GrantedCapabilities, req.GrantedProvided,
					actorIDFrom(ctx), httpx.RequestIDFrom(ctx), httpx.ClientIPFrom(ctx))
			})
		return
	}
	httpx.RunIdempotent(w, r, h.Svc.D, "admin.ext.package.upgrade", key, fp, func(ctx context.Context) (int, any, error) {
		out, err := h.Svc.Upgrade(ctx, id, req, actorIDFrom(ctx), httpx.RequestIDFrom(ctx), httpx.ClientIPFrom(ctx))
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, toPackageResult(out), nil
	})
}

type rollbackPayload struct {
	GrantedCapabilities *[]string `json:"granted_capabilities,omitempty"`
}

func decodeOptionalStrict(r *http.Request, v any) (bool, error) {
	if r.Body == nil {
		return false, nil
	}
	body := http.MaxBytesReader(nil, r.Body, 1<<20)
	raw, err := io.ReadAll(body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return false, apperr.New(apperr.CodeOutOfRange, "request body too large")
		}
		return false, apperr.InvalidFormat("body", "cannot read body")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return false, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			field := typeErr.Field
			if field == "" {
				field = "body"
			}
			return false, apperr.InvalidFormat(field, "invalid type")
		}
		if strings.HasPrefix(err.Error(), "json: unknown field ") {
			field := strings.Trim(strings.TrimPrefix(err.Error(), "json: unknown field "), `"`)
			return false, apperr.Validation(field, "unknown field")
		}
		return false, apperr.InvalidFormat("body", "malformed JSON")
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return false, apperr.InvalidFormat("body", "malformed JSON")
	}
	return true, nil
}

func (h *PackageHandler) rollbackExtension(w http.ResponseWriter, r *http.Request) {
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	id, err := httpx.UUIDParam(r, "installationId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var payload rollbackPayload
	if _, err := decodeOptionalStrict(r, &payload); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	granted := []string(nil)
	provided := payload.GrantedCapabilities != nil
	if provided {
		granted = append([]string(nil), (*payload.GrantedCapabilities)...)
	}
	fp := idem.Fingerprint("admin.ext.package.rollback", id, provided, granted)
	httpx.RunIdempotent(w, r, h.Svc.D, "admin.ext.package.rollback", key, fp, func(ctx context.Context) (int, any, error) {
		out, err := h.Svc.Rollback(ctx, id, granted, provided, actorIDFrom(ctx), httpx.RequestIDFrom(ctx), httpx.ClientIPFrom(ctx))
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, toPackageResult(out), nil
	})
}

func (h *PackageHandler) listVersions(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.UUIDParam(r, "installationId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	limit := httpx.QueryInt(r, "limit", 20)
	cursor := strings.TrimSpace(r.URL.Query().Get("cursor"))
	items, next, err := h.Svc.ListVersions(r.Context(), id, limit, cursor)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out := adminPackageVersionList{Items: make([]adminPackageVersion, 0, len(items)), NextCursor: next}
	for _, v := range items {
		out.Items = append(out.Items, toPackageVersion(v))
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

type publisherKeyPayload struct {
	Name         string `json:"name"`
	PublicKeyPem string `json:"public_key_pem"`
}

type adminPublisherKey struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	Algorithm    string     `json:"algorithm"`
	PublicKeyPem string     `json:"public_key_pem"`
	Fingerprint  string     `json:"fingerprint"`
	Status       string     `json:"status"`
	CreatedAt    time.Time  `json:"created_at"`
	RevokedAt    *time.Time `json:"revoked_at"`
}

func toPublisherKey(k *extapp.PublisherKey) adminPublisherKey {
	return adminPublisherKey{
		ID: k.ID, Name: k.Name, Algorithm: k.Algorithm, PublicKeyPem: k.PublicKeyPEM,
		Fingerprint: k.Fingerprint, Status: k.Status, CreatedAt: k.CreatedAt, RevokedAt: k.RevokedAt,
	}
}

type adminPublisherKeyList struct {
	Items      []adminPublisherKey `json:"items"`
	NextCursor *string             `json:"next_cursor"`
}

func (h *PackageHandler) listPublisherKeys(w http.ResponseWriter, r *http.Request) {
	limit := httpx.QueryInt(r, "limit", 20)
	cursor := strings.TrimSpace(r.URL.Query().Get("cursor"))
	items, next, err := h.Svc.ListPublisherKeys(r.Context(), limit, cursor)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out := adminPublisherKeyList{Items: make([]adminPublisherKey, 0, len(items)), NextCursor: next}
	for _, k := range items {
		out.Items = append(out.Items, toPublisherKey(k))
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (h *PackageHandler) createPublisherKey(w http.ResponseWriter, r *http.Request) {
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var payload publisherKeyPayload
	if err := decodeStrict(r, &payload); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if strings.TrimSpace(payload.Name) == "" {
		httpx.WriteError(w, r, apperr.Required("name"))
		return
	}
	if strings.TrimSpace(payload.PublicKeyPem) == "" {
		httpx.WriteError(w, r, apperr.Required("public_key_pem"))
		return
	}
	fp := idem.Fingerprint("admin.ext.publisher_key.create", payload.Name, payload.PublicKeyPem)
	httpx.RunIdempotent(w, r, h.Svc.D, "admin.ext.publisher_key.create", key, fp, func(ctx context.Context) (int, any, error) {
		k, err := h.Svc.CreatePublisherKey(ctx, payload.Name, payload.PublicKeyPem, actorIDFrom(ctx), httpx.RequestIDFrom(ctx), httpx.ClientIPFrom(ctx))
		if err != nil {
			return 0, nil, err
		}
		return http.StatusCreated, toPublisherKey(k), nil
	})
}

func (h *PackageHandler) revokePublisherKey(w http.ResponseWriter, r *http.Request) {
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	id, err := httpx.UUIDParam(r, "keyId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	fp := idem.Fingerprint("admin.ext.publisher_key.revoke", id)
	httpx.RunIdempotent(w, r, h.Svc.D, "admin.ext.publisher_key.revoke", key, fp, func(ctx context.Context) (int, any, error) {
		k, err := h.Svc.RevokePublisherKey(ctx, id, actorIDFrom(ctx), httpx.RequestIDFrom(ctx), httpx.ClientIPFrom(ctx))
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, toPublisherKey(k), nil
	})
}
