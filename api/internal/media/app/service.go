// Package app 实现媒体库应用服务：上传校验与落盘（本地盘或对象存储）、查询/列表/删除、公开文件读取元数据查询。
package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"niceshoply/api/internal/media/domain"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/audit"
	"niceshoply/api/internal/platform/authctx"
	"niceshoply/api/internal/platform/config"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/httpx"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/objstore"
	"niceshoply/api/internal/platform/tenant"
)

// Service 媒体库应用服务。
type Service struct {
	D        *db.DB
	Root     string
	BaseURL  string
	MaxBytes int64
	Now      func() time.Time

	// Objects 可选对象存储适配器（platform/objstore，S3 兼容）：非 nil 时上传/公开读取/删除走对象存储，
	// 对象 key 为 t/{tenant_id}/media/{asset_id}.{ext}（domain.StorageKey）；nil 时保持 MediaRoot 本地盘行为。
	// 由组合根 server.New 仅在 S3 实际启用（S3Endpoint 与 S3Bucket 均非空且 objstore.New 成功）时装配。
	Objects objstore.Store
}

// New 构造媒体库服务；缺省值：Root=./data/media、BaseURL=/media、MaxBytes=10MiB。
func New(d *db.DB, cfg config.Config) *Service {
	root := strings.TrimSpace(cfg.MediaRoot)
	if root == "" {
		root = "./data/media"
	}
	base := strings.TrimSpace(cfg.MediaBaseURL)
	if base == "" {
		base = "/media"
	}
	max := cfg.MediaMaxBytes
	if max <= 0 {
		max = domain.DefaultMaxBytes
	}
	return &Service{D: d, Root: root, BaseURL: base, MaxBytes: max, Now: time.Now}
}

// URLFor 返回存储 key 对应的对外公开访问 URL。
func (s *Service) URLFor(storageKey string) string {
	base := strings.TrimRight(s.BaseURL, "/")
	return base + "/" + storageKey
}

// RoutePrefix 返回公开文件路由的挂载前缀（由 BaseURL 的路径部分组成；绝对 URL 仅取 Path）。
func (s *Service) RoutePrefix() string {
	base := s.BaseURL
	if i := strings.Index(base, "://"); i >= 0 {
		rest := base[i+3:]
		if j := strings.IndexByte(rest, '/'); j >= 0 {
			base = rest[j:]
		} else {
			base = ""
		}
	}
	return strings.TrimRight(base, "/")
}

// FilePath 将存储 key 安全解析为 MediaRoot 内的绝对文件路径。
// 仅用于本地盘模式（Objects == nil）与本地模式测试；S3/对象存储模式下文件不落在本地盘，调用无意义。
func (s *Service) FilePath(storageKey string) (string, error) {
	return domain.SafeJoin(s.Root, storageKey)
}

// errStorageUnavailable 对象存储不可用（S3/MinIO 不可达、写入/读取/删除失败）时返回 503 UPSTREAM_UNAVAILABLE。
// 消息为固定文案，不包裹底层错误，避免向客户端泄露 S3 端点、桶名或凭据等细节。
func errStorageUnavailable() error {
	return apperr.New(apperr.CodeUpstream, "media storage is unavailable")
}

// ObjectETag 将对象存储返回的 ETag 规范化为 HTTP ETag 头值：去掉已有引号后加双引号（强 ETag），
// 弱 ETag（W/ 前缀）保留弱标记；对象存储未返回 ETag 时回退为内容 SHA-256（与本地盘模式 ETag 语义一致）。
func ObjectETag(objETag, sha256Hex string) string {
	et := strings.TrimSpace(objETag)
	if et == "" {
		return `"` + sha256Hex + `"`
	}
	weak := strings.HasPrefix(et, "W/")
	if weak {
		et = strings.TrimPrefix(et, "W/")
	}
	et = strings.Trim(strings.TrimSpace(et), `"`)
	if et == "" {
		return `"` + sha256Hex + `"`
	}
	et = `"` + et + `"`
	if weak {
		return "W/" + et
	}
	return et
}

