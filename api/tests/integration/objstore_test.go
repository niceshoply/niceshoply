//go:build integration

// spec: UC-OBJ-002, UC-OBJ-003, UC-OBJ-004, UC-OBJ-005
package integration

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"niceshoply/api/internal/platform/config"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/objstore"
	"niceshoply/api/internal/platform/tenant"
)

// objS3Config 读取 verify-api.ps1 注入的 TEST_S3_* 环境变量；缺失直接失败（不允许跳过）。
func objS3Config(t *testing.T) config.Config {
	t.Helper()
	required := []string{
		"TEST_S3_ENDPOINT",
		"TEST_S3_ACCESS_KEY",
		"TEST_S3_SECRET_KEY",
		"TEST_S3_REGION",
		"TEST_S3_BUCKET",
	}
	vals := make(map[string]string, len(required))
	for _, k := range required {
		v := strings.TrimSpace(os.Getenv(k))
		if v == "" {
			t.Fatalf("integration: 缺少环境变量 %s（verify-api.ps1 应注入 TEST_S3_*）", k)
		}
		vals[k] = v
	}
	return config.Config{
		S3Endpoint:     vals["TEST_S3_ENDPOINT"],
		S3Region:       vals["TEST_S3_REGION"],
		S3Bucket:       vals["TEST_S3_BUCKET"],
		S3AccessKey:    vals["TEST_S3_ACCESS_KEY"],
		S3SecretKey:    vals["TEST_S3_SECRET_KEY"],
		S3UsePathStyle: true,
		MediaRoot:      t.TempDir(),
	}
}

