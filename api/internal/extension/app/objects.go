package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"niceshoply/api/internal/extension/domain"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/objstore"
)

// ObjectPresignUploadInput 预签名上传输入（HTTP 层已完成必填字段与严格 JSON 解码）。
type ObjectPresignUploadInput struct {
	Key         string
	ContentType string
	SizeBytes   int64
}

// ObjectPresignUpload 预签名上传结果（字段语义对齐契约 PresignUploadResponse）。
type ObjectPresignUpload struct {
	URL       string
	Method    string
	Headers   map[string]string
	ObjectKey string
	ExpiresAt time.Time
}

// ObjectPresignDownload 预签名下载结果（字段语义对齐契约 PresignDownloadResponse）。
type ObjectPresignDownload struct {
	URL       string
	ExpiresAt time.Time
}

func errObjectsUnavailable(msg string) error {
	if msg == "" {
		msg = "object storage is not available"
	}
	return &apperr.Error{Code: domain.CodeObjectsUnavailable, Message: msg, Status: http.StatusServiceUnavailable}
}

func errObjectExists() error {
	return &apperr.Error{Code: domain.CodeConflictObjectExists, Message: "object already exists", Status: http.StatusConflict}
}

func (s *Service) objects() (objstore.Store, error) {
	if s.Objects == nil {
		return nil, errObjectsUnavailable("object storage is not configured")
	}
	return s.Objects, nil
}

// mapObjectStoreError 将 platform/objstore 哨兵错误映射为扩展 API 应用错误：
//   - ErrNotFound → 404 NOT_FOUND
//   - ErrInvalidKey → 400 VALIDATION_FAILED（key 字段）
//   - ErrPresignUnsupported → 503 EXT_OBJECTS_UNAVAILABLE（本地磁盘回退）
//   - ErrInvalidTTL / ErrInvalidArgument → 400 VALIDATION_FAILED
//   - context 取消/超时与未知后端错误原样返回（由 httpx.WriteError 记为 500 INTERNAL_ERROR）
func mapObjectStoreError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, objstore.ErrNotFound):
		return apperr.NotFound("object not found")
	case errors.Is(err, objstore.ErrInvalidKey):
		return apperr.Validation("key", "invalid object key")
	case errors.Is(err, objstore.ErrPresignUnsupported):
		return errObjectsUnavailable("object presign is not available on this deployment")
	case errors.Is(err, objstore.ErrInvalidTTL):
		return apperr.Validation("ttl", "invalid presign ttl")
	case errors.Is(err, objstore.ErrInvalidArgument):
		return apperr.Validation("content_type", "invalid object argument")
	default:
		return err
	}
}

// resolveObjectKey 校验调用方 key 并生成带租户+插件前缀的完整对象 key。
func (s *Service) resolveObjectKey(tc TokenContext, name string) (string, error) {
	if err := domain.ValidateObjectKey(name); err != nil {
		return "", apperr.Validation("key", err.Error())
	}
	key, err := domain.ExtensionObjectKey(tc.TenantID, tc.PluginID, name)
	if err != nil {
		return "", apperr.Validation("key", "invalid object key")
	}
	return key, nil
}

// ObjectPresignUpload 生成当前扩展命名空间内对象的预签名上传请求。
//
// 语义：
//   - scope storage:object；完整 key 前缀 t/{tenant_id}/extensions/{plugin_id}/ 由平台生成；
//   - 已存在对象不可覆盖 → 409 CONFLICT_OBJECT_EXISTS；
//   - 本地磁盘回退（不支持预签名）或未装配对象存储 → 503 EXT_OBJECTS_UNAVAILABLE。
func (s *Service) ObjectPresignUpload(ctx context.Context, in ObjectPresignUploadInput) (*ObjectPresignUpload, error) {
	tc, err := requireTokenContext(ctx)
	if err != nil {
		return nil, err
	}
	store, err := s.objects()
	if err != nil {
		return nil, err
	}
	fullKey, err := s.resolveObjectKey(tc, in.Key)
	if err != nil {
		return nil, err
	}
	if !domain.ValidObjectContentType(in.ContentType) {
		return nil, apperr.Validation("content_type", "unsupported content_type")
	}
	switch domain.CheckObjectSize(in.SizeBytes) {
	case domain.ObjectSizeInvalid:
		return nil, apperr.Validation("size_bytes", fmt.Sprintf("must be between 1 and %d", domain.ObjectMaxSizeBytes))
	case domain.ObjectSizeTooLarge:
		return nil, errQuota(fmt.Sprintf("object size exceeds %d bytes limit", domain.ObjectMaxSizeBytes))
	}
	// 不可覆盖：对象已存在直接 409。对象存储本身没有“仅新建”写入语义，
	// 先 Stat 后预签名属于尽力而为的写入前检查（并发预签名仍可能竞态，见规格 §13）。
	if _, err := store.Stat(ctx, fullKey); err == nil {
		return nil, errObjectExists()
	} else if !errors.Is(err, objstore.ErrNotFound) {
		return nil, mapObjectStoreError(err)
	}
	req, err := store.PresignPut(ctx, fullKey, in.ContentType, domain.ObjectPresignTTL)
	if err != nil {
		return nil, mapObjectStoreError(err)
	}
	headers := req.Headers
	if headers == nil {
		headers = map[string]string{}
	}
	method := req.Method
	if method == "" {
		method = http.MethodPut
	}
	return &ObjectPresignUpload{
		URL:       req.URL,
		Method:    method,
		Headers:   headers,
		ObjectKey: fullKey,
		ExpiresAt: req.ExpiresAt.UTC(),
	}, nil
}

// ObjectPresignDownload 为当前扩展命名空间内已存在的对象生成预签名下载 URL。
// 先 Stat 确认存在（不存在 → 404 NOT_FOUND；跨插件/跨租户因带平台前缀而不可见 → 404），
// 再调用 PresignGet（本地回退不支持预签名 → 503 EXT_OBJECTS_UNAVAILABLE）。
func (s *Service) ObjectPresignDownload(ctx context.Context, name string) (*ObjectPresignDownload, error) {
	tc, err := requireTokenContext(ctx)
	if err != nil {
		return nil, err
	}
	store, err := s.objects()
	if err != nil {
		return nil, err
	}
	fullKey, err := s.resolveObjectKey(tc, name)
	if err != nil {
		return nil, err
	}
	if _, err := store.Stat(ctx, fullKey); err != nil {
		return nil, mapObjectStoreError(err)
	}
	url, err := store.PresignGet(ctx, fullKey, domain.ObjectPresignTTL)
	if err != nil {
		return nil, mapObjectStoreError(err)
	}
	return &ObjectPresignDownload{
		URL:       url,
		ExpiresAt: s.now().UTC().Add(domain.ObjectPresignTTL),
	}, nil
}

// ObjectDelete 删除当前扩展命名空间内的对象；不存在也返回成功（幂等）。
// 后端故障返回 500 INTERNAL_ERROR，预签名不可用不影响删除。
func (s *Service) ObjectDelete(ctx context.Context, name string) error {
	tc, err := requireTokenContext(ctx)
	if err != nil {
		return err
	}
	store, err := s.objects()
	if err != nil {
		return err
	}
	fullKey, err := s.resolveObjectKey(tc, name)
	if err != nil {
		return err
	}
	if err := store.Delete(ctx, fullKey); err != nil {
		return mapObjectStoreError(err)
	}
	return nil
}
