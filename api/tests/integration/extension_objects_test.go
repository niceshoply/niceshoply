//go:build integration

// spec: UC-EXT-009, UC-EXT-010, UC-EXT-011
package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	extapp "niceshoply/api/internal/extension/app"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/objstore"
	"niceshoply/api/internal/platform/tenant"
	"niceshoply/api/internal/server"
)

const extObjContentType = "text/plain"

func extObjManifest(pluginID string) map[string]any {
	m := extBaseManifest(pluginID, "retain")
	m["capabilities"] = []any{"storage:object"}
	m["oauth"] = map[string]any{
		"authorizeUrl": "https://ext.example.test/oauth/authorize",
		"tokenUrl":     "https://ext.example.test/oauth/token",
		"scopes":       []any{"storage:object"},
	}
	if data, ok := m["data"].(map[string]any); ok {
		data["kv"] = false
		data["objects"] = true
	}
	return m
}

// extObjS3Server 用 env.cfg 复制体 + TEST_S3_* 配置创建第二个 server 实例（S3Store 预签名可用）。
func extObjS3Server(t *testing.T) (*httptest.Server, objstore.Store) {
	t.Helper()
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
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := server.New(env.db, cfg, logger)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	st, err := objstore.New(cfg)
	if err != nil {
		t.Fatalf("integration: objstore.New(S3 cfg): %v", err)
	}
	if _, ok := st.(*objstore.S3Store); !ok {
		t.Fatalf("integration: objstore.New 返回 %T，期望 *objstore.S3Store", st)
	}
	return ts, st
}

func extObjInstallEnableToken(t *testing.T, adminHdr map[string]string, pluginID string) string {
	t.Helper()
	st, inst := extInstallAPI(t, adminHdr, extObjManifest(pluginID), nil)
	wantStatus(t, st, 201, inst, "install object extension "+pluginID)
	instID := s(inst["id"])
	st, en := extEnableAPI(t, adminHdr, instID)
	wantStatus(t, st, 200, en, "enable object extension "+pluginID)
	access, _ := extTokenFor(t, adminHdr, pluginID, "storage:object")
	return access
}

func extObjAPI(t *testing.T, baseURL, method, path string, body any, headers map[string]string) (int, map[string]any) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, baseURL+path, rd)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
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

func extObjPresignUpload(t *testing.T, baseURL, access, idem string, body any) (int, map[string]any) {
	t.Helper()
	return extObjAPI(t, baseURL, http.MethodPost, "/api/ext/v1/data/objects/presign-upload", body,
		with(bearer(access), "Idempotency-Key", idem))
}

func extObjPresignDownload(t *testing.T, baseURL, access string, body any) (int, map[string]any) {
	t.Helper()
	return extObjAPI(t, baseURL, http.MethodPost, "/api/ext/v1/data/objects/presign-download", body, bearer(access))
}

func extObjDelete(t *testing.T, baseURL, access, idem, keyQuery string) (int, map[string]any) {
	t.Helper()
	headers := bearer(access)
	if idem != "" {
		headers = with(headers, "Idempotency-Key", idem)
	}
	return extObjAPI(t, baseURL, http.MethodDelete, "/api/ext/v1/data/objects"+keyQuery, nil, headers)
}