// objEnsureBucket 用 minio-go 确保测试桶存在（已存在则忽略）。
func objEnsureBucket(t *testing.T, cfg config.Config) {
	t.Helper()
	endpoint := strings.TrimSpace(cfg.S3Endpoint)
	secure := false
	if strings.Contains(endpoint, "://") {
		u, err := url.Parse(endpoint)
		if err != nil || u.Host == "" {
			t.Fatalf("integration: 非法 TEST_S3_ENDPOINT %q: %v", endpoint, err)
		}
		secure = u.Scheme == "https"
		endpoint = u.Host
	}
	cli, err := minio.New(endpoint, &minio.Options{
		Creds:        credentials.NewStaticV4(cfg.S3AccessKey, cfg.S3SecretKey, ""),
		Secure:       secure,
		Region:       cfg.S3Region,
		BucketLookup: minio.BucketLookupPath,
	})
	if err != nil {
		t.Fatalf("integration: minio client: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	exists, err := cli.BucketExists(ctx, cfg.S3Bucket)
	if err != nil {
		t.Fatalf("integration: bucket exists %s: %v", cfg.S3Bucket, err)
	}
	if exists {
		return
	}
	if err := cli.MakeBucket(ctx, cfg.S3Bucket, minio.MakeBucketOptions{Region: cfg.S3Region}); err != nil {
		resp := minio.ToErrorResponse(err)
		if resp.Code != "BucketAlreadyOwnedByYou" && resp.Code != "BucketAlreadyExists" {
			t.Fatalf("integration: make bucket %s: %v", cfg.S3Bucket, err)
		}
	}
}

func objCtx(tenantID string) context.Context {
	return tenant.WithTenant(context.Background(), tenantID)
}

func objNewS3Store(t *testing.T) (objstore.Store, config.Config) {
	t.Helper()
	cfg := objS3Config(t)
	objEnsureBucket(t, cfg)
	st, err := objstore.New(cfg)
	if err != nil {
		t.Fatalf("integration: objstore.New: %v", err)
	}
	if _, ok := st.(*objstore.S3Store); !ok {
		t.Fatalf("integration: objstore.New 返回 %T，期望 *objstore.S3Store", st)
	}
	return st, cfg
}

// objCleanupPrefix 清理测试租户前缀下的对象；清理失败只记录日志。
func objCleanupPrefix(t *testing.T, st objstore.Store, tenantID, prefix string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(objCtx(tenantID), 15*time.Second)
	defer cancel()
	objs, err := st.List(ctx, prefix)
	if err != nil {
		t.Logf("integration: cleanup list %s: %v", prefix, err)
		return
	}
	for _, o := range objs {
		if err := st.Delete(ctx, o.Key); err != nil {
			t.Logf("integration: cleanup delete %s: %v", o.Key, err)
		}
	}
}

func TestObjstoreS3PutStatGetListDelete(t *testing.T) {
	st, _ := objNewS3Store(t)
	tenantID := ids.New()
	ctx := objCtx(tenantID)
	prefix := objstore.ExtensionPrefix(tenantID, "com.test.w9")
	defer objCleanupPrefix(t, st, tenantID, prefix)

	keyA := prefix + "notes/a.txt"
	keyB := prefix + "notes/b.txt"
	keyC := prefix + "other/c.bin"
	payloadA := []byte("hello objstore s3")
	payloadB := []byte(`{"ok":true}`)
	payloadC := []byte{0x00, 0x01, 0x02, 0xff}

	// 乱序写入，验证 List 排序
	for _, tc := range []struct {
		key  string
		body []byte
		ct   string
	}{
		{keyB, payloadB, "application/json"},
		{keyC, payloadC, "application/octet-stream"},
		{keyA, payloadA, "text/plain"},
	} {
		info, err := st.Put(ctx, tc.key, bytes.NewReader(tc.body), int64(len(tc.body)), tc.ct)
		if err != nil {
			t.Fatalf("put %s: %v", tc.key, err)
		}
		if info.Key != tc.key || info.Size != int64(len(tc.body)) || info.ContentType != tc.ct {
			t.Fatalf("put %s info = %+v", tc.key, info)
		}
		if info.ETag == "" || info.LastModified.IsZero() {
			t.Fatalf("put %s missing etag/last_modified: %+v", tc.key, info)
		}
	}

	// Stat
	si, err := st.Stat(ctx, keyA)
	if err != nil {
		t.Fatalf("stat %s: %v", keyA, err)
	}
	if si.Key != keyA || si.Size != int64(len(payloadA)) || si.ContentType != "text/plain" || si.ETag == "" {
		t.Fatalf("stat %s = %+v", keyA, si)
	}

	// Get 内容一致
	rc, gi, err := st.Get(ctx, keyA)
	if err != nil {
		t.Fatalf("get %s: %v", keyA, err)
	}
	got, rerr := io.ReadAll(rc)
	cerr := rc.Close()
	if rerr != nil || cerr != nil {
		t.Fatalf("read %s: read=%v close=%v", keyA, rerr, cerr)
	}
	if !bytes.Equal(got, payloadA) {
		t.Fatalf("get %s content = %q, want %q", keyA, got, payloadA)
	}
	if gi.Size != int64(len(payloadA)) || gi.ContentType != "text/plain" {
		t.Fatalf("get %s info = %+v", keyA, gi)
	}

	// List：按 key 升序、前缀过滤
	objs, err := st.List(ctx, prefix)
	if err != nil {
		t.Fatalf("list prefix: %v", err)
	}
	wantKeys := []string{keyA, keyB, keyC}
	if len(objs) != len(wantKeys) {
		t.Fatalf("list len = %d, want %d: %+v", len(objs), len(wantKeys), objs)
	}
	for i, want := range wantKeys {
		if objs[i].Key != want {
			t.Fatalf("list[%d].Key = %q, want %q", i, objs[i].Key, want)
		}
	}
	notes, err := st.List(ctx, prefix+"notes/")
	if err != nil || len(notes) != 2 || notes[0].Key != keyA || notes[1].Key != keyB {
		t.Fatalf("list notes = (%+v, %v)", notes, err)
	}
	tenantObjs, err := st.List(ctx, objstore.TenantPrefix(tenantID))
	if err != nil || len(tenantObjs) != 3 {
		t.Fatalf("list tenant prefix = (%d, %v), want 3", len(tenantObjs), err)
	}

	// Delete → Stat/Get ErrNotFound
	if err := st.Delete(ctx, keyA); err != nil {
		t.Fatalf("delete %s: %v", keyA, err)
	}
	if _, err := st.Stat(ctx, keyA); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("stat deleted = %v, want ErrNotFound", err)
	}
	if _, _, err := st.Get(ctx, keyA); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("get deleted = %v, want ErrNotFound", err)
	}
	if err := st.Delete(ctx, keyA); err != nil {
		t.Fatalf("delete idempotent: %v", err)
	}
	after, err := st.List(ctx, prefix)
	if err != nil || len(after) != 2 || after[0].Key != keyB || after[1].Key != keyC {
		t.Fatalf("list after delete = (%+v, %v)", after, err)
	}
}

