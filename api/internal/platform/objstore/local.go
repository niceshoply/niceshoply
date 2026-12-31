package objstore

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// localMetaDir 本地元数据旁路目录名（位于 root 下）。租户作用域对象 key 必须以 t/ 开头，
// 因此该目录不会与任何合法对象 key 冲突。
const localMetaDir = "_meta"

type localMeta struct {
	ContentType string `json:"content_type"`
	ETag        string `json:"etag,omitempty"`
	SHA256      string `json:"sha256,omitempty"`
}

// LocalStore 本地磁盘回退适配器（无 S3 配置的开发/测试环境）。
//
// 写入语义：临时文件 + rename 原子落盘；内容与元数据（Content-Type/ETag/SHA256）分两个文件落盘，
// 元数据位于 <root>/_meta/<key>.json（写入失败时回滚对象文件）。不做版本化：同 key 覆盖写；
// “不可覆盖已发布对象”由调用方通过版本化 key 保证。预签名不支持，返回 ErrPresignUnsupported。
//
// 路径安全：key 经 ValidateKey + filepath.Rel 限定在 root 内，并逐段 Lstat 拒绝符号链接组件。
// 限制：root 本身须由受信任的部署配置指定；本适配器假定 host 上没有恶意本地用户与 root 竞争
// 创建符号链接（检查与写入之间存在 TOCTOU 窗口）。List 跳过非常规文件（含符号链接）。
type LocalStore struct {
	root    string
	metaDir string
}

// NewLocal 创建本地适配器，root 为空时默认 ./data/media/objects。构造不创建目录。
func NewLocal(root string) (*LocalStore, error) {
	root = strings.TrimSpace(root)
	if root == "" {
		root = filepath.Join(".", "data", "media", "objects")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("objstore: local root: %w", err)
	}
	return &LocalStore{root: abs, metaDir: filepath.Join(abs, localMetaDir)}, nil
}

// Root 返回本地存储根目录的绝对路径。
func (s *LocalStore) Root() string { return s.root }

// relInsideRoot 校验 p 位于 root 内（非 root 本身），返回相对路径。
func relInsideRoot(root, p string) (string, error) {
	rel, err := filepath.Rel(root, p)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("%w: path escapes store root", ErrInvalidKey)
	}
	return rel, nil
}

// resolve 将对象 key 解析为 root 内的绝对路径，并拒绝路径穿越与符号链接组件。
func (s *LocalStore) resolve(key string) (string, error) {
	if err := ValidateKey(key); err != nil {
		return "", err
	}
	full := filepath.Join(s.root, filepath.FromSlash(key))
	if _, err := relInsideRoot(s.root, full); err != nil {
		return "", err
	}
	// 逐段 Lstat 已存在的组件：拒绝符号链接，拒绝把已存在的非目录文件当作父目录。
	cur := s.root
	segs := strings.Split(key, "/")
	for i, seg := range segs {
		cur = filepath.Join(cur, seg)
		fi, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				break
			}
			return "", fmt.Errorf("objstore: local path check: %w", err)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%w: symlink component not allowed", ErrInvalidKey)
		}
		if i < len(segs)-1 && !fi.IsDir() {
			return "", fmt.Errorf("%w: path component is not a directory", ErrInvalidKey)
		}
	}
	return full, nil
}

func (s *LocalStore) metaPath(key string) string {
	return filepath.Join(s.metaDir, filepath.FromSlash(key)+".json")
}

func (s *LocalStore) readMeta(key string) localMeta {
	b, err := os.ReadFile(s.metaPath(key))
	if err != nil {
		return localMeta{}
	}
	var m localMeta
	if err := json.Unmarshal(b, &m); err != nil {
		return localMeta{}
	}
	return m
}

