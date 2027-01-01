// Package http 暴露扩展宿主的 HTTP 处理器：
// 管理端扩展安装生命周期（/api/admin/v1/extensions*）、Remote App OAuth 授权与令牌、
// 扩展数据 API KV/Records/对象存储预签名（/api/ext/v1/*）。扩展令牌的租户上下文只来自令牌绑定行。
package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	extapp "niceshoply/api/internal/extension/app"
	"niceshoply/api/internal/extension/domain"
	adm "niceshoply/api/internal/gen/contracts/adminapi"
	extapi "niceshoply/api/internal/gen/contracts/extensionapi"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/audit"
	"niceshoply/api/internal/platform/authctx"
	"niceshoply/api/internal/platform/httpx"
	"niceshoply/api/internal/platform/idem"
	"niceshoply/api/internal/platform/tenant"
)

// Handler 扩展宿主 HTTP 处理器。
type Handler struct {
	Svc *extapp.Service
	Log *slog.Logger
}

// New 创建扩展宿主 HTTP 处理器。
func New(svc *extapp.Service) *Handler {
	l := slog.Default()
	if svc != nil && svc.Log != nil {
		l = svc.Log
	}
	return &Handler{Svc: svc, Log: l}
}

func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if len(h) > 7 && strings.EqualFold(h[:7], "Bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

func actorIDFrom(ctx context.Context) string {
	if p, ok := authctx.FromContext(ctx); ok {
		return p.ID
	}
	return ""
}

// decodeStrict 严格解码 JSON（拒绝未知字段与尾随内容，限制 1MiB）。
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

// RegisterAdminRoutes 注册扩展宿主的管理端路由：
//   - /api/admin/v1/extensions*（管理员扩展生命周期）
//   - /api/ext/v1/oauth/authorize（管理员批准 Remote App 授权，需 extensions:install）
func (h *Handler) RegisterAdminRoutes(r chi.Router, requireAdmin func(string) func(http.Handler) http.Handler) {
	manage := requireAdmin(domain.PermExtensionManage)
	install := requireAdmin(domain.PermExtensionInstall)

	r.With(manage).Get("/api/admin/v1/extensions", h.adminList)
	r.With(install).Post("/api/admin/v1/extensions", h.adminInstall)
	r.With(manage).Get("/api/admin/v1/extensions/{installationId}", h.adminGet)
	r.With(manage).Post("/api/admin/v1/extensions/{installationId}/enable", h.adminEnable)
	r.With(manage).Post("/api/admin/v1/extensions/{installationId}/disable", h.adminDisable)
	r.With(manage).Delete("/api/admin/v1/extensions/{installationId}", h.adminUninstall)

	r.With(install).Post("/api/ext/v1/oauth/authorize", h.oauthAuthorize)
}

// RegisterRoutes 注册扩展 API 路由（/api/ext/v1/*）：OAuth token/revoke、installation 读取、
// KV / Records / 对象存储（presign-upload、presign-download、DELETE）数据 API。
// objects 端点均要求 storage:object scope；slot-session 与 theme-block-session 由 RegisterSlotRoutes 注册。
func (h *Handler) RegisterRoutes(r chi.Router, requireAdmin func(string) func(http.Handler) http.Handler) {
	// 管理员或扩展自身令牌均可调用（按 token 前缀区分：nsat_ 为扩展 access token）。
	extOrAdmin := func(perm string) func(http.Handler) http.Handler {
		admin := requireAdmin(perm)
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				tok := bearerToken(r)
				if strings.HasPrefix(tok, domain.PrefixAccessToken) {
					h.requireExtension(next).ServeHTTP(w, r)
					return
				}
				admin(next).ServeHTTP(w, r)
			})
		}
	}
	kv := func(next http.Handler) http.Handler {
		return h.requireExtension(h.requireScope(domain.ScopeStorageKV)(next))
	}
	records := func(next http.Handler) http.Handler {
		return h.requireExtension(h.requireScope(domain.ScopeStorageRecords)(next))
	}
	objects := func(next http.Handler) http.Handler {
		return h.requireExtension(h.requireScope(domain.ScopeStorageObject)(next))
	}

	r.Post("/api/ext/v1/oauth/token", h.oauthToken)
	r.With(extOrAdmin(domain.PermExtensionManage)).Post("/api/ext/v1/oauth/revoke", h.oauthRevoke)
	r.With(extOrAdmin(domain.PermExtensionManage)).Get("/api/ext/v1/installations/{installationId}", h.getInstallation)

	r.With(kv).Get("/api/ext/v1/data/kv", h.listKV)
	r.With(kv).Get("/api/ext/v1/data/kv/{key}", h.getKV)
	r.With(kv).Put("/api/ext/v1/data/kv/{key}", h.putKV)
	r.With(kv).Delete("/api/ext/v1/data/kv/{key}", h.deleteKV)

	r.With(records).Get("/api/ext/v1/data/records/{collection}", h.listRecords)
	r.With(records).Post("/api/ext/v1/data/records/{collection}", h.createRecord)
	r.With(records).Get("/api/ext/v1/data/records/{collection}/{recordId}", h.getRecord)
	r.With(records).Patch("/api/ext/v1/data/records/{collection}/{recordId}", h.updateRecord)
	r.With(records).Delete("/api/ext/v1/data/records/{collection}/{recordId}", h.deleteRecord)

	r.With(objects).Post("/api/ext/v1/data/objects/presign-upload", h.presignObjectUpload)
	r.With(objects).Post("/api/ext/v1/data/objects/presign-download", h.presignObjectDownload)
	r.With(objects).Delete("/api/ext/v1/data/objects", h.deleteObject)
}

