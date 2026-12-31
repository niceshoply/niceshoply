// Package objstore 提供 S3 兼容对象存储抽象（ADR-021 c 项）与本地磁盘回退实现。
//
// 设计约束：
//   - 对象 key 统一以 t/{tenant_id}/ 开头（ADR-012、数据与存储架构 §6）；扩展数据使用
//     t/{tenant_id}/extensions/{plugin_id}/ 前缀（ADR-013）。
//   - Store 的所有方法都从 context 携带的租户（platform/tenant）推导当前租户，并强制 key/prefix
//     位于该租户前缀之下，否则返回 ErrInvalidKey，避免跨租户读写。
//   - 本包只返回普通 error，调用方通过 errors.Is 判断哨兵错误；不依赖 HTTP/apperr，
//     由调用方映射为应用错误码。错误信息不包含凭据。
//   - 适配器本身不做版本化/不可覆盖校验；“不可覆盖已发布扩展包”由调用方（扩展/媒体服务）
//     通过版本路径或条件写入保证。
package objstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"strings"
	"time"

	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
)

const (
	// MaxKeyLength 单个对象 key 的最大字节长度。
	MaxKeyLength = 1024
	// MaxListObjects List 单次返回的最大对象数（超过时按 key 升序截断）。
	MaxListObjects = 1000
	// MinPresignTTL / MaxPresignTTL 预签名有效期范围（S3 SigV4 上限 7 天）。
	MinPresignTTL = time.Second
	MaxPresignTTL = 7 * 24 * time.Hour
	// DefaultContentType 未指定 Content-Type 时使用的默认值。
	DefaultContentType = "application/octet-stream"
)

// 哨兵错误：调用方一律使用 errors.Is 判断。
var (
	// ErrNotFound 对象（或桶）不存在。
	ErrNotFound = errors.New("objstore: object not found")
	// ErrInvalidKey key/prefix 为空、含非法字符/路径段，或不在当前租户前缀内。
	ErrInvalidKey = errors.New("objstore: invalid object key")
	// ErrInvalidTTL 预签名有效期不在 [MinPresignTTL, MaxPresignTTL] 内。
	ErrInvalidTTL = errors.New("objstore: invalid presign ttl")
	// ErrPresignUnsupported 当前后端不支持预签名（本地磁盘适配器）。
	ErrPresignUnsupported = errors.New("objstore: presign not supported by backend")
	// ErrInvalidArgument 参数非法（空 reader、畸形 Content-Type、非法 endpoint 等）。
	ErrInvalidArgument = errors.New("objstore: invalid argument")
	// ErrSizeMismatch 声明 size >= 0 时，读取到的字节数与声明不一致。
	ErrSizeMismatch = errors.New("objstore: declared size does not match content")
)

// ObjectInfo 对象元数据。
type ObjectInfo struct {
	Key          string    `json:"key"`
	Size         int64     `json:"size"`
	ContentType  string    `json:"content_type"`
	ETag         string    `json:"etag,omitempty"`   // S3 返回的 ETag；本地适配器为 MD5 十六进制
	SHA256       string    `json:"sha256,omitempty"` // 本地适配器计算；S3 适配器留空
	LastModified time.Time `json:"last_modified"`
}

// PresignedRequest 预签名上传请求信息，字段语义对齐契约 PresignUploadResponse：
// method=PUT、url、headers（含 Content-Type）、expires_in（秒）、expires_at（UTC）。
type PresignedRequest struct {
	Method    string            `json:"method"`
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers,omitempty"`
	ExpiresIn int               `json:"expires_in"`
	ExpiresAt time.Time         `json:"expires_at"`
}