// putObject 将媒体字节写入对象存储（Objects 非 nil 时由 Upload 调用）；任何存储错误统一映射为
// 503 UPSTREAM_UNAVAILABLE，不透出底层错误细节。
func (s *Service) putObject(ctx context.Context, key string, data []byte, contentType string) error {
	if s.Objects == nil {
		return errStorageUnavailable()
	}
	if _, err := s.Objects.Put(ctx, key, bytes.NewReader(data), int64(len(data)), contentType); err != nil {
		return errStorageUnavailable()
	}
	return nil
}

// cleanupStoredObject 尽力删除已写入但 DB 事务失败的对象（使用独立超时上下文与租户，
// 避免请求 ctx 已取消或缺少租户导致清理失败）。
func (s *Service) cleanupStoredObject(tenantID, key string) {
	if s.Objects == nil {
		return
	}
	ctx, cancel := context.WithTimeout(tenant.WithTenant(context.Background(), tenantID), 10*time.Second)
	defer cancel()
	_ = s.Objects.Delete(ctx, key)
}

// ReadObject 从对象存储读取 storageKey 对应对象的内容与元数据（仅 Objects != nil 时使用）。
// ctx 必须携带资产所属租户（tenant.WithTenant）；对象不存在（或 key 非法）返回 404 NOT_FOUND，
// 其他对象存储错误映射为 503 UPSTREAM_UNAVAILABLE（固定消息，不透出底层细节）。
// 读取完成后关闭对象流；对象大小受上传上限 MediaMaxBytes 约束。
func (s *Service) ReadObject(ctx context.Context, storageKey string) ([]byte, objstore.ObjectInfo, error) {
	if s.Objects == nil {
		return nil, objstore.ObjectInfo{}, errStorageUnavailable()
	}
	rc, info, err := s.Objects.Get(ctx, storageKey)
	if err != nil {
		if errors.Is(err, objstore.ErrNotFound) || errors.Is(err, objstore.ErrInvalidKey) {
			return nil, objstore.ObjectInfo{}, apperr.NotFound("file not found")
		}
		return nil, objstore.ObjectInfo{}, errStorageUnavailable()
	}
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(rc)
	if err != nil {
		return nil, objstore.ObjectInfo{}, errStorageUnavailable()
	}
	return data, info, nil
}

const assetCols = `id::text, filename, content_type, size_bytes, sha256, width, height, storage_key, url, status, uploaded_by::text, created_at, updated_at`

func scanAsset(row pgx.Row) (*domain.Asset, error) {
	var a domain.Asset
	if err := row.Scan(&a.ID, &a.Filename, &a.ContentType, &a.SizeBytes, &a.SHA256, &a.Width, &a.Height, &a.StorageKey, &a.URL, &a.Status, &a.UploadedBy, &a.CreatedAt, &a.UpdatedAt); err != nil {
		return nil, err
	}
	return &a, nil
}

func actorInfo(ctx context.Context) (actorID, reqID, ip string) {
	if p, ok := authctx.FromContext(ctx); ok {
		actorID = p.ID
	}
	reqID = httpx.RequestIDFrom(ctx)
	ip = httpx.ClientIPFrom(ctx)
	return actorID, reqID, ip
}

func intPtrAny(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

func encodeCursor(t time.Time, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(t.UTC().Format(time.RFC3339Nano) + "|" + id))
}

func decodeCursor(cursor string) (time.Time, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return time.Time{}, "", apperr.InvalidFormat("cursor", "invalid cursor")
	}
	parts := strings.SplitN(string(raw), "|", 2)
	if len(parts) != 2 {
		return time.Time{}, "", apperr.InvalidFormat("cursor", "invalid cursor")
	}
	t, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil || ids.Normalize(parts[1]) == "" {
		return time.Time{}, "", apperr.InvalidFormat("cursor", "invalid cursor")
	}
	return t, parts[1], nil
}

