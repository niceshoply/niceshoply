// spec: UC-MKT-001, UC-MKT-002, UC-MKT-004
package marketclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func writeTestJSON(t *testing.T, w http.ResponseWriter, status int, v any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Errorf("write json: %v", err)
	}
}

func wantSentinel(t *testing.T, err error, target error, what string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: expected error %v, got nil", what, target)
	}
	if !errors.Is(err, target) {
		t.Fatalf("%s: expected errors.Is(%v), got %v", what, target, err)
	}
}

// TestMarketClientListListingsQueryEncoding 覆盖 GET /api/v1/listings 的路径拼接、query 编码与响应解析（UC-MKT-004）。
func TestMarketClientListListingsQueryEncoding(t *testing.T) {
	var gotPath, gotQuery, gotRawQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.Query().Encode()
		gotRawQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("q") {
		case "":
			_, _ = w.Write([]byte(`{"items":[],"next_cursor":null}`))
		default:
			_, _ = w.Write([]byte(`{"items":[{"id":"0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5c","type":"plugin","identifier":"com.example.epay","name":"EPay","summary":"Pay","category":"payments","developer":{"id":"0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5d","name":"Acme"},"status":"published","license":"MIT","compat_range":">=1.0.0 <2.0.0","latest_version":"1.2.0","updated_at":"2027-01-01T00:00:00Z"}],"next_cursor":"c2"}`))
		}
	}))
	defer srv.Close()

	c := New(srv.URL+"/", 2*time.Second, 0, 0)
	if !c.Configured() || c.BaseURL != srv.URL {
		t.Fatalf("unexpected client config: %+v", c)
	}
	out, err := c.ListListings(context.Background(), ListQuery{Type: "plugin", Q: "hello world&x=1", Cursor: "abc/def", Limit: 10})
	if err != nil {
		t.Fatalf("ListListings: %v", err)
	}
	if gotPath != "/api/v1/listings" {
		t.Fatalf("path = %q", gotPath)
	}
	q := mustParseQuery(t, gotRawQuery)
	if q.Get("type") != "plugin" || q.Get("q") != "hello world&x=1" || q.Get("cursor") != "abc/def" || q.Get("limit") != "10" {
		t.Fatalf("query not encoded/passed through correctly: %q (%s)", gotRawQuery, gotQuery)
	}
	if len(out.Items) != 1 || out.NextCursor == nil || *out.NextCursor != "c2" {
		t.Fatalf("unexpected list result: %+v", out)
	}
	it := out.Items[0]
	if it.ID != "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5c" || it.Type != "plugin" || it.Identifier != "com.example.epay" ||
		it.Developer.Name != "Acme" || it.LatestVersion == nil || *it.LatestVersion != "1.2.0" ||
		it.CompatRange != ">=1.0.0 <2.0.0" || it.UpdatedAt != "2027-01-01T00:00:00Z" {
		t.Fatalf("unexpected listing summary decode: %+v", it)
	}

	// 空查询不附加 query string；items 空数组 + next_cursor null。
	gotRawQuery = "unset"
	out, err = c.ListListings(context.Background(), ListQuery{})
	if err != nil {
		t.Fatalf("ListListings empty: %v", err)
	}
	if gotRawQuery != "" {
		t.Fatalf("empty query must not send query string, got %q", gotRawQuery)
	}
	if out.Items == nil || len(out.Items) != 0 || out.NextCursor != nil {
		t.Fatalf("unexpected empty list result: %+v", out)
	}
}

func mustParseQuery(t *testing.T, raw string) url.Values {
	t.Helper()
	vals, err := url.ParseQuery(raw)
	if err != nil {
		t.Fatalf("parse query: %v", err)
	}
	return vals
}

