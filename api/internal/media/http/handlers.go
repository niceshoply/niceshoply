// Package http 提供媒体库管理端 API 与公开文件读取路由。
package http

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	adm "niceshoply/api/internal/gen/contracts/adminapi"
	"niceshoply/api/internal/media/app"
	"niceshoply/api/internal/media/domain"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/httpx"
	"niceshoply/api/internal/platform/tenant"
)

// Handler 媒体库 HTTP 处理器。
type Handler struct {
	Svc *app.Service
}

// New 构造媒体库 HTTP 处理器。
func New(svc *app.Service) *Handler { return &Handler{Svc: svc} }

// RegisterPublicRoutes 注册公开文件读取路由（无鉴权，供 <img> 使用，不属于 OpenAPI JSON API）。
func (h *Handler) RegisterPublicRoutes(r chi.Router) {
	r.Get(h.Svc.RoutePrefix()+"/t/{tenantId}/media/{fileName}", h.serveAsset)
}

// RegisterAdminRoutes 注册管理端媒体库路由；require(perm) 返回权限中间件。
func (h *Handler) RegisterAdminRoutes(r chi.Router, require func(perm string) func(http.Handler) http.Handler) {
	mw := require(domain.PermMediaWrite)
	r.With(mw).Get("/api/admin/v1/media/assets", h.listAssets)
	r.With(mw).Post("/api/admin/v1/media/assets", h.uploadAsset)
	r.With(mw).Get("/api/admin/v1/media/assets/{assetId}", h.getAsset)
	r.With(mw).Delete("/api/admin/v1/media/assets/{assetId}", h.deleteAsset)
}

func admAsset(a domain.Asset) adm.MediaAsset {
	return adm.MediaAsset{
		Id: httpx.ToUUID(a.ID), Filename: a.Filename, ContentType: adm.MediaAssetContentType(a.ContentType),
		SizeBytes: a.SizeBytes, Sha256: a.SHA256, Width: a.Width, Height: a.Height, Url: a.URL, CreatedAt: a.CreatedAt,
	}
}

func writeUploadReadError(w http.ResponseWriter, r *http.Request, err error, max int64) {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		httpx.WriteError(w, r, apperr.Validation("file", fmt.Sprintf("file exceeds maximum size of %d bytes", max)))
		return
	}
	httpx.WriteError(w, r, apperr.Validation("file", "malformed multipart body"))
}

// uploadAsset 处理 multipart/form-data 上传（字段名 file）；大小上限 MediaMaxBytes。
func (h *Handler) uploadAsset(w http.ResponseWriter, r *http.Request) {
	max := h.Svc.MaxBytes
	// 限制整个请求体（文件上限 + 1MiB multipart 头部开销），防止无限读取。
	r.Body = http.MaxBytesReader(w, r.Body, max+1<<20)
	mr, err := r.MultipartReader()
	if err != nil {
		httpx.WriteError(w, r, apperr.Validation("file", "multipart/form-data with file field is required"))
		return
	}
	var data []byte
	var filename string
	found := false
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			writeUploadReadError(w, r, err, max)
			return
		}
		if part.FormName() != "file" {
			_ = part.Close()
			continue
		}
		filename = part.FileName()
		b, err := io.ReadAll(io.LimitReader(part, max+1))
		_ = part.Close()
		if err != nil {
			writeUploadReadError(w, r, err, max)
			return
		}
		if int64(len(b)) > max {
			httpx.WriteError(w, r, apperr.Validation("file", fmt.Sprintf("file exceeds maximum size of %d bytes", max)))
			return
		}
		data = b
		found = true
		break
	}
	if !found {
		httpx.WriteError(w, r, apperr.Required("file"))
		return
	}
	asset, err := h.Svc.Upload(r.Context(), filename, data)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, admAsset(*asset))
}

func (h *Handler) listAssets(w http.ResponseWriter, r *http.Request) {
	items, next, err := h.Svc.List(r.Context(), httpx.QueryInt(r, "limit", 20), r.URL.Query().Get("cursor"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out := make([]adm.MediaAsset, 0, len(items))
	for _, a := range items {
		out = append(out, admAsset(a))
	}
	httpx.WriteJSON(w, http.StatusOK, adm.MediaAssetList{Items: out, NextCursor: next})
}

func (h *Handler) getAsset(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.UUIDParam(r, "assetId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	a, err := h.Svc.Get(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, admAsset(*a))
}

func (h *Handler) deleteAsset(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.UUIDParam(r, "assetId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := h.Svc.Delete(r.Context(), id); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// serveAsset 提供不可变媒体文件：校验路径参数与 DB 记录（租户 + storage_key）后读取文件。
// Objects != nil（S3 对象存储模式）时经 objstore.Store.Get 读取（租户 ctx 以路径租户为作用域）；
// Objects == nil 时保持本地 MediaRoot 文件读取。两种模式共用相同的响应头与条件请求（ETag/If-None-Match → 304）语义。
func (h *Handler) serveAsset(w http.ResponseWriter, r *http.Request) {
	tenantID := chi.URLParam(r, "tenantId")
	fileName := chi.URLParam(r, "fileName")
	asset, err := h.Svc.LookupForServe(r.Context(), tenantID, fileName)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if h.Svc.Objects != nil {
		// 对象存储模式：ctx 需携带路径租户（LookupForServe 已校验 tenantID 为规范小写 UUID），
		// 使 objstore 的租户前缀校验（t/{tenant_id}/）与 storage_key 一致。
		ctx := tenant.WithTenant(r.Context(), tenantID)
		data, info, err := h.Svc.ReadObject(ctx, asset.StorageKey)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		hdr := w.Header()
		hdr.Set("Content-Type", asset.ContentType)
		hdr.Set("Content-Length", strconv.FormatInt(info.Size, 10))
		hdr.Set("ETag", app.ObjectETag(info.ETag, asset.SHA256))
		hdr.Set("Cache-Control", "public, max-age=31536000, immutable")
		hdr.Set("X-Content-Type-Options", "nosniff")
		// ServeContent 读取内存中的对象字节：支持 If-None-Match/If-Modified-Since 304 与 Range（与本地盘模式一致）。
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
		return
	}
	path, err := h.Svc.FilePath(asset.StorageKey)
	if err != nil {
		httpx.WriteError(w, r, apperr.NotFound("file not found"))
		return
	}
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			httpx.WriteError(w, r, apperr.NotFound("file not found"))
			return
		}
		httpx.WriteError(w, r, err)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		httpx.WriteError(w, r, apperr.NotFound("file not found"))
		return
	}
	hdr := w.Header()
	hdr.Set("Content-Type", asset.ContentType)
	hdr.Set("Content-Length", strconv.FormatInt(asset.SizeBytes, 10))
	hdr.Set("ETag", `"`+asset.SHA256+`"`)
	hdr.Set("Cache-Control", "public, max-age=31536000, immutable")
	hdr.Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, "", time.Time{}, f)
}