// extObjPutPresigned 用真实 HTTP PUT 按返回的 headers 上传内容到预签名 URL。
func extObjPutPresigned(t *testing.T, url string, headers map[string]any, payload []byte) {
	t.Helper()
	client := &http.Client{Timeout: 20 * time.Second}
	req, err := http.NewRequest(http.MethodPut, url, bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("new presigned PUT: %v", err)
	}
	for k, v := range headers {
		req.Header.Set(k, s(v))
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("presigned PUT: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("presigned PUT status=%d body=%s", resp.StatusCode, body)
	}
}

// extObjGetPresigned 用真实 HTTP GET 下载预签名 URL 内容。
func extObjGetPresigned(t *testing.T, url string) (int, []byte, string) {
	t.Helper()
	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		t.Fatalf("presigned GET: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	ct := resp.Header.Get("Content-Type")
	_ = resp.Body.Close()
	return resp.StatusCode, body, ct
}

func extObjCleanup(t *testing.T, st objstore.Store, tenantID, prefix string) {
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

func extObjExpiresAt(t *testing.T, body map[string]any) time.Time {
	t.Helper()
	raw := s(body["expires_at"])
	at, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		t.Fatalf("expires_at %q parse: %v", raw, err)
	}
	now := time.Now().UTC()
	if !at.After(now.Add(-2 * time.Second)) {
		t.Fatalf("expires_at %v must be in the future (now=%v)", at, now)
	}
	if at.After(now.Add(315 * time.Second)) {
		t.Fatalf("expires_at %v exceeds expected 300s TTL window", at)
	}
	return at
}

// UC-EXT-009：presign-upload 返回 200 及契约字段（url/method=PUT/headers/object_key 前缀/expires_at），
// 真实 PUT 上传成功；已存在对象 409 CONFLICT_OBJECT_EXISTS；请求校验 400/413；缺 Idempotency-Key 400。
func TestExtensionObjectPresignUpload(t *testing.T) {
	adminHdr := adminAuth(t)
	ts2, st := extObjS3Server(t)
	pluginID := extPluginID()
	access := extObjInstallEnableToken(t, adminHdr, pluginID)
	tenantID := tid()
	prefix := "t/" + tenantID + "/extensions/" + pluginID + "/"
	defer extObjCleanup(t, st, tenantID, prefix)

	payload := []byte("hello niceshoply objects")
	keyName := "docs/hello.txt"
	body := map[string]any{"key": keyName, "content_type": extObjContentType, "size_bytes": len(payload)}
	idem := idemKey()

	status, resp := extObjPresignUpload(t, ts2.URL, access, idem, body)
	wantStatus(t, status, 200, resp, "presign upload")
	upURL := s(resp["url"])
	if !strings.HasPrefix(upURL, "http") {
		t.Fatalf("presign upload url = %q, want absolute http url", upURL)
	}
	if s(resp["method"]) != http.MethodPut {
		t.Fatalf("presign upload method = %q, want PUT", s(resp["method"]))
	}
	headers := m(resp["headers"])
	if s(headers["Content-Type"]) != extObjContentType {
		t.Fatalf("presign upload headers = %v, want Content-Type %s", headers, extObjContentType)
	}
	if s(resp["object_key"]) != prefix+keyName {
		t.Fatalf("object_key = %q, want %q", s(resp["object_key"]), prefix+keyName)
	}
	extObjExpiresAt(t, resp)

	// 同 Idempotency-Key 重放：返回同一预签名响应（不重新计算/不触发 409）。
	status, replay := extObjPresignUpload(t, ts2.URL, access, idem, body)
	wantStatus(t, status, 200, replay, "presign upload idempotent replay")
	if s(replay["object_key"]) != s(resp["object_key"]) || s(replay["url"]) != upURL {
		t.Fatalf("idempotent replay mismatch: %v vs %v", replay, resp)
	}

	// 按返回的 headers 真实 PUT 上传。
	extObjPutPresigned(t, upURL, headers, payload)
	info, err := st.Stat(objCtx(tenantID), prefix+keyName)
	if err != nil {
		t.Fatalf("stat after presigned PUT: %v", err)
	}
	if info.Size != int64(len(payload)) || info.ContentType != extObjContentType {
		t.Fatalf("stat after PUT = %+v, want size=%d content_type=%s", info, len(payload), extObjContentType)
	}

	// 已存在对象不可覆盖：新 Idempotency-Key 再 presign-upload 同名 key → 409 CONFLICT_OBJECT_EXISTS。
	status, conflict := extObjPresignUpload(t, ts2.URL, access, idemKey(), body)
	wantStatus(t, status, 409, conflict, "presign upload existing object")
	wantErrCode(t, conflict, "CONFLICT_OBJECT_EXISTS")

	// 上界 size_bytes=10485760 合法（只签名不上传）。
	status, maxResp := extObjPresignUpload(t, ts2.URL, access, idemKey(), map[string]any{
		"key": "docs/max.pdf", "content_type": "application/pdf", "size_bytes": 10485760,
	})
	wantStatus(t, status, 200, maxResp, "presign upload max size boundary")

	// 请求体校验：缺字段 → REQUIRED_FIELD；非法值 → VALIDATION_FAILED；超限 → 413 EXT_QUOTA_EXCEEDED。
	cases := []struct {
		name   string
		body   any
		status int
		code   string
	}{
		{"invalid content type", map[string]any{"key": "a.txt", "content_type": "text/html", "size_bytes": 10}, 400, "VALIDATION_FAILED"},
		{"missing key", map[string]any{"content_type": extObjContentType, "size_bytes": 10}, 400, "VALIDATION_REQUIRED_FIELD"},
		{"empty key", map[string]any{"key": "", "content_type": extObjContentType, "size_bytes": 10}, 400, "VALIDATION_FAILED"},
		{"dotdot segment", map[string]any{"key": "docs/../evil.txt", "content_type": extObjContentType, "size_bytes": 10}, 400, "VALIDATION_FAILED"},
		{"dotdot prefix", map[string]any{"key": "../escape.txt", "content_type": extObjContentType, "size_bytes": 10}, 400, "VALIDATION_FAILED"},
		{"leading slash", map[string]any{"key": "/abs.txt", "content_type": extObjContentType, "size_bytes": 10}, 400, "VALIDATION_FAILED"},
		{"encoded traversal", map[string]any{"key": "a%2e%2e/b.txt", "content_type": extObjContentType, "size_bytes": 10}, 400, "VALIDATION_FAILED"},
		{"backslash", map[string]any{"key": "a\\b.txt", "content_type": extObjContentType, "size_bytes": 10}, 400, "VALIDATION_FAILED"},
		{"key too long", map[string]any{"key": strings.Repeat("a", 501), "content_type": extObjContentType, "size_bytes": 10}, 400, "VALIDATION_FAILED"},
		{"size zero", map[string]any{"key": "a.txt", "content_type": extObjContentType, "size_bytes": 0}, 400, "VALIDATION_FAILED"},
		{"size negative", map[string]any{"key": "a.txt", "content_type": extObjContentType, "size_bytes": -1}, 400, "VALIDATION_FAILED"},
		{"size too large", map[string]any{"key": "a.txt", "content_type": extObjContentType, "size_bytes": 10485761}, 413, "EXT_QUOTA_EXCEEDED"},
		{"missing content type", map[string]any{"key": "a.txt", "size_bytes": 10}, 400, "VALIDATION_REQUIRED_FIELD"},
		{"missing size bytes", map[string]any{"key": "a.txt", "content_type": extObjContentType}, 400, "VALIDATION_REQUIRED_FIELD"},
		{"unknown field", map[string]any{"key": "a.txt", "content_type": extObjContentType, "size_bytes": 10, "extra": true}, 400, "VALIDATION_FAILED"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st2, bodyJSON := extObjPresignUpload(t, ts2.URL, access, idemKey(), c.body)
			wantStatus(t, st2, c.status, bodyJSON, "presign upload validation: "+c.name)
			wantErrCode(t, bodyJSON, c.code)
		})
	}

	// 缺 Idempotency-Key → 400 VALIDATION_REQUIRED_FIELD。
	status, noIdem := extObjAPI(t, ts2.URL, http.MethodPost, "/api/ext/v1/data/objects/presign-upload", body, bearer(access))
	wantStatus(t, status, 400, noIdem, "presign upload missing Idempotency-Key")
	wantErrCode(t, noIdem, "VALIDATION_REQUIRED_FIELD")
}

// UC-EXT-010：presign-download 返回可下载 URL（内容一致）、不存在 404；DELETE 204 幂等，
// 删除后下载 404；缺 Idempotency-Key / 非法 key / 缺 query key 均为 400。
func TestExtensionObjectPresignDownloadAndDelete(t *testing.T) {
	adminHdr := adminAuth(t)
	ts2, st := extObjS3Server(t)
	pluginID := extPluginID()
	access := extObjInstallEnableToken(t, adminHdr, pluginID)
	tenantID := tid()
	prefix := "t/" + tenantID + "/extensions/" + pluginID + "/"
	defer extObjCleanup(t, st, tenantID, prefix)

	keyName := "docs/roundtrip.txt"
	payload := []byte("roundtrip payload 123")

	// 尚未上传：presign-download → 404 NOT_FOUND。
	status, missing := extObjPresignDownload(t, ts2.URL, access, map[string]any{"key": keyName})
	wantStatus(t, status, 404, missing, "presign download before upload")
	wantErrCode(t, missing, "NOT_FOUND")

	// 通过 presign-upload + 真实 PUT 写入对象。
	status, up := extObjPresignUpload(t, ts2.URL, access, idemKey(), map[string]any{
		"key": keyName, "content_type": extObjContentType, "size_bytes": len(payload),
	})
	wantStatus(t, status, 200, up, "presign upload for download test")
	extObjPutPresigned(t, s(up["url"]), m(up["headers"]), payload)

	// presign-download 200：url/expires_at；真实 GET 内容一致。
	status, dl := extObjPresignDownload(t, ts2.URL, access, map[string]any{"key": keyName})
	wantStatus(t, status, 200, dl, "presign download")
	dlURL := s(dl["url"])
	if !strings.HasPrefix(dlURL, "http") {
		t.Fatalf("presign download url = %q, want absolute http url", dlURL)
	}
	extObjExpiresAt(t, dl)
	gotStatus, gotBody, gotCT := extObjGetPresigned(t, dlURL)
	if gotStatus != http.StatusOK {
		t.Fatalf("presigned GET status = %d, want 200", gotStatus)
	}
	if !bytes.Equal(gotBody, payload) {
		t.Fatalf("presigned GET body = %q, want %q", gotBody, payload)
	}
	if gotCT != "" && gotCT != extObjContentType {
		t.Fatalf("presigned GET content-type = %q, want %q", gotCT, extObjContentType)
	}

	// presign-download 请求体校验。
	dlCases := []struct {
		name   string
		body   any
		status int
		code   string
	}{
		{"missing key", map[string]any{}, 400, "VALIDATION_REQUIRED_FIELD"},
		{"empty key", map[string]any{"key": ""}, 400, "VALIDATION_FAILED"},
		{"dotdot key", map[string]any{"key": "../escape.txt"}, 400, "VALIDATION_FAILED"},
		{"leading slash key", map[string]any{"key": "/abs.txt"}, 400, "VALIDATION_FAILED"},
		{"unknown field", map[string]any{"key": keyName, "extra": true}, 400, "VALIDATION_FAILED"},
	}
	for _, c := range dlCases {
		t.Run("download "+c.name, func(t *testing.T) {
			st2, bodyJSON := extObjPresignDownload(t, ts2.URL, access, c.body)
			wantStatus(t, st2, c.status, bodyJSON, "presign download validation: "+c.name)
			wantErrCode(t, bodyJSON, c.code)
		})
	}

	// DELETE 参数与鉴权前置校验。
	status, noIdem := extObjDelete(t, ts2.URL, access, "", "?key="+url.QueryEscape(keyName))
	wantStatus(t, status, 400, noIdem, "delete missing Idempotency-Key")
	wantErrCode(t, noIdem, "VALIDATION_REQUIRED_FIELD")

	status, noKey := extObjDelete(t, ts2.URL, access, idemKey(), "")
	wantStatus(t, status, 400, noKey, "delete missing key query")
	wantErrCode(t, noKey, "VALIDATION_REQUIRED_FIELD")

	status, emptyKey := extObjDelete(t, ts2.URL, access, idemKey(), "?key=")
	wantStatus(t, status, 400, emptyKey, "delete empty key query")
	wantErrCode(t, emptyKey, "VALIDATION_FAILED")

	status, badKey := extObjDelete(t, ts2.URL, access, idemKey(), "?key="+url.QueryEscape("../escape.txt"))
	wantStatus(t, status, 400, badKey, "delete invalid key query")
	wantErrCode(t, badKey, "VALIDATION_FAILED")

	// 删除不存在的对象仍 204（幂等）。
	status, missingDel := extObjDelete(t, ts2.URL, access, idemKey(), "?key="+url.QueryEscape("never/existed.txt"))
	wantStatus(t, status, 204, missingDel, "delete nonexistent object")

	// 删除已存在对象 → 204；随后 presign-download → 404；再次 DELETE 仍 204。
	status, del := extObjDelete(t, ts2.URL, access, idemKey(), "?key="+url.QueryEscape(keyName))
	wantStatus(t, status, 204, del, "delete existing object")
	if del != nil {
		t.Fatalf("delete 204 body must be empty, got %v", del)
	}
	if _, err := st.Stat(objCtx(tenantID), prefix+keyName); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("stat after delete err = %v, want ErrNotFound", err)
	}
	status, afterDel := extObjPresignDownload(t, ts2.URL, access, map[string]any{"key": keyName})
	wantStatus(t, status, 404, afterDel, "presign download after delete")
	wantErrCode(t, afterDel, "NOT_FOUND")

	status, delAgain := extObjDelete(t, ts2.URL, access, idemKey(), "?key="+url.QueryEscape(keyName))
	wantStatus(t, status, 204, delAgain, "delete object again (idempotent)")
}

