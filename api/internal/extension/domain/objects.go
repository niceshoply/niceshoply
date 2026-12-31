package domain

import (
	"fmt"
	"strings"
	"time"

	"niceshoply/api/internal/platform/objstore"
)

// 对象存储扩展数据 API 的 scope、错误码、大小与预签名 TTL 限制。
const (
	// ScopeStorageObject 扩展对象存储 scope（与契约 storage:object 一致）。
	ScopeStorageObject = "storage:object"

	// CodeObjectsUnavailable 对象存储预签名不可用（本地磁盘回退或未装配对象存储）。
	// 契约补充错误码（HTTP 503），待 RFC 纳入 niceshoply-extension-api-v1。
	CodeObjectsUnavailable = "EXT_OBJECTS_UNAVAILABLE"
	// CodeConflictObjectExists 目标对象已存在（预签名上传不允许覆盖已有对象）。
	// 契约补充错误码（HTTP 409），待 RFC 纳入 niceshoply-extension-api-v1。
	CodeConflictObjectExists = "CONFLICT_OBJECT_EXISTS"

	// ObjectMaxKeyLen 调用方对象名 key 最大长度（契约 PresignUploadRequest.key maxLength）。
	ObjectMaxKeyLen = 500
	// ObjectMaxSizeBytes 单对象最大字节数（10 MiB，契约 size_bytes maximum）。
	ObjectMaxSizeBytes = 10485760
	// ObjectPresignTTL 预签名上传/下载 URL 有效期。
	ObjectPresignTTL = 300 * time.Second
)

// AllowedObjectContentTypes 契约 PresignUploadRequest.content_type 枚举白名单。
var AllowedObjectContentTypes = map[string]bool{
	"image/png":        true,
	"image/jpeg":       true,
	"image/webp":       true,
	"application/json": true,
	"text/plain":       true,
	"application/pdf":  true,
}

// ValidObjectContentType 判断 content_type 是否在契约白名单内。
func ValidObjectContentType(ct string) bool { return AllowedObjectContentTypes[ct] }

// ObjectSizeError 描述 size_bytes 校验结果。
type ObjectSizeError int

const (
	// ObjectSizeOK 大小合法（1..ObjectMaxSizeBytes）。
	ObjectSizeOK ObjectSizeError = iota
	// ObjectSizeInvalid 大小非法（< 1），映射 400 VALIDATION_FAILED。
	ObjectSizeInvalid
	// ObjectSizeTooLarge 大小超限（> ObjectMaxSizeBytes），映射 413 EXT_QUOTA_EXCEEDED。
	ObjectSizeTooLarge
)

// CheckObjectSize 校验 size_bytes：1..10485760 合法；< 1 非法；> 10485760 超限。
func CheckObjectSize(size int64) ObjectSizeError {
	switch {
	case size < 1:
		return ObjectSizeInvalid
	case size > ObjectMaxSizeBytes:
		return ObjectSizeTooLarge
	default:
		return ObjectSizeOK
	}
}

// ValidateObjectKey 校验调用方提交的对象名 key：
//   - 长度 1..500（契约 PresignUploadRequest.key / PresignDownloadRequest.key / deleteObject query key）；
//   - 不以 "/" 开头、不包含 ".."（契约 pattern 约束）；
//   - 符合 objstore.ValidateKey 的结构安全规则（仅 [A-Za-z0-9._/-]，拒绝反斜杠、百分号编码、
//     控制字符、空段、"." / ".." 段与尾随 "/"）。
func ValidateObjectKey(key string) error {
	if len(key) < 1 || len(key) > ObjectMaxKeyLen {
		return fmt.Errorf("key length must be 1-%d", ObjectMaxKeyLen)
	}
	if strings.HasPrefix(key, "/") {
		return fmt.Errorf("key must not start with /")
	}
	if strings.Contains(key, "..") {
		return fmt.Errorf("key must not contain ..")
	}
	if err := objstore.ValidateKey(key); err != nil {
		return fmt.Errorf("key contains invalid characters or path segments")
	}
	return nil
}

// ExtensionObjectKey 生成当前租户 + 插件命名空间下的完整对象 key：
// 前缀 t/{tenant_id}/extensions/{plugin_id}/ 由平台统一追加，调用方不可覆盖。
// 租户只能来自扩展令牌上下文（TokenContext），不接受请求参数。
func ExtensionObjectKey(tenantID, pluginID, name string) (string, error) {
	if err := ValidateObjectKey(name); err != nil {
		return "", err
	}
	key, err := objstore.ExtensionKey(tenantID, pluginID, name)
	if err != nil {
		return "", fmt.Errorf("invalid object key: %w", err)
	}
	return key, nil
}