// requireExtension 扩展 access token 鉴权中间件。
func (h *Handler) requireExtension(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := bearerToken(r)
		if tok == "" {
			httpx.WriteError(w, r, apperr.New(apperr.CodeUnauthenticated, "missing bearer token"))
			return
		}
		tc, err := h.Svc.AuthenticateAccessToken(r.Context(), tok)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		ctx := tenant.WithTenant(r.Context(), tc.TenantID)
		ctx = extapp.WithTokenContext(ctx, *tc)
		ctx = authctx.WithPrincipal(ctx, authctx.Principal{
			Kind:     audit.ActorPlugin,
			ID:       tc.InstallationID,
			ClientID: tc.PluginID,
			Scopes:   tc.Scopes,
		})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// requireScope 校验扩展令牌是否具备指定 scope；缺失 403 AUTH_INSUFFICIENT_SCOPE + 安全日志 + 审计。
func (h *Handler) requireScope(scope string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tc, ok := extapp.TokenContextFrom(r.Context())
			if !ok {
				httpx.WriteError(w, r, apperr.New(apperr.CodeUnauthenticated, "extension token required"))
				return
			}
			if !domain.HasScope(tc.Scopes, scope) {
				h.recordScopeDenied(r, tc, scope)
				httpx.WriteError(w, r, apperr.New(apperr.CodeInsufficientScope, "missing required scope: "+scope))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func (h *Handler) recordScopeDenied(r *http.Request, tc extapp.TokenContext, scope string) {
	ctx := r.Context()
	h.Log.Warn("extension_scope_denied",
		"tenant_id", tc.TenantID,
		"installation_id", tc.InstallationID,
		"plugin_id", tc.PluginID,
		"required_scope", scope,
		"path", r.URL.Path,
		"request_id", httpx.RequestIDFrom(ctx),
	)
	_ = audit.Write(ctx, h.Svc.D, audit.Entry{
		TenantID:     tc.TenantID,
		ActorType:    audit.ActorPlugin,
		ActorID:      tc.InstallationID,
		Action:       "security.access_denied",
		ResourceType: "extension_scope",
		ResourceID:   tc.InstallationID,
		After:        map[string]any{"scope": scope, "path": r.URL.Path, "method": r.Method},
		RequestID:    httpx.RequestIDFrom(ctx),
		IP:           httpx.ClientIPFrom(ctx),
	})
}

// ---- 管理端：扩展生命周期 ----

type adminInstallationList struct {
	Items      []adm.ExtensionInstallation `json:"items"`
	NextCursor *string                     `json:"next_cursor"`
}

func toAdminInstallation(i *extapp.Installation) adm.ExtensionInstallation {
	caps := append([]string{}, i.Capabilities...)
	granted := append([]string{}, i.GrantedCapabilities...)
	return adm.ExtensionInstallation{
		Id:                  httpx.ToUUID(i.ID),
		PluginId:            i.PluginID,
		Name:                i.Name,
		Version:             i.Version,
		RuntimeType:         adm.ExtensionInstallationRuntimeType(i.RuntimeType),
		Status:              adm.ExtensionInstallationStatus(i.Status),
		Capabilities:        caps,
		GrantedCapabilities: granted,
		DataDisposition:     adm.ExtensionInstallationDataDisposition(i.DataDisposition),
		Source:              i.Source,
		InstalledAt:         i.InstalledAt,
		UpdatedAt:           i.UpdatedAt,
		EnabledAt:           i.EnabledAt,
		DisabledAt:          i.DisabledAt,
		UninstalledAt:       i.UninstalledAt,
	}
}

func (h *Handler) adminList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	status := strings.TrimSpace(q.Get("status"))
	limit := httpx.QueryInt(r, "limit", 20)
	cursor := strings.TrimSpace(q.Get("cursor"))
	list, next, err := h.Svc.List(r.Context(), status, limit, cursor)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	items := make([]adm.ExtensionInstallation, 0, len(list))
	for _, inst := range list {
		items = append(items, toAdminInstallation(inst))
	}
	httpx.WriteJSON(w, http.StatusOK, adminInstallationList{Items: items, NextCursor: next})
}

func (h *Handler) adminInstall(w http.ResponseWriter, r *http.Request) {
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var req adm.ExtensionInstallRequest
	if err := decodeStrict(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if req.Manifest == nil {
		httpx.WriteError(w, r, apperr.Required("manifest"))
		return
	}
	manifestRaw, err := json.Marshal(req.Manifest)
	if err != nil {
		httpx.WriteError(w, r, apperr.InvalidFormat("manifest", "must be a JSON object"))
		return
	}
	source := ""
	if req.Source != nil {
		source = *req.Source
	}
	var granted []string
	grantedProvided := req.GrantedCapabilities != nil
	if grantedProvided {
		granted = *req.GrantedCapabilities
	}
	fp := idem.Fingerprint("admin.extensions.install", string(manifestRaw), source, grantedProvided, granted)
	httpx.RunIdempotent(w, r, h.Svc.D, "admin.ext.install", key, fp, func(ctx context.Context) (int, any, error) {
		inst, err := h.Svc.Install(ctx, extapp.InstallInput{
			ManifestRaw:         manifestRaw,
			Source:              source,
			GrantedCapabilities: granted,
			ActorID:             actorIDFrom(ctx),
			RequestID:           httpx.RequestIDFrom(ctx),
			IP:                  httpx.ClientIPFrom(ctx),
		})
		if err != nil {
			return 0, nil, err
		}
		return http.StatusCreated, toAdminInstallation(inst), nil
	})
}

func (h *Handler) adminGet(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.UUIDParam(r, "installationId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	inst, err := h.Svc.Get(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, toAdminInstallation(inst))
}

func (h *Handler) adminEnable(w http.ResponseWriter, r *http.Request) {
	h.adminTransition(w, r, "enable", func(ctx context.Context, id string) (*extapp.Installation, error) {
		return h.Svc.Enable(ctx, id, actorIDFrom(ctx), httpx.RequestIDFrom(ctx), httpx.ClientIPFrom(ctx))
	})
}

func (h *Handler) adminDisable(w http.ResponseWriter, r *http.Request) {
	h.adminTransition(w, r, "disable", func(ctx context.Context, id string) (*extapp.Installation, error) {
		return h.Svc.Disable(ctx, id, actorIDFrom(ctx), httpx.RequestIDFrom(ctx), httpx.ClientIPFrom(ctx))
	})
}

func (h *Handler) adminUninstall(w http.ResponseWriter, r *http.Request) {
	h.adminTransition(w, r, "uninstall", func(ctx context.Context, id string) (*extapp.Installation, error) {
		return h.Svc.Uninstall(ctx, id, actorIDFrom(ctx), httpx.RequestIDFrom(ctx), httpx.ClientIPFrom(ctx))
	})
}

func (h *Handler) adminTransition(w http.ResponseWriter, r *http.Request, action string, fn func(ctx context.Context, id string) (*extapp.Installation, error)) {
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
	fp := idem.Fingerprint("admin.extensions."+action, id)
	httpx.RunIdempotent(w, r, h.Svc.D, "admin.ext."+action+":"+id, key, fp, func(ctx context.Context) (int, any, error) {
		inst, err := fn(ctx, id)
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, toAdminInstallation(inst), nil
	})
}

// ---- 扩展 API：OAuth ----

func (h *Handler) oauthAuthorize(w http.ResponseWriter, r *http.Request) {
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var req extapi.OAuthAuthorizeRequest
	if err := decodeStrict(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	fp := idem.Fingerprint("ext.oauth.authorize", req.PluginId, req.RedirectUri, req.Scope, req.State, req.CodeChallenge, string(req.CodeChallengeMethod))
	httpx.RunIdempotent(w, r, h.Svc.D, "ext.oauth.authorize", key, fp, func(ctx context.Context) (int, any, error) {
		res, err := h.Svc.Authorize(ctx, extapp.AuthorizeInput{
			PluginID:            req.PluginId,
			RedirectURI:         req.RedirectUri,
			Scope:               req.Scope,
			State:               req.State,
			CodeChallenge:       req.CodeChallenge,
			CodeChallengeMethod: string(req.CodeChallengeMethod),
			ActorID:             actorIDFrom(ctx),
			RequestID:           httpx.RequestIDFrom(ctx),
			IP:                  httpx.ClientIPFrom(ctx),
		})
		if err != nil {
			return 0, nil, err
		}
		return http.StatusCreated, extapi.OAuthAuthorizeResponse{
			Code:       res.Code,
			RedirectTo: res.RedirectTo,
			ExpiresIn:  res.ExpiresIn,
		}, nil
	})
}

func (h *Handler) oauthToken(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(nil, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil {
		httpx.WriteError(w, r, apperr.InvalidFormat("body", "malformed form data"))
		return
	}
	grantType := strings.TrimSpace(r.PostFormValue("grant_type"))
	if grantType == "" {
		httpx.WriteError(w, r, apperr.Required("grant_type"))
		return
	}
	if grantType != "authorization_code" && grantType != "refresh_token" {
		httpx.WriteError(w, r, apperr.Validation("grant_type", "must be authorization_code or refresh_token"))
		return
	}
	pair, err := h.Svc.ExchangeToken(r.Context(), extapp.TokenInput{
		GrantType:    grantType,
		ClientID:     strings.TrimSpace(r.PostFormValue("client_id")),
		Code:         strings.TrimSpace(r.PostFormValue("code")),
		RedirectURI:  strings.TrimSpace(r.PostFormValue("redirect_uri")),
		CodeVerifier: strings.TrimSpace(r.PostFormValue("code_verifier")),
		RefreshToken: strings.TrimSpace(r.PostFormValue("refresh_token")),
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	refresh := pair.RefreshToken
	httpx.WriteJSON(w, http.StatusOK, extapi.ExtensionTokenResponse{
		AccessToken:  pair.AccessToken,
		TokenType:    extapi.Bearer,
		ExpiresIn:    pair.ExpiresIn,
		RefreshToken: &refresh,
		Scope:        pair.Scope,
	})
}

type revokeRequest struct {
	Token string `json:"token"`
}

func (h *Handler) oauthRevoke(w http.ResponseWriter, r *http.Request) {
	var req revokeRequest
	if err := decodeStrict(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if strings.TrimSpace(req.Token) == "" {
		httpx.WriteError(w, r, apperr.Required("token"))
		return
	}
	byInstallation := ""
	if tc, ok := extapp.TokenContextFrom(r.Context()); ok {
		byInstallation = tc.InstallationID
	}
	if err := h.Svc.Revoke(r.Context(), req.Token, byInstallation, actorIDFrom(r.Context()), httpx.RequestIDFrom(r.Context()), httpx.ClientIPFrom(r.Context())); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func toExtInstallation(i *extapp.Installation) extapi.Installation {
	caps := append([]string{}, i.GrantedCapabilities...)
	updated := i.UpdatedAt
	return extapi.Installation{
		Id:           httpx.ToUUID(i.ID),
		PluginId:     i.PluginID,
		Version:      i.Version,
		RuntimeType:  extapi.InstallationRuntimeType(i.RuntimeType),
		Status:       extapi.InstallationStatus(i.Status),
		Capabilities: caps,
		InstalledAt:  i.InstalledAt,
		UpdatedAt:    &updated,
	}
}

func (h *Handler) getInstallation(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.UUIDParam(r, "installationId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if tc, ok := extapp.TokenContextFrom(r.Context()); ok {
		if id != tc.InstallationID {
			httpx.WriteError(w, r, apperr.NotFound("extension installation not found"))
			return
		}
	}
	inst, err := h.Svc.Get(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, toExtInstallation(inst))
}

// ---- 扩展数据 API：KV ----

func toExtKV(e *extapp.KVEntry) extapi.KvEntry {
	var v any
	if len(e.Value) > 0 {
		_ = json.Unmarshal(e.Value, &v)
	}
	return extapi.KvEntry{
		Key:       e.Key,
		Value:     v,
		ExpiresAt: e.ExpiresAt,
		UpdatedAt: e.UpdatedAt,
	}
}

func (h *Handler) getKV(w http.ResponseWriter, r *http.Request) {
	key := chi.URLParam(r, "key")
	e, err := h.Svc.KVGet(r.Context(), key)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, toExtKV(e))
}

type kvEntryInput struct {
	Value      json.RawMessage `json:"value"`
	TtlSeconds *int            `json:"ttl_seconds"`
}

func (h *Handler) putKV(w http.ResponseWriter, r *http.Request) {
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	kvKey := chi.URLParam(r, "key")
	var in kvEntryInput
	if err := decodeStrict(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if len(bytes.TrimSpace(in.Value)) == 0 {
		httpx.WriteError(w, r, apperr.Required("value"))
		return
	}
	tc, _ := extapp.TokenContextFrom(r.Context())
	fp := idem.Fingerprint("ext.kv.put", tc.InstallationID, kvKey, string(bytes.TrimSpace(in.Value)), in.TtlSeconds)
	httpx.RunIdempotent(w, r, h.Svc.D, "ext.kv.put:"+tc.InstallationID, key, fp, func(ctx context.Context) (int, any, error) {
		e, err := h.Svc.KVPut(ctx, kvKey, in.Value, in.TtlSeconds)
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, toExtKV(e), nil
	})
}

type kvListResponse struct {
	Items      []extapi.KvEntry `json:"items"`
	NextCursor *string          `json:"next_cursor"`
}

func (h *Handler) listKV(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	prefix := q.Get("prefix")
	limit := httpx.QueryInt(r, "limit", 20)
	cursor := strings.TrimSpace(q.Get("cursor"))
	items, next, err := h.Svc.KVList(r.Context(), prefix, limit, cursor)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out := kvListResponse{Items: make([]extapi.KvEntry, 0, len(items)), NextCursor: next}
	for i := range items {
		out.Items = append(out.Items, toExtKV(&items[i]))
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (h *Handler) deleteKV(w http.ResponseWriter, r *http.Request) {
	if _, err := httpx.IdempotencyKey(r); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	key := chi.URLParam(r, "key")
	if err := h.Svc.KVDelete(r.Context(), key); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- 扩展数据 API：Records ----

type recordInput struct {
	Data json.RawMessage `json:"data"`
}

func toExtRecord(rec *extapp.Record) extapi.Record {
	var data map[string]any
	if len(rec.Data) > 0 {
		_ = json.Unmarshal(rec.Data, &data)
	}
	if data == nil {
		data = map[string]any{}
	}
	return extapi.Record{
		Id:         httpx.ToUUID(rec.ID),
		Collection: rec.Collection,
		Data:       data,
		CreatedAt:  rec.CreatedAt,
		UpdatedAt:  rec.UpdatedAt,
	}
}

type recordListResponse struct {
	Items      []extapi.Record `json:"items"`
	NextCursor *string         `json:"next_cursor"`
}

func (h *Handler) createRecord(w http.ResponseWriter, r *http.Request) {
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	collection := chi.URLParam(r, "collection")
	var in recordInput
	if err := decodeStrict(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if len(bytes.TrimSpace(in.Data)) == 0 {
		httpx.WriteError(w, r, apperr.Required("data"))
		return
	}
	tc, _ := extapp.TokenContextFrom(r.Context())
	fp := idem.Fingerprint("ext.record.create", tc.InstallationID, collection, string(bytes.TrimSpace(in.Data)))
	httpx.RunIdempotent(w, r, h.Svc.D, "ext.record.create:"+tc.InstallationID+":"+collection, key, fp, func(ctx context.Context) (int, any, error) {
		rec, err := h.Svc.RecordCreate(ctx, collection, in.Data)
		if err != nil {
			return 0, nil, err
		}
		return http.StatusCreated, toExtRecord(rec), nil
	})
}

func (h *Handler) listRecords(w http.ResponseWriter, r *http.Request) {
	collection := chi.URLParam(r, "collection")
	limit := httpx.QueryInt(r, "limit", 20)
	cursor := strings.TrimSpace(r.URL.Query().Get("cursor"))
	items, next, err := h.Svc.RecordList(r.Context(), collection, limit, cursor)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out := recordListResponse{Items: make([]extapi.Record, 0, len(items)), NextCursor: next}
	for _, rec := range items {
		out.Items = append(out.Items, toExtRecord(rec))
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (h *Handler) getRecord(w http.ResponseWriter, r *http.Request) {
	collection := chi.URLParam(r, "collection")
	recID, err := httpx.UUIDParam(r, "recordId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	rec, err := h.Svc.RecordGet(r.Context(), collection, recID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, toExtRecord(rec))
}

func (h *Handler) updateRecord(w http.ResponseWriter, r *http.Request) {
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	collection := chi.URLParam(r, "collection")
	recID, err := httpx.UUIDParam(r, "recordId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var in recordInput
	if err := decodeStrict(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if len(bytes.TrimSpace(in.Data)) == 0 {
		httpx.WriteError(w, r, apperr.Required("data"))
		return
	}
	tc, _ := extapp.TokenContextFrom(r.Context())
	fp := idem.Fingerprint("ext.record.update", tc.InstallationID, collection, recID, string(bytes.TrimSpace(in.Data)))
	httpx.RunIdempotent(w, r, h.Svc.D, "ext.record.update:"+tc.InstallationID+":"+collection+":"+recID, key, fp, func(ctx context.Context) (int, any, error) {
		rec, err := h.Svc.RecordUpdate(ctx, collection, recID, in.Data)
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, toExtRecord(rec), nil
	})
}

func (h *Handler) deleteRecord(w http.ResponseWriter, r *http.Request) {
	if _, err := httpx.IdempotencyKey(r); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	collection := chi.URLParam(r, "collection")
	recID, err := httpx.UUIDParam(r, "recordId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := h.Svc.RecordDelete(r.Context(), collection, recID); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- 扩展数据 API：对象存储（预签名上传/下载与删除） ----

type presignUploadInput struct {
	Key         *string `json:"key"`
	ContentType *string `json:"content_type"`
	SizeBytes   *int    `json:"size_bytes"`
}

func (h *Handler) presignObjectUpload(w http.ResponseWriter, r *http.Request) {
	key, err := httpx.IdempotencyKey(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var in presignUploadInput
	if err := decodeStrict(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if in.Key == nil {
		httpx.WriteError(w, r, apperr.Required("key"))
		return
	}
	if in.ContentType == nil {
		httpx.WriteError(w, r, apperr.Required("content_type"))
		return
	}
	if in.SizeBytes == nil {
		httpx.WriteError(w, r, apperr.Required("size_bytes"))
		return
	}
	tc, _ := extapp.TokenContextFrom(r.Context())
	fp := idem.Fingerprint("ext.object.presign-upload", tc.InstallationID, *in.Key, *in.ContentType, *in.SizeBytes)
	httpx.RunIdempotent(w, r, h.Svc.D, "ext.object.presign-upload:"+tc.InstallationID, key, fp, func(ctx context.Context) (int, any, error) {
		res, err := h.Svc.ObjectPresignUpload(ctx, extapp.ObjectPresignUploadInput{
			Key:         *in.Key,
			ContentType: *in.ContentType,
			SizeBytes:   int64(*in.SizeBytes),
		})
		if err != nil {
			return 0, nil, err
		}
		headers := res.Headers
		if headers == nil {
			headers = map[string]string{}
		}
		return http.StatusOK, extapi.PresignUploadResponse{
			Url:       res.URL,
			Method:    extapi.PUT,
			Headers:   headers,
			ObjectKey: res.ObjectKey,
			ExpiresAt: res.ExpiresAt,
		}, nil
	})
}

type presignDownloadInput struct {
	Key *string `json:"key"`
}

func (h *Handler) presignObjectDownload(w http.ResponseWriter, r *http.Request) {
	var in presignDownloadInput
	if err := decodeStrict(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if in.Key == nil {
		httpx.WriteError(w, r, apperr.Required("key"))
		return
	}
	res, err := h.Svc.ObjectPresignDownload(r.Context(), *in.Key)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, extapi.PresignDownloadResponse{
		Url:       res.URL,
		ExpiresAt: res.ExpiresAt,
	})
}

func (h *Handler) deleteObject(w http.ResponseWriter, r *http.Request) {
	if _, err := httpx.IdempotencyKey(r); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	q := r.URL.Query()
	if !q.Has("key") {
		httpx.WriteError(w, r, apperr.Required("key"))
		return
	}
	if err := h.Svc.ObjectDelete(r.Context(), q.Get("key")); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
