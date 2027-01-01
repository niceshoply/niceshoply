//go:build integration

// spec: UC-MEDIA-004, UC-MEDIA-005

package integration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image/color"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"niceshoply/api/internal/platform/authctx"
	"niceshoply/api/internal/platform/config"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/objstore"
	"niceshoply/api/internal/platform/tenant"
	"niceshoply/api/internal/server"
)

// ---------- 媒体对象存储（S3）测试辅助 ----------

// mediaObjSkipIfNoS3：未注入 TEST_S3_ENDPOINT 时跳过 S3 分用例；本地模式回归用例不调用本函数、始终运行。
func mediaObjSkipIfNoS3(t *testing.T) {
	t.Helper()
	if strings.TrimSpace(os.Getenv("TEST_S3_ENDPOINT")) == "" {
		t.Skip("integration: TEST_S3_ENDPOINT 未设置，跳过媒体 S3 对象存储用例")
	}
}

// mediaObjS3Server 用 env.cfg 复制体 + TEST_S3_* 配置创建第二个 server 实例（media.Objects 为 *objstore.S3Store）。
func mediaObjS3Server(t *testing.T) (*httptest.Server, *server.Server, objstore.Store, config.Config) {
	t.Helper()
	mediaObjSkipIfNoS3(t)
	s3cfg := objS3Config(t)
	cfg := env.cfg
	cfg.S3Endpoint = s3cfg.S3Endpoint
	cfg.S3Region = s3cfg.S3Region
	cfg.S3Bucket = s3cfg.S3Bucket
	cfg.S3AccessKey = s3cfg.S3AccessKey
	cfg.S3SecretKey = s3cfg.S3SecretKey
	cfg.S3UsePathStyle = s3cfg.S3UsePathStyle
	cfg.RedisURL = "off"
	cfg.MediaRoot = t.TempDir()
	objEnsureBucket(t, cfg)
	srv := server.New(env.db, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	store := srv.Media.Objects
	if store == nil {
		t.Fatalf("integration: S3 启用时 server.Media.Objects 不应为 nil")
	}
	if _, ok := store.(*objstore.S3Store); !ok {
		t.Fatalf("integration: server.Media.Objects = %T，期望 *objstore.S3Store", store)
	}
	return ts, srv, store, cfg
}

func mediaObjRawReq(t *testing.T, baseURL, method, path string, body []byte, contentType string, headers map[string]string) (int, map[string]any) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, baseURL+path, rd)
	if err != nil {
		t.Fatalf("new request %s %s: %v", method, path, err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := env.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	return resp.StatusCode, decodeBody(t, resp)
}

func mediaObjAPI(t *testing.T, baseURL, method, path string, body any, headers map[string]string) (int, map[string]any) {
	t.Helper()
	var raw []byte
	ct := ""
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		raw = b
		ct = "application/json"
	}
	return mediaObjRawReq(t, baseURL, method, path, raw, ct, headers)
}

