package objstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"niceshoply/api/internal/platform/config"
)

// New 按配置选择对象存储适配器：
//   - cfg.S3Endpoint 与 cfg.S3Bucket 均非空 → S3 兼容适配器（*S3Store）；
//   - 否则 → 本地磁盘回退适配器（*LocalStore），根目录为 filepath.Join(cfg.MediaRoot, "objects")，
//     MediaRoot 为空时默认 ./data/media。
//
// 构造本身不发起网络请求、不创建本地目录（首次写入时创建）。
func New(cfg config.Config) (Store, error) {
	if strings.TrimSpace(cfg.S3Endpoint) != "" && strings.TrimSpace(cfg.S3Bucket) != "" {
		return NewS3(cfg)
	}
	mediaRoot := strings.TrimSpace(cfg.MediaRoot)
	if mediaRoot == "" {
		mediaRoot = filepath.Join(".", "data", "media")
	}
	return NewLocal(filepath.Join(mediaRoot, "objects"))
}

// S3Store 基于 minio-go 的 S3 兼容对象存储适配器（path-style 由 cfg.S3UsePathStyle 控制）。
// minio.Client 并发安全，S3Store 可被多 goroutine 复用。
type S3Store struct {
	client *minio.Client
	bucket string
}

// NewS3 使用 S3 兼容配置构造适配器。endpoint 支持带 scheme 的 URL（http/https）或 host:port
// （无 scheme 时按 http 处理，适配自托管 MinIO 默认部署）。构造不发起网络请求。
func NewS3(cfg config.Config) (*S3Store, error) {
	endpoint, secure, err := parseS3Endpoint(cfg.S3Endpoint)
	if err != nil {
		return nil, err
	}
	bucket := strings.TrimSpace(cfg.S3Bucket)
	if bucket == "" {
		return nil, fmt.Errorf("%w: s3 bucket is empty", ErrInvalidArgument)
	}
	region := strings.TrimSpace(cfg.S3Region)
	if region == "" {
		region = "us-east-1"
	}
	opts := &minio.Options{
		Creds:  credentials.NewStaticV4(cfg.S3AccessKey, cfg.S3SecretKey, ""),
		Secure: secure,
		Region: region,
	}
	if cfg.S3UsePathStyle {
		opts.BucketLookup = minio.BucketLookupPath
	}
	cli, err := minio.New(endpoint, opts)
	if err != nil {
		return nil, fmt.Errorf("objstore: init s3 client: %w", err)
	}
	return &S3Store{client: cli, bucket: bucket}, nil
}

// parseS3Endpoint 解析 S3 endpoint，返回 host[:port] 与是否启用 TLS。
func parseS3Endpoint(raw string) (endpoint string, secure bool, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false, fmt.Errorf("%w: s3 endpoint is empty", ErrInvalidArgument)
	}
	if strings.Contains(raw, "://") {
		u, perr := url.Parse(raw)
		if perr != nil || u.Host == "" {
			return "", false, fmt.Errorf("%w: invalid s3 endpoint", ErrInvalidArgument)
		}
		switch strings.ToLower(u.Scheme) {
		case "http":
			secure = false
		case "https":
			secure = true
		default:
			return "", false, fmt.Errorf("%w: unsupported s3 endpoint scheme", ErrInvalidArgument)
		}
		endpoint = u.Host
	} else {
		endpoint = raw
		secure = false
	}
	endpoint = strings.TrimRight(endpoint, "/")
	if endpoint == "" {
		return "", false, fmt.Errorf("%w: invalid s3 endpoint", ErrInvalidArgument)
	}
	return endpoint, secure, nil
}

// mapS3Error 将 minio 错误映射为哨兵错误；保留 context 取消/超时语义（errors.Is 可判定）。
func mapS3Error(op string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("objstore: s3 %s: %w", op, err)
	}
	resp := minio.ToErrorResponse(err)
	if resp.Code == "NoSuchKey" || resp.Code == "NoSuchBucket" || resp.Code == "NotFound" || resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%w: s3 %s", ErrNotFound, op)
	}
	return fmt.Errorf("objstore: s3 %s: %w", op, err)
}

func objectInfoFromMinio(key string, oi minio.ObjectInfo) ObjectInfo {
	lastMod := oi.LastModified
	if !lastMod.IsZero() {
		lastMod = lastMod.UTC()
	}
	return ObjectInfo{
		Key:          key,
		Size:         oi.Size,
		ContentType:  oi.ContentType,
		ETag:         strings.Trim(oi.ETag, "\""),
		LastModified: lastMod,
	}
}

// Put 写入对象（minio PutObject）。size < 0 时以 -1 流式上传（由 minio-go 走分片流式）；
// size >= 0 时作为 Content-Length 与单次/分片上传长度依据。调用方需自行执行大小配额校验。
func (s *S3Store) Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) (ObjectInfo, error) {
	ctx = contextOrBackground(ctx)
	if err := requireTenantKey(ctx, key); err != nil {
		return ObjectInfo{}, err
	}
	if r == nil {
		return ObjectInfo{}, fmt.Errorf("%w: nil reader", ErrInvalidArgument)
	}
	ct, err := normalizeContentType(contentType)
	if err != nil {
		return ObjectInfo{}, err
	}
	if size < 0 {
		size = -1
	}
	up, err := s.client.PutObject(ctx, s.bucket, key, r, size, minio.PutObjectOptions{ContentType: ct})
	if err != nil {
		return ObjectInfo{}, mapS3Error("put", err)
	}
	outSize := up.Size
	if outSize == 0 && size > 0 {
		outSize = size
	}
	lastMod := up.LastModified
	if lastMod.IsZero() {
		lastMod = time.Now()
	}
	return ObjectInfo{
		Key:          key,
		Size:         outSize,
		ContentType:  ct,
		ETag:         strings.Trim(up.ETag, "\""),
		LastModified: lastMod.UTC(),
	}, nil
}