// UC-EXT-011：scope/禁用/无效与过期令牌鉴权；插件间与租户间同名 key 隔离；object_key 前缀只来自令牌。
func TestExtensionObjectAuthAndIsolation(t *testing.T) {
	adminHdr := adminAuth(t)
	ts2, st := extObjS3Server(t)
	tenantA := tid()

	// 插件 A（默认租户）上传对象。
	pluginA := extPluginID()
	accessA := extObjInstallEnableToken(t, adminHdr, pluginA)
	prefixA := "t/" + tenantA + "/extensions/" + pluginA + "/"
	defer extObjCleanup(t, st, tenantA, prefixA)

	payloadA := []byte("payload-A")
	keyName := "shared/obj.txt"
	status, upA := extObjPresignUpload(t, ts2.URL, accessA, idemKey(), map[string]any{
		"key": keyName, "content_type": extObjContentType, "size_bytes": len(payloadA),
	})
	wantStatus(t, status, 200, upA, "plugin A presign upload")
	if s(upA["object_key"]) != prefixA+keyName {
		t.Fatalf("plugin A object_key = %q, want %q", s(upA["object_key"]), prefixA+keyName)
	}
	extObjPutPresigned(t, s(upA["url"]), m(upA["headers"]), payloadA)

	// 插件 B（同租户）：同名 key 下载 404（被加上 B 的前缀，读不到 A 的对象）；上传/下载/删除只影响 B 命名空间。
	pluginB := extPluginID()
	accessB := extObjInstallEnableToken(t, adminHdr, pluginB)
	prefixB := "t/" + tenantA + "/extensions/" + pluginB + "/"
	defer extObjCleanup(t, st, tenantA, prefixB)

	status, crossB := extObjPresignDownload(t, ts2.URL, accessB, map[string]any{"key": keyName})
	wantStatus(t, status, 404, crossB, "plugin B download plugin A object")
	wantErrCode(t, crossB, "NOT_FOUND")

	payloadB := []byte("payload-B-different")
	status, upB := extObjPresignUpload(t, ts2.URL, accessB, idemKey(), map[string]any{
		"key": keyName, "content_type": extObjContentType, "size_bytes": len(payloadB),
	})
	wantStatus(t, status, 200, upB, "plugin B presign upload same key")
	if s(upB["object_key"]) != prefixB+keyName {
		t.Fatalf("plugin B object_key = %q, want %q", s(upB["object_key"]), prefixB+keyName)
	}
	extObjPutPresigned(t, s(upB["url"]), m(upB["headers"]), payloadB)

	status, dlB := extObjPresignDownload(t, ts2.URL, accessB, map[string]any{"key": keyName})
	wantStatus(t, status, 200, dlB, "plugin B presign download")
	gotStatus, gotB, _ := extObjGetPresigned(t, s(dlB["url"]))
	if gotStatus != 200 || !bytes.Equal(gotB, payloadB) {
		t.Fatalf("plugin B download = (%d, %q), want (200, %q)", gotStatus, gotB, payloadB)
	}
	status, dlA := extObjPresignDownload(t, ts2.URL, accessA, map[string]any{"key": keyName})
	wantStatus(t, status, 200, dlA, "plugin A presign download")
	gotStatus, gotA, _ := extObjGetPresigned(t, s(dlA["url"]))
	if gotStatus != 200 || !bytes.Equal(gotA, payloadA) {
		t.Fatalf("plugin A download = (%d, %q), want (200, %q)", gotStatus, gotA, payloadA)
	}

	// 插件 B 删除同名 key → A 的对象不受影响。
	status, delB := extObjDelete(t, ts2.URL, accessB, idemKey(), "?key="+url.QueryEscape(keyName))
	wantStatus(t, status, 204, delB, "plugin B delete own object")
	status, stillA := extObjPresignDownload(t, ts2.URL, accessA, map[string]any{"key": keyName})
	wantStatus(t, status, 200, stillA, "plugin A download after plugin B delete")

	// 租户 B：同插件 ID、同名 key，互不影响（object_key 前缀含租户 B）。
	tenantB := ids.New()
	ctxB := tenant.WithTenant(context.Background(), tenantB)
	rawB, err := json.Marshal(extObjManifest(pluginA))
	if err != nil {
		t.Fatalf("marshal tenant B manifest: %v", err)
	}
	instTB, err := env.srv.Extensions.Install(ctxB, extapp.InstallInput{ManifestRaw: rawB, Source: "w11-tenant-b"})
	if err != nil {
		t.Fatalf("tenant B install: %v", err)
	}
	if _, err := env.srv.Extensions.Enable(ctxB, instTB.ID, "", "", ""); err != nil {
		t.Fatalf("tenant B enable: %v", err)
	}
	verifierTB, challengeTB := extPKCE()
	azTB, err := env.srv.Extensions.Authorize(ctxB, extapp.AuthorizeInput{
		PluginID: pluginA, RedirectURI: extTestRedirect, Scope: "storage:object",
		State: "state-w11-tenant-b", CodeChallenge: challengeTB, CodeChallengeMethod: "S256",
	})
	if err != nil {
		t.Fatalf("tenant B authorize: %v", err)
	}
	pairTB, err := env.srv.Extensions.ExchangeToken(ctxB, extapp.TokenInput{
		GrantType: "authorization_code", ClientID: pluginA, Code: azTB.Code,
		CodeVerifier: verifierTB, RedirectURI: extTestRedirect,
	})
	if err != nil {
		t.Fatalf("tenant B exchange token: %v", err)
	}
	accessTB := pairTB.AccessToken
	prefixTB := "t/" + tenantB + "/extensions/" + pluginA + "/"
	defer extObjCleanup(t, st, tenantB, prefixTB)

	payloadTB := []byte("payload-tenant-B")
	status, upTB := extObjPresignUpload(t, ts2.URL, accessTB, idemKey(), map[string]any{
		"key": keyName, "content_type": extObjContentType, "size_bytes": len(payloadTB),
	})
	wantStatus(t, status, 200, upTB, "tenant B presign upload same key")
	if s(upTB["object_key"]) != prefixTB+keyName {
		t.Fatalf("tenant B object_key = %q, want %q", s(upTB["object_key"]), prefixTB+keyName)
	}
	extObjPutPresigned(t, s(upTB["url"]), m(upTB["headers"]), payloadTB)
	status, dlTB := extObjPresignDownload(t, ts2.URL, accessTB, map[string]any{"key": keyName})
	wantStatus(t, status, 200, dlTB, "tenant B presign download")
	gotStatus, gotTB, _ := extObjGetPresigned(t, s(dlTB["url"]))
	if gotStatus != 200 || !bytes.Equal(gotTB, payloadTB) {
		t.Fatalf("tenant B download = (%d, %q), want (200, %q)", gotStatus, gotTB, payloadTB)
	}
	// 租户 B 访问不影响租户 A 的对象内容。
	status, dlA2 := extObjPresignDownload(t, ts2.URL, accessA, map[string]any{"key": keyName})
	wantStatus(t, status, 200, dlA2, "tenant A presign download after tenant B upload")
	gotStatus, gotA2, _ := extObjGetPresigned(t, s(dlA2["url"]))
	if gotStatus != 200 || !bytes.Equal(gotA2, payloadA) {
		t.Fatalf("tenant A download after tenant B = (%d, %q), want (200, %q)", gotStatus, gotA2, payloadA)
	}

	// 鉴权：无 storage:object scope（仅 storage:kv）→ 三个对象端点均 403 AUTH_INSUFFICIENT_SCOPE + 安全审计。
	pluginC := extPluginID()
	extInstallAndEnable(t, adminHdr, pluginC, "retain")
	kvAccess, _ := extTokenFor(t, adminHdr, pluginC, "storage:kv")
	status, deniedUp := extObjPresignUpload(t, ts2.URL, kvAccess, idemKey(), map[string]any{
		"key": "x.txt", "content_type": extObjContentType, "size_bytes": 1,
	})
	wantStatus(t, status, 403, deniedUp, "presign upload without scope")
	wantErrCode(t, deniedUp, "AUTH_INSUFFICIENT_SCOPE")
	status, deniedDl := extObjPresignDownload(t, ts2.URL, kvAccess, map[string]any{"key": "x.txt"})
	wantStatus(t, status, 403, deniedDl, "presign download without scope")
	wantErrCode(t, deniedDl, "AUTH_INSUFFICIENT_SCOPE")
	status, deniedDel := extObjDelete(t, ts2.URL, kvAccess, idemKey(), "?key=x.txt")
	wantStatus(t, status, 403, deniedDel, "delete object without scope")
	wantErrCode(t, deniedDel, "AUTH_INSUFFICIENT_SCOPE")
	deniedCnt := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'security.access_denied' AND resource_type = 'extension_scope' AND (after_summary->>'scope') = 'storage:object'`, tenantA)
	if deniedCnt < 3 {
		t.Fatalf("expected extension_scope access_denied audit rows for storage:object, got %d", deniedCnt)
	}

	// 无令牌 / 伪造令牌 / 管理员 JWT → 401 AUTH_UNAUTHENTICATED。
	status, noAuth := extObjAPI(t, ts2.URL, http.MethodPost, "/api/ext/v1/data/objects/presign-download", map[string]any{"key": keyName}, nil)
	wantStatus(t, status, 401, noAuth, "presign download without token")
	wantErrCode(t, noAuth, "AUTH_UNAUTHENTICATED")
	status, fake := extObjPresignDownload(t, ts2.URL, "nsat_deadbeefdeadbeef", map[string]any{"key": keyName})
	wantStatus(t, status, 401, fake, "presign download fake token")
	wantErrCode(t, fake, "AUTH_UNAUTHENTICATED")
	status, adminTok := extObjPresignDownload(t, ts2.URL, strings.TrimPrefix(adminHdr["Authorization"], "Bearer "), map[string]any{"key": keyName})
	wantStatus(t, status, 401, adminTok, "presign download admin jwt")
	wantErrCode(t, adminTok, "AUTH_UNAUTHENTICATED")

	// 过期 access token → 401 AUTH_TOKEN_EXPIRED。
	expiredAccess, _ := extTokenFor(t, adminHdr, pluginA, "storage:object")
	sqlExec(t, `UPDATE extension.tokens SET expires_at = now() - interval '1 minute' WHERE tenant_id = $1::uuid AND token_hash = $2`, tenantA, extTokenHash(expiredAccess))
	status, expired := extObjPresignDownload(t, ts2.URL, expiredAccess, map[string]any{"key": keyName})
	wantStatus(t, status, 401, expired, "presign download expired token")
	wantErrCode(t, expired, "AUTH_TOKEN_EXPIRED")

	// 令牌仍有效但 installation 非 enabled（disable 兜底）：403 EXT_PLUGIN_DISABLED。
	pluginD := extPluginID()
	accessD := extObjInstallEnableToken(t, adminHdr, pluginD)
	var instDID string
	if err := env.db.Pool.QueryRow(context.Background(), `SELECT id::text FROM extension.installations WHERE tenant_id = $1::uuid AND plugin_id = $2`, tenantA, pluginD).Scan(&instDID); err != nil {
		t.Fatalf("lookup installation D: %v", err)
	}
	sqlExec(t, `UPDATE extension.installations SET status = 'disabled' WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantA, instDID)
	status, disabled := extObjPresignUpload(t, ts2.URL, accessD, idemKey(), map[string]any{
		"key": "x.txt", "content_type": extObjContentType, "size_bytes": 1,
	})
	wantStatus(t, status, 403, disabled, "presign upload disabled installation")
	wantErrCode(t, disabled, "EXT_PLUGIN_DISABLED")
}