// mediaObjUpload 在指定 baseURL 上发送 multipart/form-data 上传（字段 file）。
func mediaObjUpload(t *testing.T, baseURL string, hdr map[string]string, filename string, data []byte, declaredCT string) (int, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	h := make(textproto.MIMEHeader)
	esc := strings.ReplaceAll(strings.ReplaceAll(filename, "\\", "\\\\"), `"`, `\"`)
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, esc))
	if declaredCT != "" {
		h.Set("Content-Type", declaredCT)
	}
	part, err := mw.CreatePart(h)
	if err != nil {
		t.Fatalf("create multipart part: %v", err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatalf("write multipart part: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}
	return mediaObjRawReq(t, baseURL, http.MethodPost, "/api/admin/v1/media/assets", buf.Bytes(), mw.FormDataContentType(), hdr)
}

// mediaObjGet 在指定 baseURL 上发送公开 GET（可带 If-None-Match 等请求头），返回状态/字节/响应头。
func mediaObjGet(t *testing.T, baseURL, path string, headers map[string]string) (int, []byte, http.Header) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, baseURL+path, nil)
	if err != nil {
		t.Fatalf("new GET request %s: %v", path, err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := env.client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read GET %s: %v", path, err)
	}
	return resp.StatusCode, b, resp.Header
}

// ---------- UC-MEDIA-004：S3 对象存储模式 ----------

// TestMediaObjstoreS3UploadServeAndDelete：S3 启用时媒体上传写对象存储（key/url 不变）、公开读取返回
// 正确的 Content-Type/字节/ETag（If-None-Match 304）、列表/详情、删除后 DB 与对象都消失且公开读取 404。
func TestMediaObjstoreS3UploadServeAndDelete(t *testing.T) {
	hdr := adminAuth(t)
	ts2, _, store, cfg := mediaObjS3Server(t)
	tenantID := tid()
	ctx := tenant.WithTenant(context.Background(), tenantID)
	t.Cleanup(func() { objCleanupPrefix(t, store, tenantID, "t/"+tenantID+"/media/") })

	pngData := makePNG(t, 4, 3, color.RGBA{R: 21, G: 130, B: 40, A: 255})
	sum := sha256.Sum256(pngData)
	wantHex := hex.EncodeToString(sum[:])

	// 上传：201，url 与本地模式一致（/media/t/{tenant_id}/media/{asset_id}.png）
	st, body := mediaObjUpload(t, ts2.URL, hdr, "s3-photo.png", pngData, "text/html")
	wantStatus(t, st, 201, body, "upload png to S3 media")
	id := s(body["id"])
	if id == "" || s(body["content_type"]) != "image/png" {
		t.Fatalf("unexpected upload response: %v", body)
	}
	wantKey := "t/" + tenantID + "/media/" + id + ".png"
	wantURL := "/media/" + wantKey
	if s(body["url"]) != wantURL {
		t.Fatalf("url = %q, want %q", s(body["url"]), wantURL)
	}

	// DB 记录：storage_key/url/content_type/sha256/size_bytes 不变
	var storageKey, dbURL, dbCT, dbSHA string
	var dbSize int64
	if err := env.db.Pool.QueryRow(context.Background(),
		`SELECT storage_key, url, content_type, sha256, size_bytes FROM media.assets WHERE tenant_id = $1::uuid AND id = $2::uuid`,
		tenantID, id).Scan(&storageKey, &dbURL, &dbCT, &dbSHA, &dbSize); err != nil {
		t.Fatalf("media.assets row: %v", err)
	}
	if storageKey != wantKey || dbURL != wantURL || dbCT != "image/png" || dbSHA != wantHex || dbSize != int64(len(pngData)) {
		t.Fatalf("DB record mismatch: key=%q url=%q ct=%q sha=%q size=%d", storageKey, dbURL, dbCT, dbSHA, dbSize)
	}

	// MinIO 桶内对象存在：size / content-type / etag 正确，字节与上传一致
	info, err := store.Stat(ctx, storageKey)
	if err != nil {
		t.Fatalf("S3 Stat %s: %v", storageKey, err)
	}
	if info.Size != int64(len(pngData)) || info.ContentType != "image/png" || info.ETag == "" {
		t.Fatalf("S3 object info = %+v, want size=%d content_type=image/png non-empty etag", info, len(pngData))
	}
	rc, _, err := store.Get(ctx, storageKey)
	if err != nil {
		t.Fatalf("S3 Get %s: %v", storageKey, err)
	}
	storedBytes, rerr := io.ReadAll(rc)
	_ = rc.Close()
	if rerr != nil || !bytes.Equal(storedBytes, pngData) {
		t.Fatalf("S3 object bytes mismatch (read err=%v)", rerr)
	}

	// S3 模式不在 MediaRoot 写本地文件
	localPath := filepath.Join(cfg.MediaRoot, filepath.FromSlash(storageKey))
	if _, err := os.Stat(localPath); !os.IsNotExist(err) {
		t.Fatalf("S3 模式不应在 MediaRoot 落盘文件 %s (stat err=%v)", localPath, err)
	}

	// 公开 GET：200，字节/Content-Type/Content-Length/ETag/Cache-Control 正确
	gs, gotBytes, gh := mediaObjGet(t, ts2.URL, wantURL, nil)
	wantStatus(t, gs, 200, map[string]any{}, "public GET S3 media")
	if !bytes.Equal(gotBytes, pngData) {
		t.Fatal("S3 模式公开读取字节与上传不一致")
	}
	if ct := gh.Get("Content-Type"); ct != "image/png" {
		t.Fatalf("Content-Type = %q, want image/png", ct)
	}
	if cl := gh.Get("Content-Length"); cl != strconv.Itoa(len(pngData)) {
		t.Fatalf("Content-Length = %q, want %d", cl, len(pngData))
	}
	wantETag := `"` + info.ETag + `"`
	if et := gh.Get("ETag"); et != wantETag {
		t.Fatalf("ETag = %q, want %q", et, wantETag)
	}
	if cc := gh.Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
		t.Fatalf("Cache-Control = %q", cc)
	}
	if xcto := gh.Get("X-Content-Type-Options"); xcto != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", xcto)
	}

	// If-None-Match：匹配 ETag → 304 空体且保留 ETag；不匹配 → 200 正常返回
	ns, nb, nh := mediaObjGet(t, ts2.URL, wantURL, map[string]string{"If-None-Match": gh.Get("ETag")})
	if ns != 304 {
		t.Fatalf("If-None-Match 匹配 status = %d, want 304", ns)
	}
	if len(nb) != 0 {
		t.Fatalf("If-None-Match 304 body len = %d, want 0", len(nb))
	}
	if nh.Get("ETag") != wantETag {
		t.Fatalf("304 ETag = %q, want %q", nh.Get("ETag"), wantETag)
	}
	ms, mb, _ := mediaObjGet(t, ts2.URL, wantURL, map[string]string{"If-None-Match": `"not-the-etag"`})
	if ms != 200 || !bytes.Equal(mb, pngData) {
		t.Fatalf("If-None-Match 不匹配 = (status=%d, len=%d), want (200, %d)", ms, len(mb), len(pngData))
	}

	// 管理端列表包含该资产；详情字段一致
	st, lb := mediaObjAPI(t, ts2.URL, http.MethodGet, "/api/admin/v1/media/assets?limit=100", nil, hdr)
	wantStatus(t, st, 200, lb, "admin list S3 media")
	found := false
	for _, it := range list(lb["items"]) {
		if s(m(it)["id"]) == id {
			found = true
		}
	}
	if !found {
		t.Fatalf("S3 媒体列表缺少资产 %s", id)
	}
	st, detail := mediaObjAPI(t, ts2.URL, http.MethodGet, "/api/admin/v1/media/assets/"+id, nil, hdr)
	wantStatus(t, st, 200, detail, "admin get S3 media")
	if s(detail["url"]) != wantURL || s(detail["sha256"]) != wantHex || s(detail["content_type"]) != "image/png" {
		t.Fatalf("S3 媒体详情不一致: %v", detail)
	}

	// 删除：204 → DB 行与对象均消失 → 公开 GET 404 → 详情/再次删除 404
	st, delBody := mediaObjAPI(t, ts2.URL, http.MethodDelete, "/api/admin/v1/media/assets/"+id, nil, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 204, delBody, "delete S3 media")
	if cnt := sqlInt(t, `SELECT count(*) FROM media.assets WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, id); cnt != 0 {
		t.Fatalf("删除后 media.assets 仍有 %d 行", cnt)
	}
	if _, err := store.Stat(ctx, storageKey); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("删除后 S3 Stat err = %v, want ErrNotFound", err)
	}
	gs, _, _ = mediaObjGet(t, ts2.URL, wantURL, nil)
	if gs != 404 {
		t.Fatalf("删除后公开 GET status = %d, want 404", gs)
	}
	st, gone := mediaObjAPI(t, ts2.URL, http.MethodGet, "/api/admin/v1/media/assets/"+id, nil, hdr)
	wantStatus(t, st, 404, gone, "get deleted S3 media")
	st, goneDel := mediaObjAPI(t, ts2.URL, http.MethodDelete, "/api/admin/v1/media/assets/"+id, nil, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 404, goneDel, "delete missing S3 media")

	// 审计：上传与删除
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'media.asset.uploaded' AND resource_id = $2`, tenantID, id); cnt < 1 {
		t.Fatal("expected media.asset.uploaded audit entry")
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'media.asset.deleted' AND resource_id = $2`, tenantID, id); cnt < 1 {
		t.Fatal("expected media.asset.deleted audit entry")
	}
}

// TestMediaObjstoreS3UploadDBFailureCleansObject：对象 Put 成功后 DB 事务失败（非法 uploaded_by 非 UUID
// 导致 INSERT 类型转换失败）→ 返回错误且已写入对象被清理（对象前缀无残留、DB 无行）。
func TestMediaObjstoreS3UploadDBFailureCleansObject(t *testing.T) {
	_, srv, store, _ := mediaObjS3Server(t)
	tenantID := ids.New()
	ctx := tenant.WithTenant(context.Background(), tenantID)
	prefix := "t/" + tenantID + "/media/"
	defer objCleanupPrefix(t, store, tenantID, prefix)

	// 非法 uploaded_by（非 UUID）：对象 Put 成功，随后 INSERT 的 $11::uuid 转换失败 → 事务失败 → 尽力删除对象。
	badCtx := authctx.WithPrincipal(ctx, authctx.Principal{Kind: authctx.KindAdmin, ID: "not-a-uuid"})
	pngData := makePNG(t, 2, 2, color.RGBA{R: 10, G: 20, B: 30, A: 255})
	if _, err := srv.Media.Upload(badCtx, "rollback.png", pngData); err == nil {
		t.Fatal("Upload 应因 DB 写入失败返回错误")
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM media.assets WHERE tenant_id = $1::uuid`, tenantID); cnt != 0 {
		t.Fatalf("DB 写入失败后不应有 media.assets 行，count=%d", cnt)
	}
	objs, err := store.List(ctx, prefix)
	if err != nil {
		t.Fatalf("S3 List %s: %v", prefix, err)
	}
	if len(objs) != 0 {
		t.Fatalf("DB 写入失败后对象未清理: %+v", objs)
	}
}