// TestMarketClientGetListingAndVersion 覆盖条目/版本元数据解析与 404/400/429/5xx/超时/非法 JSON 映射（UC-MKT-002）。
func TestMarketClientGetListingAndVersion(t *testing.T) {
	var lastPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastPath = r.URL.Path
		switch {
		case r.URL.Path == "/api/v1/listings/l1":
			writeTestJSON(t, w, 200, map[string]any{
				"id": "l1", "type": "theme", "identifier": "com.example.theme", "name": "Theme", "summary": "s",
				"description": "d", "category": "c", "developer": map[string]any{"id": "d1", "name": "Dev"},
				"status": "published", "license": "MIT", "tags": []string{"a"}, "compat_range": ">=1.0.0 <2.0.0",
				"capabilities": []string{}, "screenshots": []string{},
				"versions": []map[string]any{{
					"id": "v1", "listing_id": "l1", "version": "1.0.0", "checksum": "sha256:" + strings.Repeat("a", 64),
					"signature_status": "signed", "signature": "{\"signature\":\"x\"}", "size_bytes": 10,
					"changelog": "init", "compat_range": ">=1.0.0 <2.0.0", "review_status": "approved",
					"review_reason": nil, "created_at": "2027-01-01T00:00:00Z", "published_at": "2027-01-01T00:00:00Z",
				}},
				"latest_version": "1.0.0", "created_at": "2027-01-01T00:00:00Z", "updated_at": "2027-01-01T00:00:00Z",
				"published_at": "2027-01-01T00:00:00Z",
			})
		case r.URL.Path == "/api/v1/listings/l1/versions/1.0.0+build.1":
			writeTestJSON(t, w, 200, map[string]any{
				"id": "v1", "listing_id": "l1", "version": "1.0.0+build.1", "checksum": "sha256:" + strings.Repeat("b", 64),
				"signature_status": "unsigned", "signature": nil, "size_bytes": 1, "changelog": "", "compat_range": ">=1.0.0",
				"review_status": "approved", "review_reason": nil, "created_at": "2027-01-01T00:00:00Z", "published_at": nil,
			})
		case r.URL.Path == "/api/v1/listings/missing":
			writeTestJSON(t, w, 404, map[string]any{"code": "NOT_FOUND", "message": "not found", "request_id": "r"})
		case r.URL.Path == "/api/v1/listings/gone":
			writeTestJSON(t, w, 410, map[string]any{"code": "MARKET_VERSION_GONE", "message": "gone", "request_id": "r"})
		case r.URL.Path == "/api/v1/listings/badreq":
			writeTestJSON(t, w, 400, map[string]any{"code": "VALIDATION_FAILED", "message": "bad query", "request_id": "r"})
		case r.URL.Path == "/api/v1/listings/ratelimited":
			writeTestJSON(t, w, 429, map[string]any{"code": "RATE_LIMITED", "message": "slow down", "request_id": "r"})
		case r.URL.Path == "/api/v1/listings/boom":
			writeTestJSON(t, w, 503, map[string]any{"code": "UPSTREAM_UNAVAILABLE", "message": "object storage down", "request_id": "r"})
		case r.URL.Path == "/api/v1/listings/malformed":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":`))
		case r.URL.Path == "/api/v1/listings/teapot":
			w.WriteHeader(http.StatusTeapot)
		case r.URL.Path == "/api/v1/listings/slow":
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
		default:
			writeTestJSON(t, w, 404, map[string]any{"code": "NOT_FOUND", "message": "not found", "request_id": "r"})
		}
	}))
	defer srv.Close()
	c := New(srv.URL, 120*time.Millisecond, 0, 0)
	ctx := context.Background()

	detail, err := c.GetListing(ctx, "l1")
	if err != nil {
		t.Fatalf("GetListing: %v", err)
	}
	if detail.Type != "theme" || detail.Identifier != "com.example.theme" || len(detail.Versions) != 1 ||
		detail.Versions[0].Signature == nil || *detail.Versions[0].Signature != `{"signature":"x"}` ||
		detail.Versions[0].PublishedAt == nil || detail.LatestVersion == nil || *detail.LatestVersion != "1.0.0" {
		t.Fatalf("unexpected listing decode: %+v", detail)
	}

	ver, err := c.GetVersion(ctx, "l1", "1.0.0+build.1")
	if err != nil {
		t.Fatalf("GetVersion: %v", err)
	}
	if lastPath != "/api/v1/listings/l1/versions/1.0.0+build.1" {
		t.Fatalf("version path = %q", lastPath)
	}
	if ver.Version != "1.0.0+build.1" || ver.Signature != nil || ver.PublishedAt != nil {
		t.Fatalf("unexpected version decode: %+v", ver)
	}

	_, err = c.GetListing(ctx, "missing")
	wantSentinel(t, err, ErrNotFound, "404")
	var me *Error
	if !errors.As(err, &me) || me.Status != 404 || me.Code != "NOT_FOUND" {
		t.Fatalf("404 error detail: %+v", err)
	}
	_, err = c.GetListing(ctx, "gone")
	wantSentinel(t, err, ErrGone, "410")
	_, err = c.GetListing(ctx, "badreq")
	wantSentinel(t, err, ErrBadRequest, "400")
	_, err = c.GetListing(ctx, "ratelimited")
	wantSentinel(t, err, ErrRateLimited, "429")
	_, err = c.GetListing(ctx, "boom")
	wantSentinel(t, err, ErrUnavailable, "503")
	_, err = c.GetListing(ctx, "malformed")
	wantSentinel(t, err, ErrUnavailable, "malformed JSON")
	_, err = c.GetListing(ctx, "teapot")
	wantSentinel(t, err, ErrUnavailable, "unexpected status")
	_, err = c.GetListing(ctx, "slow")
	wantSentinel(t, err, ErrUnavailable, "timeout")
}