// Store 对象存储抽象。实现必须并发安全，可被多 goroutine 复用。
//
// 所有方法都要求 ctx 指向当前租户（tenant.WithTenant；缺省时按平台约定回退默认租户），
// key 必须位于 t/{tenant_id}/ 前缀内，List 的 prefix 必须位于 t/{tenant_id}/ 之下。
type Store interface {
	// Put 写入对象。size >= 0 时写入字节数必须与 size 一致；size < 0 表示长度未知（流式）。
	// contentType 为空时使用 DefaultContentType。同 key 覆盖写（原子替换），版本化由调用方负责。
	Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) (ObjectInfo, error)
	// Get 打开对象读取流并返回元数据；调用方负责 Close。不存在返回 ErrNotFound。
	Get(ctx context.Context, key string) (io.ReadCloser, ObjectInfo, error)
	// Stat 返回对象元数据；不存在返回 ErrNotFound。
	Stat(ctx context.Context, key string) (ObjectInfo, error)
	// Delete 删除对象；幂等（对象不存在返回 nil）。
	Delete(ctx context.Context, key string) error
	// List 按 prefix 前缀列出对象，按 key 升序，最多返回 MaxListObjects 条。
	List(ctx context.Context, prefix string) ([]ObjectInfo, error)
	// PresignPut 生成预签名上传（PUT）请求，ttl 必须在 [MinPresignTTL, MaxPresignTTL]。
	PresignPut(ctx context.Context, key string, contentType string, ttl time.Duration) (PresignedRequest, error)
	// PresignGet 生成预签名下载（GET）URL，ttl 必须在 [MinPresignTTL, MaxPresignTTL]。
	PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error)
}

var (
	_ Store = (*S3Store)(nil)
	_ Store = (*LocalStore)(nil)
)

// contextOrBackground 避免 nil context 触发 panic（正常调用方不应传 nil）。
func contextOrBackground(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// contextTenantID 从 context 解析并规范化当前租户 ID（小写 UUID）。
// 无租户上下文时按 platform/tenant 约定使用 DefaultTenantID（首期单租户）。
func contextTenantID(ctx context.Context) (string, error) {
	ctx = contextOrBackground(ctx)
	tid := ids.Normalize(tenant.FromContext(ctx))
	if tid == "" {
		return "", fmt.Errorf("%w: tenant id is not a valid uuid", ErrInvalidKey)
	}
	return tid, nil
}

// requireTenantKey 校验 key 结构合法且以当前租户前缀 t/{tenant_id}/ 开头。
func requireTenantKey(ctx context.Context, key string) error {
	if err := ValidateKey(key); err != nil {
		return err
	}
	tid, err := contextTenantID(ctx)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(key, TenantPrefix(tid)) {
		return fmt.Errorf("%w: key is outside tenant prefix", ErrInvalidKey)
	}
	return nil
}

// requireTenantPrefix 校验 List 前缀：位于当前租户前缀之下，允许以 "/" 结尾。
func requireTenantPrefix(ctx context.Context, prefix string) error {
	tid, err := contextTenantID(ctx)
	if err != nil {
		return err
	}
	if prefix == "" {
		return fmt.Errorf("%w: empty prefix", ErrInvalidKey)
	}
	if len(prefix) > MaxKeyLength {
		return fmt.Errorf("%w: prefix exceeds %d bytes", ErrInvalidKey, MaxKeyLength)
	}
	if err := validateSegments(strings.TrimSuffix(prefix, "/")); err != nil {
		return err
	}
	if !strings.HasPrefix(prefix, TenantPrefix(tid)) {
		return fmt.Errorf("%w: prefix is outside tenant prefix", ErrInvalidKey)
	}
	return nil
}

// validatePresignTTL 校验预签名有效期并返回整秒数（与 S3 X-Amz-Expires 对齐）。
func validatePresignTTL(ttl time.Duration) (int, error) {
	if ttl < MinPresignTTL || ttl > MaxPresignTTL {
		return 0, fmt.Errorf("%w: must be between %s and %s", ErrInvalidTTL, MinPresignTTL, MaxPresignTTL)
	}
	secs := int(ttl / time.Second)
	if secs < 1 {
		return 0, fmt.Errorf("%w: must be at least %s", ErrInvalidTTL, MinPresignTTL)
	}
	return secs, nil
}

// normalizeContentType 校验并规范化 Content-Type（空值回退 application/octet-stream）。
func normalizeContentType(ct string) (string, error) {
	ct = strings.TrimSpace(ct)
	if ct == "" {
		return DefaultContentType, nil
	}
	if len(ct) > 255 {
		return "", fmt.Errorf("%w: content type too long", ErrInvalidArgument)
	}
	for _, r := range ct {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("%w: content type contains control characters", ErrInvalidArgument)
		}
	}
	if _, _, err := mime.ParseMediaType(ct); err != nil {
		return "", fmt.Errorf("%w: malformed content type", ErrInvalidArgument)
	}
	return ct, nil
}