// TestMediaLocalFallbackWithoutS3Config：未配置 S3 时 media.Objects 为 nil，保持本地盘模式
// （上传写 MediaRoot、公开 GET 正常、删除后本地文件移除）——本地模式回归用例（不依赖 TEST_S3_*）。
func TestMediaLocalFallbackWithoutS3Config(t *testing.T) {
	if env.srv.Media.Objects != nil {
		t.Fatalf("未配置 S3 时 media.Objects = %T, want nil（本地盘模式）", env.srv.Media.Objects)
	}
	hdr := adminAuth(t)
	pngData := makePNG(t, 3, 2, color.RGBA{R: 7, G: 77, B: 177, A: 255})
	st, body := uploadMedia(t, hdr, "local-fallback.png", pngData, "image/png")
	wantStatus(t, st, 201, body, "local fallback upload")
	id := s(body["id"])
	url := s(body["url"])
	diskPath := filepath.Join(env.cfg.MediaRoot, filepath.FromSlash(strings.TrimPrefix(url, "/media/")))
	onDisk, err := os.ReadFile(diskPath)
	if err != nil {
		t.Fatalf("本地盘模式文件未落盘 %s: %v", diskPath, err)
	}
	if !bytes.Equal(onDisk, pngData) {
		t.Fatal("本地盘模式存储字节与上传不一致")
	}
	gs, got, gh := httpGetBytes(t, url)
	wantStatus(t, gs, 200, map[string]any{}, "local fallback public GET")
	if !bytes.Equal(got, pngData) || gh.Get("Content-Type") != "image/png" {
		t.Fatalf("本地盘模式公开读取不一致: len=%d ct=%q", len(got), gh.Get("Content-Type"))
	}
	st, delBody := api(t, http.MethodDelete, "/api/admin/v1/media/assets/"+id, nil, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 204, delBody, "local fallback delete")
	if _, err := os.Stat(diskPath); !os.IsNotExist(err) {
		t.Fatalf("本地盘模式删除后文件仍存在: %v", err)
	}
}