// Get 打开对象读取流；先 GetObject 再 Stat 校验对象存在性（404 → ErrNotFound）。
// 调用方负责 Close。
func (s *S3Store) Get(ctx context.Context, key string) (io.ReadCloser, ObjectInfo, error) {
	ctx = contextOrBackground(ctx)
	if err := requireTenantKey(ctx, key); err != nil {
		return nil, ObjectInfo{}, err
	}
	obj, err := s.client.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, ObjectInfo{}, mapS3Error("get", err)
	}
	st, err := obj.Stat()
	if err != nil {
		_ = obj.Close()
		return nil, ObjectInfo{}, mapS3Error("get", err)
	}
	return obj, objectInfoFromMinio(key, st), nil
}

// Stat 返回对象元数据；不存在返回 ErrNotFound。
func (s *S3Store) Stat(ctx context.Context, key string) (ObjectInfo, error) {
	ctx = contextOrBackground(ctx)
	if err := requireTenantKey(ctx, key); err != nil {
		return ObjectInfo{}, err
	}
	st, err := s.client.StatObject(ctx, s.bucket, key, minio.StatObjectOptions{})
	if err != nil {
		return ObjectInfo{}, mapS3Error("stat", err)
	}
	return objectInfoFromMinio(key, st), nil
}

// Delete 删除对象（RemoveObject）；对象不存在不报错（幂等，与 S3 DELETE 语义一致）。
func (s *S3Store) Delete(ctx context.Context, key string) error {
	ctx = contextOrBackground(ctx)
	if err := requireTenantKey(ctx, key); err != nil {
		return err
	}
	if err := s.client.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{}); err != nil {
		return mapS3Error("delete", err)
	}
	return nil
}

// List 按 prefix 前缀列出对象，按 key 升序，最多返回 MaxListObjects 条（超出截断）。
// List 返回的 ContentType 依赖服务端在列举时返回对象属性，可能为空；需要时调用 Stat。
func (s *S3Store) List(ctx context.Context, prefix string) ([]ObjectInfo, error) {
	ctx = contextOrBackground(ctx)
	if err := requireTenantPrefix(ctx, prefix); err != nil {
		return nil, err
	}
	listCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	ch := s.client.ListObjects(listCtx, s.bucket, minio.ListObjectsOptions{
		Prefix:       prefix,
		Recursive:    true,
		WithMetadata: true,
	})
	out := make([]ObjectInfo, 0, 16)
	truncated := false
	for obj := range ch {
		if obj.Err != nil {
			if truncated {
				// 本次主动 cancel 导致的剩余错误，忽略。
				continue
			}
			return nil, mapS3Error("list", obj.Err)
		}
		if obj.Key == "" || strings.HasSuffix(obj.Key, "/") {
			continue
		}
		if len(out) >= MaxListObjects {
			truncated = true
			cancel()
			continue
		}
		out = append(out, objectInfoFromMinio(obj.Key, obj))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

// PresignPut 生成预签名 PUT 请求（Content-Type 纳入签名，调用方必须按 PresignedRequest.Headers 发送）。
func (s *S3Store) PresignPut(ctx context.Context, key string, contentType string, ttl time.Duration) (PresignedRequest, error) {
	ctx = contextOrBackground(ctx)
	if err := requireTenantKey(ctx, key); err != nil {
		return PresignedRequest{}, err
	}
	secs, err := validatePresignTTL(ttl)
	if err != nil {
		return PresignedRequest{}, err
	}
	ct, err := normalizeContentType(contentType)
	if err != nil {
		return PresignedRequest{}, err
	}
	signedHeaders := http.Header{"Content-Type": []string{ct}}
	u, err := s.client.PresignHeader(ctx, http.MethodPut, s.bucket, key, time.Duration(secs)*time.Second, nil, signedHeaders)
	if err != nil {
		return PresignedRequest{}, mapS3Error("presign-put", err)
	}
	return PresignedRequest{
		Method:    http.MethodPut,
		URL:       u.String(),
		Headers:   map[string]string{"Content-Type": ct},
		ExpiresIn: secs,
		ExpiresAt: time.Now().UTC().Add(time.Duration(secs) * time.Second),
	}, nil
}

// PresignGet 生成预签名 GET URL（不校验对象是否存在；调用方需在下载时处理 403/404）。
func (s *S3Store) PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error) {
	ctx = contextOrBackground(ctx)
	if err := requireTenantKey(ctx, key); err != nil {
		return "", err
	}
	secs, err := validatePresignTTL(ttl)
	if err != nil {
		return "", err
	}
	u, err := s.client.PresignedGetObject(ctx, s.bucket, key, time.Duration(secs)*time.Second, nil)
	if err != nil {
		return "", mapS3Error("presign-get", err)
	}
	return u.String(), nil
}