func (s *LocalStore) writeMeta(key string, m localMeta) error {
	p := s.metaPath(key)
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("objstore: local meta: %w", err)
	}
	b, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("objstore: local meta: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".objstore-meta-*")
	if err != nil {
		return fmt.Errorf("objstore: local meta: %w", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("objstore: local meta: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("objstore: local meta: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("objstore: local meta: %w", err)
	}
	if err := os.Rename(tmpName, p); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("objstore: local meta: %w", err)
	}
	return nil
}

func (s *LocalStore) infoFromFile(key string, fi os.FileInfo) ObjectInfo {
	meta := s.readMeta(key)
	ct := meta.ContentType
	if ct == "" {
		if guessed := mime.TypeByExtension(filepath.Ext(key)); guessed != "" {
			ct = guessed
		} else {
			ct = DefaultContentType
		}
	}
	return ObjectInfo{
		Key:          key,
		Size:         fi.Size(),
		ContentType:  ct,
		ETag:         meta.ETag,
		SHA256:       meta.SHA256,
		LastModified: fi.ModTime().UTC(),
	}
}

// Put 原子写入对象：写临时文件 → fsync → rename；随后写元数据旁路文件。
func (s *LocalStore) Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) (ObjectInfo, error) {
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
	if err := ctx.Err(); err != nil {
		return ObjectInfo{}, fmt.Errorf("objstore: local put: %w", err)
	}
	target, err := s.resolve(key)
	if err != nil {
		return ObjectInfo{}, err
	}
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return ObjectInfo{}, fmt.Errorf("objstore: local put: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".objstore-tmp-*")
	if err != nil {
		return ObjectInfo{}, fmt.Errorf("objstore: local put: %w", err)
	}
	tmpName := tmp.Name()
	removeTmp := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	md5h := md5.New()
	shah := sha256.New()
	n, err := copyWithContext(ctx, io.MultiWriter(tmp, md5h, shah), r)
	if err != nil {
		removeTmp()
		return ObjectInfo{}, fmt.Errorf("objstore: local put: %w", err)
	}
	if size >= 0 && n != size {
		removeTmp()
		return ObjectInfo{}, fmt.Errorf("%w: declared %d, read %d", ErrSizeMismatch, size, n)
	}
	if err := tmp.Sync(); err != nil {
		removeTmp()
		return ObjectInfo{}, fmt.Errorf("objstore: local put: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return ObjectInfo{}, fmt.Errorf("objstore: local put: %w", err)
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		_ = os.Remove(tmpName)
		return ObjectInfo{}, fmt.Errorf("objstore: local put: %w", err)
	}
	if err := os.Rename(tmpName, target); err != nil {
		_ = os.Remove(tmpName)
		return ObjectInfo{}, fmt.Errorf("objstore: local put: %w", err)
	}
	meta := localMeta{
		ContentType: ct,
		ETag:        hex.EncodeToString(md5h.Sum(nil)),
		SHA256:      hex.EncodeToString(shah.Sum(nil)),
	}
	if err := s.writeMeta(key, meta); err != nil {
		_ = os.Remove(target)
		return ObjectInfo{}, err
	}
	lastMod := time.Now().UTC()
	if fi, err := os.Stat(target); err == nil {
		lastMod = fi.ModTime().UTC()
	}
	return ObjectInfo{
		Key:          key,
		Size:         n,
		ContentType:  ct,
		ETag:         meta.ETag,
		SHA256:       meta.SHA256,
		LastModified: lastMod,
	}, nil
}

// Get 打开对象文件；不存在返回 ErrNotFound。调用方负责 Close。
func (s *LocalStore) Get(ctx context.Context, key string) (io.ReadCloser, ObjectInfo, error) {
	ctx = contextOrBackground(ctx)
	if err := requireTenantKey(ctx, key); err != nil {
		return nil, ObjectInfo{}, err
	}
	if err := ctx.Err(); err != nil {
		return nil, ObjectInfo{}, fmt.Errorf("objstore: local get: %w", err)
	}
	p, err := s.resolve(key)
	if err != nil {
		return nil, ObjectInfo{}, err
	}
	f, err := os.Open(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ObjectInfo{}, fmt.Errorf("%w: local object", ErrNotFound)
		}
		return nil, ObjectInfo{}, fmt.Errorf("objstore: local get: %w", err)
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, ObjectInfo{}, fmt.Errorf("objstore: local get: %w", err)
	}
	if !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, ObjectInfo{}, fmt.Errorf("%w: local object", ErrNotFound)
	}
	return f, s.infoFromFile(key, fi), nil
}

// Stat 返回对象元数据；不存在返回 ErrNotFound。
func (s *LocalStore) Stat(ctx context.Context, key string) (ObjectInfo, error) {
	ctx = contextOrBackground(ctx)
	if err := requireTenantKey(ctx, key); err != nil {
		return ObjectInfo{}, err
	}
	if err := ctx.Err(); err != nil {
		return ObjectInfo{}, fmt.Errorf("objstore: local stat: %w", err)
	}
	p, err := s.resolve(key)
	if err != nil {
		return ObjectInfo{}, err
	}
	fi, err := os.Lstat(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ObjectInfo{}, fmt.Errorf("%w: local object", ErrNotFound)
		}
		return ObjectInfo{}, fmt.Errorf("objstore: local stat: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return ObjectInfo{}, fmt.Errorf("%w: local object", ErrNotFound)
	}
	return s.infoFromFile(key, fi), nil
}