func TestObjstoreS3PresignPutAndGet(t *testing.T) {
	st, _ := objNewS3Store(t)
	tenantID := ids.New()
	ctx := objCtx(tenantID)
	prefix := objstore.ExtensionPrefix(tenantID, "com.test.w9")
	defer objCleanupPrefix(t, st, tenantID, prefix)

	key := prefix + "presign/upload.json"
	payload := []byte(`{"message":"presigned put"}`)

	// TTL 范围校验
	for _, ttl := range []time.Duration{0, -time.Second, 500 * time.Millisecond, objstore.MaxPresignTTL + time.Second} {
		if _, err := st.PresignPut(ctx, key, "application/json", ttl); !errors.Is(err, objstore.ErrInvalidTTL) {
			t.Fatalf("PresignPut ttl=%v err=%v, want ErrInvalidTTL", ttl, err)
		}
		if _, err := st.PresignGet(ctx, key, ttl); !errors.Is(err, objstore.ErrInvalidTTL) {
			t.Fatalf("PresignGet ttl=%v err=%v, want ErrInvalidTTL", ttl, err)
		}
	}

	req, err := st.PresignPut(ctx, key, "application/json", 2*time.Minute)
	if err != nil {
		t.Fatalf("presign put: %v", err)
	}
	if req.Method != http.MethodPut {
		t.Fatalf("method = %q, want PUT", req.Method)
	}
	if req.URL == "" || !strings.HasPrefix(req.URL, "http") {
		t.Fatalf("url = %q", req.URL)
	}
	if req.Headers["Content-Type"] != "application/json" {
		t.Fatalf("headers = %v, want Content-Type application/json", req.Headers)
	}
	if req.ExpiresIn != 120 {
		t.Fatalf("expires_in = %d, want 120", req.ExpiresIn)
	}
	if !req.ExpiresAt.After(time.Now().UTC()) {
		t.Fatalf("expires_at = %v, want future", req.ExpiresAt)
	}

	client := &http.Client{Timeout: 20 * time.Second}

	// 用真实 HTTP PUT 上传（不改写 URL/Host）
	putReq, err := http.NewRequest(http.MethodPut, req.URL, bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("new put request: %v", err)
	}
	for k, v := range req.Headers {
		putReq.Header.Set(k, v)
	}
	putResp, err := client.Do(putReq)
	if err != nil {
		t.Fatalf("presigned PUT: %v", err)
	}
	putBody, _ := io.ReadAll(putResp.Body)
	_ = putResp.Body.Close()
	if putResp.StatusCode != http.StatusOK {
		t.Fatalf("presigned PUT status=%d body=%s", putResp.StatusCode, putBody)
	}

	// Get 验证内容与 Content-Type
	si, err := st.Stat(ctx, key)
	if err != nil {
		t.Fatalf("stat after presigned put: %v", err)
	}
	if si.Size != int64(len(payload)) || si.ContentType != "application/json" {
		t.Fatalf("stat after presigned put = %+v", si)
	}
	rc, _, err := st.Get(ctx, key)
	if err != nil {
		t.Fatalf("get after presigned put: %v", err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(got, payload) {
		t.Fatalf("content after presigned put = %q, want %q", got, payload)
	}

	// PresignGet 命中：200 与内容一致
	getURL, err := st.PresignGet(ctx, key, time.Minute)
	if err != nil {
		t.Fatalf("presign get: %v", err)
	}
	getResp, err := client.Get(getURL)
	if err != nil {
		t.Fatalf("presigned GET: %v", err)
	}
	getBody, _ := io.ReadAll(getResp.Body)
	_ = getResp.Body.Close()
	if getResp.StatusCode != http.StatusOK {
		t.Fatalf("presigned GET status=%d body=%s", getResp.StatusCode, getBody)
	}
	if !bytes.Equal(getBody, payload) {
		t.Fatalf("presigned GET content = %q, want %q", getBody, payload)
	}

	// 不存在对象：403/404
	missingURL, err := st.PresignGet(ctx, prefix+"presign/missing.json", time.Minute)
	if err != nil {
		t.Fatalf("presign get missing: %v", err)
	}
	missResp, err := client.Get(missingURL)
	if err != nil {
		t.Fatalf("GET missing: %v", err)
	}
	_ = missResp.Body.Close()
	if missResp.StatusCode != http.StatusNotFound && missResp.StatusCode != http.StatusForbidden {
		t.Fatalf("presigned GET missing status=%d, want 403/404", missResp.StatusCode)
	}

	// 过期 URL（1s TTL + 等待 1.5s）→ 403
	expiredURL, err := st.PresignGet(ctx, key, time.Second)
	if err != nil {
		t.Fatalf("presign get 1s ttl: %v", err)
	}
	time.Sleep(1500 * time.Millisecond)
	expResp, err := client.Get(expiredURL)
	if err != nil {
		t.Fatalf("GET expired: %v", err)
	}
	_ = expResp.Body.Close()
	if expResp.StatusCode != http.StatusForbidden {
		t.Fatalf("presigned GET expired status=%d, want 403", expResp.StatusCode)
	}
}

func TestObjstoreS3TenantIsolationAndExtensionKeyLayout(t *testing.T) {
	st, _ := objNewS3Store(t)
	tenantA := ids.New()
	tenantB := ids.New()
	ctxA := objCtx(tenantA)
	ctxB := objCtx(tenantB)

	prefixA := objstore.ExtensionPrefix(tenantA, "com.test.w9")
	if want := "t/" + tenantA + "/extensions/com.test.w9/"; prefixA != want {
		t.Fatalf("ExtensionPrefix = %q, want %q", prefixA, want)
	}
	keyA, err := objstore.ExtensionKey(tenantA, "com.test.w9", "docs/readme.txt")
	if err != nil {
		t.Fatalf("ExtensionKey: %v", err)
	}
	if keyA != prefixA+"docs/readme.txt" {
		t.Fatalf("ExtensionKey = %q, want %q", keyA, prefixA+"docs/readme.txt")
	}
	if _, err := objstore.ExtensionKey(tenantA, "com.test.w9", "../escape.txt"); !errors.Is(err, objstore.ErrInvalidKey) {
		t.Fatalf("ExtensionKey traversal err = %v, want ErrInvalidKey", err)
	}

	defer objCleanupPrefix(t, st, tenantA, prefixA)
	payload := []byte("tenant-a-secret")
	if _, err := st.Put(ctxA, keyA, bytes.NewReader(payload), int64(len(payload)), "text/plain"); err != nil {
		t.Fatalf("put tenant A: %v", err)
	}

	// 租户 B 对租户 A 的对象/前缀全部 ErrInvalidKey
	checks := []struct {
		name string
		err  error
	}{
		{"put", func() error {
			_, err := st.Put(ctxB, keyA, bytes.NewReader([]byte("x")), 1, "text/plain")
			return err
		}()},
		{"get", func() error {
			_, _, err := st.Get(ctxB, keyA)
			return err
		}()},
		{"stat", func() error {
			_, err := st.Stat(ctxB, keyA)
			return err
		}()},
		{"delete", st.Delete(ctxB, keyA)},
		{"presign-put", func() error {
			_, err := st.PresignPut(ctxB, keyA, "text/plain", time.Minute)
			return err
		}()},
		{"presign-get", func() error {
			_, err := st.PresignGet(ctxB, keyA, time.Minute)
			return err
		}()},
		{"list-prefix", func() error {
			_, err := st.List(ctxB, prefixA)
			return err
		}()},
		{"list-tenant", func() error {
			_, err := st.List(ctxB, objstore.TenantPrefix(tenantA))
			return err
		}()},
	}
	for _, c := range checks {
		if !errors.Is(c.err, objstore.ErrInvalidKey) {
			t.Fatalf("tenant B %s on tenant A key: err=%v, want ErrInvalidKey", c.name, c.err)
		}
	}

	// 租户 A 的对象未被删除且仍可读
	rc, _, err := st.Get(ctxA, keyA)
	if err != nil {
		t.Fatalf("get tenant A after B attempts: %v", err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(got, payload) {
		t.Fatalf("tenant A content = %q, want %q", got, payload)
	}

	// 租户 B 自己的命名空间可列出（空）
	objsB, err := st.List(ctxB, objstore.TenantPrefix(tenantB))
	if err != nil || len(objsB) != 0 {
		t.Fatalf("tenant B list = (%d, %v), want 0", len(objsB), err)
	}
	// 租户 A 访问租户 B / 无租户前缀 key 也拒绝
	if _, err := st.Stat(ctxA, objstore.TenantPrefix(tenantB)+"extensions/com.test.w9/x.txt"); !errors.Is(err, objstore.ErrInvalidKey) {
		t.Fatalf("tenant A stat tenant B key err = %v, want ErrInvalidKey", err)
	}
	if _, err := st.Stat(ctxA, "catalog/product/x.png"); !errors.Is(err, objstore.ErrInvalidKey) {
		t.Fatalf("tenant A stat tenantless key err = %v, want ErrInvalidKey", err)
	}
}

func TestObjstoreLocalFallbackWhenS3Disabled(t *testing.T) {
	mediaRoot := t.TempDir()
	st, err := objstore.New(config.Config{MediaRoot: mediaRoot})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, ok := st.(*objstore.LocalStore); !ok {
		t.Fatalf("New 应返回 *objstore.LocalStore，得到 %T", st)
	}
	tenantID := ids.New()
	ctx := objCtx(tenantID)
	key, err := objstore.ExtensionKey(tenantID, "com.test.w9", "local/hello.txt")
	if err != nil {
		t.Fatalf("ExtensionKey: %v", err)
	}
	payload := []byte("local fallback")
	if _, err := st.Put(ctx, key, bytes.NewReader(payload), int64(len(payload)), "text/plain"); err != nil {
		t.Fatalf("put: %v", err)
	}
	si, err := st.Stat(ctx, key)
	if err != nil || si.Size != int64(len(payload)) || si.ContentType != "text/plain" {
		t.Fatalf("stat = (%+v, %v)", si, err)
	}
	rc, _, err := st.Get(ctx, key)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(got, payload) {
		t.Fatalf("get content = %q, want %q", got, payload)
	}
	objs, err := st.List(ctx, objstore.ExtensionPrefix(tenantID, "com.test.w9"))
	if err != nil || len(objs) != 1 || objs[0].Key != key {
		t.Fatalf("list = (%+v, %v), want [%s]", objs, err, key)
	}
	if _, err := st.PresignGet(ctx, key, time.Minute); !errors.Is(err, objstore.ErrPresignUnsupported) {
		t.Fatalf("local PresignGet err = %v, want ErrPresignUnsupported", err)
	}
	if err := st.Delete(ctx, key); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := st.Stat(ctx, key); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("stat after delete = %v, want ErrNotFound", err)
	}

	// endpoint 存在但 bucket 为空 → 仍回退本地
	st2, err := objstore.New(config.Config{S3Endpoint: "http://127.0.0.1:59000", MediaRoot: t.TempDir()})
	if err != nil {
		t.Fatalf("New partial s3: %v", err)
	}
	if _, ok := st2.(*objstore.LocalStore); !ok {
		t.Fatalf("部分 S3 配置应回退本地，得到 %T", st2)
	}
}