// TestMarketClientDownloadAndChecksum 覆盖制品下载、大小上限、状态映射与 VerifyArtifact 校验（UC-MKT-001）。
func TestMarketClientDownloadAndChecksum(t *testing.T) {
	zipBytes := []byte("PK\x03\x04 fake-market-artifact-bytes")
	checksum := ChecksumBytes(zipBytes)
	const maxBytes = 64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/slow-download/versions/1.0.0/download") {
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
			return
		}
		switch r.URL.Path {
		case "/api/v1/listings/l1/versions/1.0.0/download":
			w.Header().Set("Content-Type", "application/zip")
			w.Header().Set("X-Market-Checksum", checksum)
			w.Header().Set("ETag", `"`+checksum+`"`)
			_, _ = w.Write(zipBytes)
		case "/api/v1/listings/l1/versions/noheader/download":
			w.Header().Set("Content-Type", "application/zip")
			_, _ = w.Write(zipBytes)
		case "/api/v1/listings/l1/versions/huge/download":
			// 声明 Content-Length 超过上限：客户端应在读取前拒绝。
			w.Header().Set("Content-Type", "application/zip")
			w.Header().Set("Content-Length", "100000")
			_, _ = w.Write(make([]byte, 1000))
		case "/api/v1/listings/l1/versions/chunked/download":
			// 无 Content-Length（chunked）：读取到上限 +1 后拒绝。
			fl, _ := w.(http.Flusher)
			_, _ = w.Write(make([]byte, maxBytes/2))
			if fl != nil {
				fl.Flush()
			}
			_, _ = w.Write(make([]byte, maxBytes))
		case "/api/v1/listings/l1/versions/missing/download":
			writeTestJSON(t, w, 404, map[string]any{"code": "NOT_FOUND", "message": "not found", "request_id": "r"})
		case "/api/v1/listings/l1/versions/gone/download":
			writeTestJSON(t, w, 410, map[string]any{"code": "MARKET_VERSION_GONE", "message": "gone", "request_id": "r"})
		case "/api/v1/listings/l1/versions/boom/download":
			writeTestJSON(t, w, 500, map[string]any{"code": "INTERNAL_ERROR", "message": "boom", "request_id": "r"})
		case "/api/v1/listings/latest-ok":
			writeTestJSON(t, w, 200, map[string]any{"id": "latest-ok", "type": "plugin", "latest_version": "2.1.0"})
		case "/api/v1/listings/latest-none":
			writeTestJSON(t, w, 200, map[string]any{"id": "latest-none", "type": "plugin", "latest_version": nil})
		default:
			writeTestJSON(t, w, 404, map[string]any{"code": "NOT_FOUND", "message": "not found", "request_id": "r"})
		}
	}))
	defer srv.Close()
	c := New(srv.URL, time.Second, 0, maxBytes)
	ctx := context.Background()

	art, err := c.DownloadVersion(ctx, "l1", "1.0.0")
	if err != nil {
		t.Fatalf("DownloadVersion: %v", err)
	}
	if string(art.Bytes) != string(zipBytes) || art.Checksum != checksum || art.ETag != `"`+checksum+`"` {
		t.Fatalf("unexpected artifact: %+v", art)
	}
	if art.Checksum != ChecksumBytes(art.Bytes) {
		t.Fatalf("checksum header mismatch")
	}
	if err := VerifyArtifact(art, checksum); err != nil {
		t.Fatalf("VerifyArtifact valid: %v", err)
	}

	_, err = c.DownloadVersion(ctx, "l1", "missing")
	wantSentinel(t, err, ErrNotFound, "download 404")
	_, err = c.DownloadVersion(ctx, "l1", "gone")
	wantSentinel(t, err, ErrGone, "download 410")
	_, err = c.DownloadVersion(ctx, "l1", "boom")
	wantSentinel(t, err, ErrUnavailable, "download 500")
	_, err = c.DownloadVersion(ctx, "l1", "huge")
	wantSentinel(t, err, ErrArtifactTooLarge, "content-length over limit")
	_, err = c.DownloadVersion(ctx, "l1", "chunked")
	wantSentinel(t, err, ErrArtifactTooLarge, "streamed body over limit")

	// 缺少 X-Market-Checksum 头时下载本身成功，但 VerifyArtifact 判为不一致。
	noHeader, err := c.DownloadVersion(ctx, "l1", "noheader")
	if err != nil {
		t.Fatalf("download noheader: %v", err)
	}
	wantSentinel(t, VerifyArtifact(noHeader, ChecksumBytes(noHeader.Bytes)), ErrChecksumMismatch, "missing header")

	// VerifyArtifact 非法输入矩阵。
	if ValidChecksum("sha256:"+strings.Repeat("A", 64)) || ValidChecksum("md5:abc") || ValidChecksum("") {
		t.Fatal("ValidChecksum accepted invalid values")
	}
	if !ValidChecksum(checksum) {
		t.Fatal("ValidChecksum rejected valid checksum")
	}
	wrongHeader := &Artifact{Bytes: zipBytes, Checksum: ChecksumBytes([]byte("other"))}
	wantSentinel(t, VerifyArtifact(wrongHeader, checksum), ErrChecksumMismatch, "header mismatch")
	wantSentinel(t, VerifyArtifact(art, ChecksumBytes([]byte("other"))), ErrChecksumMismatch, "metadata mismatch")
	wantSentinel(t, VerifyArtifact(art, ""), ErrChecksumMismatch, "missing metadata checksum")
	wantSentinel(t, VerifyArtifact(nil, checksum), ErrChecksumMismatch, "nil artifact")

	// ResolveLatestVersion：返回 latest_version；null 时视为不存在。
	latest, err := c.ResolveLatestVersion(ctx, "latest-ok")
	if err != nil || latest != "2.1.0" {
		t.Fatalf("ResolveLatestVersion ok: %q %v", latest, err)
	}
	_, err = c.ResolveLatestVersion(ctx, "latest-none")
	wantSentinel(t, err, ErrNotFound, "ResolveLatestVersion unpublished")

	// 下载超时（DownloadTimeout 独立于元数据超时）。
	c.DownloadTimeout = 80 * time.Millisecond
	_, err = c.DownloadVersion(ctx, "slow-download", "1.0.0")
	wantSentinel(t, err, ErrUnavailable, "download timeout")
}