// ---------- UC-MEDIA-005：S3 半配置装配层拒绝 ----------

// TestServerAssemblyRejectsPartialS3Config：server.New 装配前调用 Config.Validate；仅配置 S3_ENDPOINT
// 或仅配置 S3_BUCKET 时启动失败（panic，错误信息指出 S3_ENDPOINT/S3_BUCKET），不再静默回退本地存储。
func TestServerAssemblyRejectsPartialS3Config(t *testing.T) {
	cases := []struct {
		name     string
		endpoint string
		bucket   string
	}{
		{"endpoint only", "http://127.0.0.1:59000", ""},
		{"bucket only", "", "niceshoply-test"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := env.cfg
			cfg.S3Endpoint = tc.endpoint
			cfg.S3Bucket = tc.bucket
			cfg.RedisURL = "off"
			rec := mediaObjNewServerRecover(env.db, cfg)
			if rec == nil {
				t.Fatal("server.New 应对 S3 半配置报错，不得静默回退本地存储")
			}
			msg := fmt.Sprint(rec)
			if !strings.Contains(msg, "S3_ENDPOINT") || !strings.Contains(msg, "S3_BUCKET") {
				t.Fatalf("server.New 错误信息 = %q，应明确指出 S3_ENDPOINT 与 S3_BUCKET", msg)
			}
		})
	}
}

// mediaObjNewServerRecover 调用 server.New 并捕获 panic（用于断言配置校验失败时快速失败）。
func mediaObjNewServerRecover(d *db.DB, cfg config.Config) (rec any) {
	defer func() { rec = recover() }()
	server.New(d, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return nil
}