// Delete 删除对象及其元数据；对象不存在返回 nil（幂等）。
func (s *LocalStore) Delete(ctx context.Context, key string) error {
	ctx = contextOrBackground(ctx)
	if err := requireTenantKey(ctx, key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("objstore: local delete: %w", err)
	}
	p, err := s.resolve(key)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("objstore: local delete: %w", err)
	}
	if err := os.Remove(s.metaPath(key)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("objstore: local delete: %w", err)
	}
	return nil
}

// List 按 prefix 前缀列出对象，按 key 升序，最多返回 MaxListObjects 条；跳过符号链接等非常规文件。
func (s *LocalStore) List(ctx context.Context, prefix string) ([]ObjectInfo, error) {
	ctx = contextOrBackground(ctx)
	if err := requireTenantPrefix(ctx, prefix); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("objstore: local list: %w", err)
	}
	baseRel := prefix
	if !strings.HasSuffix(baseRel, "/") {
		baseRel = path.Dir(baseRel)
	}
	baseRel = strings.TrimSuffix(baseRel, "/")
	basePath := s.root
	if baseRel != "" && baseRel != "." {
		basePath = filepath.Join(s.root, filepath.FromSlash(baseRel))
		if _, err := relInsideRoot(s.root, basePath); err != nil {
			return nil, err
		}
	}
	fi, err := os.Lstat(basePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []ObjectInfo{}, nil
		}
		return nil, fmt.Errorf("objstore: local list: %w", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return []ObjectInfo{}, nil
	}
	out := make([]ObjectInfo, 0, 16)
	walkErr := filepath.WalkDir(basePath, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			if p == s.metaDir {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(s.root, p)
		if err != nil {
			return err
		}
		key := filepath.ToSlash(rel)
		if !strings.HasPrefix(key, prefix) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		out = append(out, s.infoFromFile(key, info))
		return nil
	})
	if walkErr != nil {
		if errors.Is(walkErr, os.ErrNotExist) {
			return []ObjectInfo{}, nil
		}
		if errors.Is(walkErr, context.Canceled) || errors.Is(walkErr, context.DeadlineExceeded) {
			return nil, fmt.Errorf("objstore: local list: %w", walkErr)
		}
		return nil, fmt.Errorf("objstore: local list: %w", walkErr)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	if len(out) > MaxListObjects {
		out = out[:MaxListObjects]
	}
	return out, nil
}

// PresignPut 本地适配器不支持预签名：参数校验通过后返回 ErrPresignUnsupported。
func (s *LocalStore) PresignPut(ctx context.Context, key string, contentType string, ttl time.Duration) (PresignedRequest, error) {
	ctx = contextOrBackground(ctx)
	if err := requireTenantKey(ctx, key); err != nil {
		return PresignedRequest{}, err
	}
	if _, err := validatePresignTTL(ttl); err != nil {
		return PresignedRequest{}, err
	}
	if _, err := normalizeContentType(contentType); err != nil {
		return PresignedRequest{}, err
	}
	return PresignedRequest{}, ErrPresignUnsupported
}

// PresignGet 本地适配器不支持预签名：参数校验通过后返回 ErrPresignUnsupported。
func (s *LocalStore) PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error) {
	ctx = contextOrBackground(ctx)
	if err := requireTenantKey(ctx, key); err != nil {
		return "", err
	}
	if _, err := validatePresignTTL(ttl); err != nil {
		return "", err
	}
	return "", ErrPresignUnsupported
}

// copyWithContext 以固定缓冲区拷贝并在每轮检查 ctx 取消/超时。
func copyWithContext(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	buf := make([]byte, 32*1024)
	var written int64
	for {
		if err := ctx.Err(); err != nil {
			return written, err
		}
		nr, rerr := src.Read(buf)
		if nr > 0 {
			nw, werr := dst.Write(buf[:nr])
			if nw > 0 {
				written += int64(nw)
			}
			if werr != nil {
				return written, werr
			}
			if nw != nr {
				return written, io.ErrShortWrite
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return written, nil
			}
			return written, rerr
		}
	}
}