func writeFileAtomic(dest string, data []byte) error {
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".upload-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, dest); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// Upload 校验并保存上传图片：白名单魔数识别、尺寸解码、SHA-256、原子落盘（本地盘或对象存储）、写库与审计。
// Objects != nil（S3 启用）时先写对象存储再写 DB 事务，事务失败尽力删除已写对象；Objects == nil 时保持本地盘行为。
func (s *Service) Upload(ctx context.Context, filename string, data []byte) (*domain.Asset, error) {
	tenantID := tenant.FromContext(ctx)
	tid := ids.Normalize(tenantID)
	if tid == "" {
		return nil, apperr.New(apperr.CodeInternal, "invalid tenant context")
	}
	if err := domain.ValidateSize(int64(len(data)), s.MaxBytes); err != nil {
		return nil, err
	}
	ct, ext, ok := domain.DetectContentType(data)
	if !ok {
		return nil, apperr.Validation("file", "unsupported media type: allowed image/jpeg, image/png, image/webp, image/gif")
	}
	w, h, derr := domain.Dimensions(ct, data)
	if derr != nil {
		if !errors.Is(derr, domain.ErrDimensionsUnsupported) {
			return nil, apperr.Validation("file", "invalid image data")
		}
		w, h = nil, nil
	}
	sha := domain.SHA256Hex(data)
	assetID := ids.New()
	key, err := domain.StorageKey(tid, assetID, ext)
	if err != nil {
		return nil, err
	}
	var dest string
	if s.Objects != nil {
		// 对象存储模式（S3）：key 为 t/{tid}/media/{assetID}.{ext}，ctx 已携带租户（objstore 强制租户前缀）。
		if err := s.putObject(ctx, key, data, ct); err != nil {
			return nil, err
		}
	} else {
		dest, err = domain.SafeJoin(s.Root, key)
		if err != nil {
			return nil, err
		}
		if err := writeFileAtomic(dest, data); err != nil {
			return nil, err
		}
	}
	cleanName := domain.SanitizeFilename(filename, ext)
	url := s.URLFor(key)
	var uploadedBy any
	if p, ok := authctx.FromContext(ctx); ok && p.ID != "" {
		uploadedBy = p.ID
	}
	now := s.Now().UTC()
	err = s.D.InTx(ctx, func(ctx context.Context) error {
		_, err := s.D.Q(ctx).Exec(ctx, `
			INSERT INTO media.assets (tenant_id, id, filename, content_type, size_bytes, sha256, width, height, storage_key, url, status, uploaded_by, created_at, updated_at)
			VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8, $9, $10, 'active', $11::uuid, $12, $12)`,
			tid, assetID, cleanName, ct, int64(len(data)), sha, intPtrAny(w), intPtrAny(h), key, url, uploadedBy, now)
		if err != nil {
			return err
		}
		actorID, reqID, ip := actorInfo(ctx)
		return audit.Write(ctx, s.D, audit.Entry{
			TenantID: tid, ActorType: audit.ActorAdmin, ActorID: actorID,
			Action: "media.asset.uploaded", ResourceType: "media_asset", ResourceID: assetID,
			After:     map[string]any{"filename": cleanName, "content_type": ct, "size_bytes": len(data), "sha256": sha},
			RequestID: reqID, IP: ip,
		})
	})
	if err != nil {
		if s.Objects != nil {
			s.cleanupStoredObject(tid, key)
		} else if dest != "" {
			_ = os.Remove(dest)
		}
		return nil, err
	}
	return s.Get(ctx, assetID)
}

// Get 读取当前租户的媒体资产；不存在或跨租户返回 404。
func (s *Service) Get(ctx context.Context, id string) (*domain.Asset, error) {
	tenantID := tenant.FromContext(ctx)
	a, err := scanAsset(s.D.Q(ctx).QueryRow(ctx, `
		SELECT `+assetCols+` FROM media.assets WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, id))
	if err != nil {
		if db.IsNoRows(err) {
			return nil, apperr.NotFound("media asset not found")
		}
		return nil, err
	}
	return a, nil
}

// List 列出当前租户媒体资产（created_at/id 倒序游标分页）。
func (s *Service) List(ctx context.Context, limit int, cursor string) ([]domain.Asset, string, error) {
	tenantID := tenant.FromContext(ctx)
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	var curTime time.Time
	curID := "00000000-0000-0000-0000-000000000000"
	if cursor != "" {
		t, id, err := decodeCursor(cursor)
		if err != nil {
			return nil, "", err
		}
		curTime, curID = t, id
	}
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT `+assetCols+` FROM media.assets
		WHERE tenant_id = $1::uuid
		  AND ($2 = '' OR (created_at, id) < ($3, $4::uuid))
		ORDER BY created_at DESC, id DESC
		LIMIT $5`, tenantID, cursor, curTime, curID, limit+1)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := []domain.Asset{}
	for rows.Next() {
		a, err := scanAsset(rows)
		if err != nil {
			return nil, "", err
		}
		out = append(out, *a)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		next = encodeCursor(last.CreatedAt, last.ID)
	}
	return out, next, nil
}

// Delete 硬删除当前租户媒体资产：事务内删行并审计，事务成功后移除存储内容。
// Objects != nil 时经对象存储删除对象（Store.Delete 幂等，对象不存在视为成功）；
// Objects == nil 时移除 MediaRoot 下文件（忽略文件不存在）。
// 注意：DB 行已提交后若底层存储删除失败，返回错误但行已删除（与本地盘 os.Remove 失败语义一致，无法通过重试 DELETE 补偿）。
func (s *Service) Delete(ctx context.Context, id string) error {
	tenantID := tenant.FromContext(ctx)
	var storageKey string
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		if err := s.D.Q(ctx).QueryRow(ctx, `
			SELECT storage_key FROM media.assets WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, id).Scan(&storageKey); err != nil {
			if db.IsNoRows(err) {
				return apperr.NotFound("media asset not found")
			}
			return err
		}
		if _, err := s.D.Q(ctx).Exec(ctx, `
			DELETE FROM media.assets WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, id); err != nil {
			return err
		}
		actorID, reqID, ip := actorInfo(ctx)
		return audit.Write(ctx, s.D, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorAdmin, ActorID: actorID,
			Action: "media.asset.deleted", ResourceType: "media_asset", ResourceID: id,
			Before: map[string]any{"storage_key": storageKey}, RequestID: reqID, IP: ip,
		})
	})
	if err != nil {
		return err
	}
	if s.Objects != nil {
		// 使用独立超时上下文（携带租户）执行删除，避免请求取消导致对象残留。
		objCtx, cancel := context.WithTimeout(tenant.WithTenant(context.Background(), ids.Normalize(tenantID)), 10*time.Second)
		defer cancel()
		if err := s.Objects.Delete(objCtx, storageKey); err != nil && !errors.Is(err, objstore.ErrNotFound) {
			return errStorageUnavailable()
		}
		return nil
	}
	p, err := domain.SafeJoin(s.Root, storageKey)
	if err != nil {
		return fmt.Errorf("resolve storage path: %w", err)
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// LookupForServe 按公开访问路径参数（tenantID + `{assetId}.{ext}` 文件名）查找资产；
// 路径非法、租户不匹配或资产不存在均返回 404。
func (s *Service) LookupForServe(ctx context.Context, tenantID, fileName string) (*domain.Asset, error) {
	tid := ids.Normalize(tenantID)
	if tid == "" || tid != tenantID {
		return nil, apperr.NotFound("file not found")
	}
	assetID, ext, ok := domain.ParseFileName(fileName)
	if !ok {
		return nil, apperr.NotFound("file not found")
	}
	key, err := domain.StorageKey(tid, assetID, ext)
	if err != nil {
		return nil, apperr.NotFound("file not found")
	}
	a, err := scanAsset(s.D.Q(ctx).QueryRow(ctx, `
		SELECT `+assetCols+` FROM media.assets WHERE tenant_id = $1::uuid AND storage_key = $2`, tid, key))
	if err != nil {
		if db.IsNoRows(err) {
			return nil, apperr.NotFound("file not found")
		}
		return nil, err
	}
	return a, nil
}