// TestMarketClientErrorsAndLimits 覆盖未配置/默认值/超时等降级语义（UC-MKT-002）。
func TestMarketClientErrorsAndLimits(t *testing.T) {
	// 未配置：空 BaseURL 不阻止构造，调用返回 ErrNotConfigured（同时满足 errors.Is(err, ErrUnavailable)）。
	unconfigured := New("  ", 0, 0, 0)
	if unconfigured.Configured() {
		t.Fatal("empty base URL must not be configured")
	}
	_, err := unconfigured.ListListings(context.Background(), ListQuery{})
	wantSentinel(t, err, ErrNotConfigured, "list unconfigured")
	wantSentinel(t, err, ErrUnavailable, "unconfigured is unavailable")
	_, err = unconfigured.DownloadVersion(context.Background(), "l1", "1.0.0")
	wantSentinel(t, err, ErrNotConfigured, "download unconfigured")
	_, err = unconfigured.GetListing(context.Background(), "l1")
	wantSentinel(t, err, ErrNotConfigured, "get unconfigured")
	_, err = unconfigured.GetVersion(context.Background(), "l1", "1.0.0")
	wantSentinel(t, err, ErrNotConfigured, "get version unconfigured")
	var nilClient *Client
	if nilClient.Configured() {
		t.Fatal("nil client must not be configured")
	}
	_, err = nilClient.ResolveLatestVersion(context.Background(), "l1")
	wantSentinel(t, err, ErrNotConfigured, "nil client")

	// 默认值：5s 超时、30s 下载超时、16 MiB 上限；timeout 大于 30s 时下载超时跟随。
	d := New("http://market.example/", 0, 0, 0)
	if d.BaseURL != "http://market.example" || d.Timeout != DefaultTimeout ||
		d.DownloadTimeout != DefaultDownloadTimeout || d.MaxArtifactBytes != DefaultMaxArtifactBytes {
		t.Fatalf("unexpected defaults: %+v", d)
	}
	long := New("http://market.example", 45*time.Second, 0, 100)
	if long.DownloadTimeout != 45*time.Second || long.MaxArtifactBytes != 100 {
		t.Fatalf("unexpected override handling: %+v", long)
	}

	// 元数据请求超时：服务端挂起超过客户端 Timeout → ErrUnavailable。
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	}))
	defer srv.Close()
	c := New(srv.URL, 80*time.Millisecond, 0, 0)
	start := time.Now()
	_, err = c.ListListings(context.Background(), ListQuery{Type: "plugin"})
	wantSentinel(t, err, ErrUnavailable, "timeout")
	if time.Since(start) > 2*time.Second {
		t.Fatalf("timeout took too long: %v", time.Since(start))
	}
	var me *Error
	if !errors.As(err, &me) {
		t.Fatalf("expected *Error, got %T", err)
	}
}