// UC-EXT-011：默认 harness server（未配置 S3 → LocalStore）预签名端点 503 EXT_OBJECTS_UNAVAILABLE；
// DELETE 仍可用（不存在 key / 本地对象均 204 幂等）。
func TestExtensionObjectLocalFallback(t *testing.T) {
	adminHdr := adminAuth(t)
	pluginID := extPluginID()
	access := extObjInstallEnableToken(t, adminHdr, pluginID)

	if _, ok := env.srv.Extensions.Objects.(*objstore.LocalStore); !ok {
		t.Fatalf("default server Objects = %T, want *objstore.LocalStore", env.srv.Extensions.Objects)
	}

	// 预签名上传：本地回退不支持 → 503 EXT_OBJECTS_UNAVAILABLE。
	status, up := api(t, http.MethodPost, "/api/ext/v1/data/objects/presign-upload", map[string]any{
		"key": "docs/local.txt", "content_type": extObjContentType, "size_bytes": 5,
	}, with(bearer(access), "Idempotency-Key", idemKey()))
	wantStatus(t, status, 503, up, "presign upload local fallback")
	wantErrCode(t, up, "EXT_OBJECTS_UNAVAILABLE")

	// 预签名下载：不存在对象先 404 NOT_FOUND（存在性检查先于预签名能力）。
	status, dlMissing := api(t, http.MethodPost, "/api/ext/v1/data/objects/presign-download", map[string]any{"key": "missing.txt"}, bearer(access))
	wantStatus(t, status, 404, dlMissing, "presign download local missing object")
	wantErrCode(t, dlMissing, "NOT_FOUND")

	// 直接向本地 store 写入对象后，presign-download → 503 EXT_OBJECTS_UNAVAILABLE。
	store := env.srv.Extensions.Objects
	ctx := objCtx(tid())
	fullKey := "t/" + tid() + "/extensions/" + pluginID + "/local/obj.txt"
	if _, err := store.Put(ctx, fullKey, strings.NewReader("hello"), 5, extObjContentType); err != nil {
		t.Fatalf("local store Put: %v", err)
	}
	status, dl := api(t, http.MethodPost, "/api/ext/v1/data/objects/presign-download", map[string]any{"key": "local/obj.txt"}, bearer(access))
	wantStatus(t, status, 503, dl, "presign download local existing object")
	wantErrCode(t, dl, "EXT_OBJECTS_UNAVAILABLE")

	// DELETE 在本地回退下仍可用：不存在 key → 204；存在对象 → 204 且确实删除。
	status, delMissing := api(t, http.MethodDelete, "/api/ext/v1/data/objects?key="+url.QueryEscape("never/existed.txt"), nil,
		with(bearer(access), "Idempotency-Key", idemKey()))
	wantStatus(t, status, 204, delMissing, "delete missing object local fallback")

	status, delExisting := api(t, http.MethodDelete, "/api/ext/v1/data/objects?key="+url.QueryEscape("local/obj.txt"), nil,
		with(bearer(access), "Idempotency-Key", idemKey()))
	wantStatus(t, status, 204, delExisting, "delete existing object local fallback")
	if _, err := store.Stat(ctx, fullKey); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("stat after local delete err = %v, want ErrNotFound", err)
	}
}
