//go:build integration

// spec: UC-MKT-001, UC-MKT-002, UC-MKT-003, UC-MKT-004
//
// NiceShoply × Market 集成测试（M5-03 / RFC-2027-008）：使用 httptest.NewServer 搭建假 Market Public API
// （GET /api/v1/listings、/listings/{id}、/listings/{id}/versions/{v}、/listings/{id}/versions/{v}/download，
// 返回 X-Market-Checksum/ETag，可注入 400/404/410/429/503/超时/错误或缺失 checksum），
// 覆盖扩展包 source_type=market、主题 POST /api/admin/v1/themes/market、GET /api/admin/v1/market/listings 代理，
// 以及 Market 未配置/不可达/超时时的 503 降级与离线来源（zip_file/上传）回退。
package integration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"niceshoply/api/internal/platform/config"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/marketclient"
	themedomain "niceshoply/api/internal/theme/domain"
)

// ---------- 假 Market Public API（httptest.NewServer） ----------

type mktFakeVersion struct {
	version          string
	id               string
	zip              []byte
	signature        *string
	compatRange      string
	published        bool
	declaredChecksum string // 非空：版本元数据返回该 checksum（用于注入与字节不一致）
	headerMode       string // ""=正常 actual；wrong=错误 sha256；malformed=非法格式；missing=不返回响应头；declared=返回 declaredChecksum
	changelog        string
}

type mktFakeListing struct {
	id            string
	typ           string
	identifier    string
	name          string
	summary       string
	category      string
	license       string
	compatRange   string
	status        string
	developerID   string
	developerName string
	latestVersion *string
	updatedAt     string
	order         []string
	versions      map[string]*mktFakeVersion
}

type mktFake struct {
	srv *httptest.Server

	mu        sync.Mutex
	listings  map[string]*mktFakeListing
	listOrder []string

	failStatus int
	delay      time.Duration

	listQueries []url.Values
	listCalls   int
	downloads   int
}

func newMktFake(t *testing.T) *mktFake {
	t.Helper()
	f := &mktFake{listings: map[string]*mktFakeListing{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *mktFake) addListing(l *mktFakeListing) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if l.status == "" {
		l.status = "published"
	}
	if l.developerID == "" {
		l.developerID = ids.New()
	}
	if l.developerName == "" {
		l.developerName = "W37 Developer"
	}
	if l.updatedAt == "" {
		l.updatedAt = "2027-01-01T00:00:00Z"
	}
	if l.license == "" {
		l.license = "MIT"
	}
	if l.compatRange == "" {
		l.compatRange = ">=1.0.0 <2.0.0"
	}
	if l.category == "" {
		l.category = "tools"
	}
	if l.versions == nil {
		l.versions = map[string]*mktFakeVersion{}
	}
	for _, v := range l.versions {
		if v.id == "" {
			v.id = ids.New()
		}
		if v.compatRange == "" {
			v.compatRange = ">=1.0.0 <2.0.0"
		}
	}
	if l.order == nil {
		for ver := range l.versions {
			l.order = append(l.order, ver)
		}
		sort.Sort(sort.Reverse(sort.StringSlice(l.order)))
	}
	if _, exists := f.listings[l.id]; !exists {
		f.listOrder = append(f.listOrder, l.id)
	}
	f.listings[l.id] = l
}

func (f *mktFake) setFailStatus(status int) { f.mu.Lock(); f.failStatus = status; f.mu.Unlock() }
func (f *mktFake) setDelay(d time.Duration) { f.mu.Lock(); f.delay = d; f.mu.Unlock() }
func (f *mktFake) downloadCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.downloads
}
func (f *mktFake) listCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listCalls
}
func (f *mktFake) lastListQuery() url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.listQueries) == 0 {
		return nil
	}
	return f.listQueries[len(f.listQueries)-1]
}
func (f *mktFake) setVersionZip(listingID, version string, zip []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listings[listingID].versions[version].zip = zip
}

func mktWriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func mktDevRef(l *mktFakeListing) map[string]any {
	return map[string]any{"id": l.developerID, "name": l.developerName}
}

func mktLatestAny(l *mktFakeListing) any {
	if l.latestVersion == nil {
		return nil
	}
	return *l.latestVersion
}

func mktListingSummary(l *mktFakeListing) map[string]any {
	return map[string]any{
		"id": l.id, "type": l.typ, "identifier": l.identifier, "name": l.name, "summary": l.summary,
		"category": l.category, "developer": mktDevRef(l), "status": l.status, "license": l.license,
		"compat_range": l.compatRange, "latest_version": mktLatestAny(l), "updated_at": l.updatedAt,
	}
}

func mktVersionJSON(l *mktFakeListing, v *mktFakeVersion) map[string]any {
	declared := v.declaredChecksum
	if declared == "" {
		declared = marketclient.ChecksumBytes(v.zip)
	}
	sigStatus := "not_required"
	var sig any
	if v.signature != nil {
		sigStatus = "signed"
		sig = *v.signature
	}
	var publishedAt any
	if v.published {
		publishedAt = "2027-01-01T00:00:00Z"
	}
	return map[string]any{
		"id": v.id, "listing_id": l.id, "version": v.version, "checksum": declared,
		"signature_status": sigStatus, "signature": sig, "size_bytes": len(v.zip),
		"changelog": v.changelog, "compat_range": v.compatRange, "review_status": "approved",
		"review_reason": nil, "created_at": "2027-01-01T00:00:00Z", "published_at": publishedAt,
	}
}

func mktListingDetail(l *mktFakeListing) map[string]any {
	versions := make([]map[string]any, 0, len(l.order))
	for _, ver := range l.order {
		if v := l.versions[ver]; v != nil && v.published {
			versions = append(versions, mktVersionJSON(l, v))
		}
	}
	out := mktListingSummary(l)
	out["description"] = l.summary
	out["tags"] = []string{}
	out["capabilities"] = []string{}
	out["screenshots"] = []string{}
	out["versions"] = versions
	out["created_at"] = "2027-01-01T00:00:00Z"
	if l.status == "published" {
		out["published_at"] = "2027-01-01T00:00:00Z"
	} else {
		out["published_at"] = nil
	}
	return out
}

func (f *mktFake) writeDownload(w http.ResponseWriter, v *mktFakeVersion) {
	actual := marketclient.ChecksumBytes(v.zip)
	declared := v.declaredChecksum
	if declared == "" {
		declared = actual
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("ETag", `"`+actual+`"`)
	switch v.headerMode {
	case "missing":
		// 不写 X-Market-Checksum 响应头。
	case "wrong":
		w.Header().Set("X-Market-Checksum", marketclient.ChecksumBytes([]byte("tampered-header")))
	case "malformed":
		w.Header().Set("X-Market-Checksum", "md5:deadbeef")
	case "declared":
		w.Header().Set("X-Market-Checksum", declared)
	default:
		w.Header().Set("X-Market-Checksum", actual)
	}
	_, _ = w.Write(v.zip)
}

func (f *mktFake) handleList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 20
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		// Market Public API 契约：limit 1..50，越界返回 400 VALIDATION_FAILED。
		if err != nil || n < 1 || n > 50 {
			mktWriteJSON(w, http.StatusBadRequest, map[string]any{"code": "VALIDATION_FAILED", "message": "invalid limit", "request_id": "fake-market"})
			return
		}
		limit = n
	}
	typ := strings.TrimSpace(q.Get("type"))
	if typ != "" && typ != "plugin" && typ != "theme" {
		mktWriteJSON(w, http.StatusBadRequest, map[string]any{"code": "VALIDATION_FAILED", "message": "invalid type", "request_id": "fake-market"})
		return
	}
	offset := 0
	if cur := strings.TrimSpace(q.Get("cursor")); cur != "" {
		n, err := strconv.Atoi(cur)
		if err != nil || n < 0 {
			mktWriteJSON(w, http.StatusBadRequest, map[string]any{"code": "VALIDATION_FAILED", "message": "invalid cursor", "request_id": "fake-market"})
			return
		}
		offset = n
	}
	kw := strings.ToLower(q.Get("q"))

	f.mu.Lock()
	f.listCalls++
	f.listQueries = append(f.listQueries, q)
	all := make([]map[string]any, 0)
	for _, id := range f.listOrder {
		l := f.listings[id]
		if l == nil || l.status != "published" {
			continue
		}
		if typ != "" && l.typ != typ {
			continue
		}
		if kw != "" && !strings.Contains(strings.ToLower(l.name), kw) &&
			!strings.Contains(strings.ToLower(l.summary), kw) &&
			!strings.Contains(strings.ToLower(l.identifier), kw) {
			continue
		}
		all = append(all, mktListingSummary(l))
	}
	f.mu.Unlock()

	if offset > len(all) {
		offset = len(all)
	}
	end := offset + limit
	if end > len(all) {
		end = len(all)
	}
	var next any
	if end < len(all) {
		next = strconv.Itoa(end)
	}
	mktWriteJSON(w, http.StatusOK, map[string]any{"items": all[offset:end], "next_cursor": next})
}

func (f *mktFake) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	failStatus, delay := f.failStatus, f.delay
	f.mu.Unlock()
	if delay > 0 {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(delay):
		}
	}
	if failStatus != 0 {
		code := "INTERNAL_ERROR"
		switch failStatus {
		case http.StatusServiceUnavailable:
			code = "UPSTREAM_UNAVAILABLE"
		case http.StatusTooManyRequests:
			code = "RATE_LIMITED"
		case http.StatusBadRequest:
			code = "VALIDATION_FAILED"
		}
		mktWriteJSON(w, failStatus, map[string]any{"code": code, "message": "injected failure", "request_id": "fake-market"})
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/listings")
	if path == "" || path == "/" {
		f.handleList(w, r)
		return
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	f.mu.Lock()
	l := f.listings[parts[0]]
	if l == nil {
		f.mu.Unlock()
		mktWriteJSON(w, http.StatusNotFound, map[string]any{"code": "NOT_FOUND", "message": "listing not found", "request_id": "fake-market"})
		return
	}
	if l.status != "published" {
		unpublished := l.status == "unpublished"
		f.mu.Unlock()
		if unpublished && len(parts) == 4 && parts[1] == "versions" && parts[3] == "download" {
			mktWriteJSON(w, http.StatusGone, map[string]any{"code": "MARKET_VERSION_GONE", "message": "listing unpublished", "request_id": "fake-market"})
			return
		}
		mktWriteJSON(w, http.StatusNotFound, map[string]any{"code": "NOT_FOUND", "message": "listing not found", "request_id": "fake-market"})
		return
	}
	switch {
	case len(parts) == 1:
		body := mktListingDetail(l)
		f.mu.Unlock()
		mktWriteJSON(w, http.StatusOK, body)
	case len(parts) == 3 && parts[1] == "versions":
		v := l.versions[parts[2]]
		if v == nil || !v.published {
			f.mu.Unlock()
			mktWriteJSON(w, http.StatusNotFound, map[string]any{"code": "NOT_FOUND", "message": "version not found", "request_id": "fake-market"})
			return
		}
		body := mktVersionJSON(l, v)
		f.mu.Unlock()
		mktWriteJSON(w, http.StatusOK, body)
	case len(parts) == 4 && parts[1] == "versions" && parts[3] == "download":
		v := l.versions[parts[2]]
		if v == nil || !v.published {
			f.mu.Unlock()
			mktWriteJSON(w, http.StatusNotFound, map[string]any{"code": "NOT_FOUND", "message": "version not found", "request_id": "fake-market"})
			return
		}
		f.downloads++
		zip := v.zip
		version := *v
		version.zip = zip
		f.mu.Unlock()
		f.writeDownload(w, &version)
	default:
		f.mu.Unlock()
		mktWriteJSON(w, http.StatusNotFound, map[string]any{"code": "NOT_FOUND", "message": "not found", "request_id": "fake-market"})
	}
}

// mktPostJSON 发送 JSON POST 并返回状态码/解析后的响应体/响应头（跨 server 复用 themeRawOn）。
func mktPostJSON(t *testing.T, ts *httptest.Server, path string, body any, headers map[string]string) (int, map[string]any, http.Header) {
	t.Helper()
	st, raw, hdr := themeRawOn(t, ts, http.MethodPost, path, mustJSON(t, body), "application/json", headers)
	return st, themeDecode(t, raw), hdr
}

func mktStrPtr(s string) *string { return &s }

// ---------- UC-MKT-001：扩展包 source_type=market 安装/升级 ----------

func TestMarketPackageInstallFromMarket(t *testing.T) {
	adminHdr := adminAuth(t)
	fake := newMktFake(t)
	ts, _ := pkgServer(t, func(cfg *config.Config) {
		cfg.MarketBaseURL = fake.srv.URL
		cfg.MarketHTTPTimeout = 2 * time.Second
	})
	signer := pkgNewSigner(t)
	key := pkgRegisterKey(t, ts, adminHdr, pkgUniqueKeyName(), signer)
	keyID := s(key["id"])

	pluginID := pkgPluginID()
	root := t.TempDir()
	zipV1, sumV1 := pkgBuildSidecarZip(t, filepath.Join(root, "v1"), pluginID, "1.0.0", "storage:kv")
	zipV11, sumV11 := pkgBuildSidecarZip(t, filepath.Join(root, "v11"), pluginID, "1.1.0", "storage:kv")
	zipV12, sumV12 := pkgBuildSidecarZip(t, filepath.Join(root, "v12"), pluginID, "1.2.0", "storage:kv", "storage:records")
	zipV13, sumV13 := pkgBuildSidecarZip(t, filepath.Join(root, "v13"), pluginID, "1.3.0", "storage:kv")
	zipV20, sumV20 := pkgBuildSidecarZip(t, filepath.Join(root, "v20"), pluginID, "2.0.0", "storage:kv")
	sigV1 := signer.signJSON(t, zipV1, pluginID+"-1.0.0.zip")
	sigV11 := signer.signJSON(t, zipV11, pluginID+"-1.1.0.zip")
	sigV12 := signer.signJSON(t, zipV12, pluginID+"-1.2.0.zip")
	sigV13 := signer.signJSON(t, zipV13, pluginID+"-1.3.0.zip")
	sigV20 := signer.signJSON(t, zipV20, pluginID+"-2.0.0.zip")

	listingID := ids.New()
	latest := "2.0.0"
	fake.addListing(&mktFakeListing{
		id: listingID, typ: "plugin", identifier: pluginID, name: "W37 Market Plugin", summary: "market sidecar plugin",
		category: "tools", status: "published", latestVersion: &latest,
		order: []string{"1.1.0", "1.0.0", "2.0.0", "1.2.0", "1.3.0"},
		versions: map[string]*mktFakeVersion{
			"1.0.0": {version: "1.0.0", zip: zipV1, signature: &sigV1, compatRange: ">=1.0.0 <2.0.0", published: true},
			"1.1.0": {version: "1.1.0", zip: zipV11, signature: &sigV11, compatRange: ">=1.0.0 <2.0.0", published: true},
			"1.2.0": {version: "1.2.0", zip: zipV12, signature: &sigV12, compatRange: ">=1.0.0 <2.0.0", published: true},
			// 1.3.0 的 Market 元数据不提供 signature：升级用例通过请求体显式 signature 验证「请求体优先」。
			// 其 compat_range（>=2.0.0 <3.0.0）与当前核心版本 1.0.0 不兼容，因此省略 market_version 时不会被选中。
			"1.3.0": {version: "1.3.0", zip: zipV13, signature: nil, compatRange: ">=2.0.0 <3.0.0", published: true},
			// 2.0.0 与当前核心版本 1.0.0 不兼容：省略 market_version 时必须跳过。
			"2.0.0": {version: "2.0.0", zip: zipV20, signature: &sigV20, compatRange: ">=2.0.0 <3.0.0", published: true},
		},
	})

	// 1) market_version 省略：取满足核心版本兼容范围的最高已发布版本 1.2.0；签名取自 Market 版本元数据并验签通过。
	key1 := idemKey()
	st, res, hdr := mktPostJSON(t, ts, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "market", "market_listing_id": listingID,
	}, with(adminHdr, "Idempotency-Key", key1))
	wantStatus(t, st, 201, res, "install market package (latest compatible)")
	if hdr.Get("Idempotency-Replayed") != "" {
		t.Fatalf("first install must not carry Idempotency-Replayed")
	}
	inst := m(res["installation"])
	instID := s(inst["id"])
	if s(inst["plugin_id"]) != pluginID || s(inst["version"]) != "1.2.0" || s(inst["runtime_type"]) != "sidecar" ||
		s(inst["status"]) != "installed" || s(inst["source"]) != "package:market" {
		t.Fatalf("unexpected market installation: %v", inst)
	}
	if s(res["version"]) != "1.2.0" || s(res["checksum"]) != sumV12 || s(res["signature_status"]) != "verified" || s(res["signature_key_id"]) != keyID {
		t.Fatalf("unexpected market package result: %v (want checksum %s key %s)", res, sumV12, keyID)
	}
	wantRef := listingID + "@1.2.0#" + sumV12
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.installation_versions
		WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND version = '1.2.0' AND status = 'active'
		  AND source_type = 'market' AND source_ref = $3 AND checksum = $4 AND signature_status = 'verified' AND signature_key_id = $5::uuid`,
		tid(), instID, wantRef, sumV12, keyID); cnt != 1 {
		t.Fatalf("active market version row missing (source_ref=%s)", wantRef)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.audit_logs
		WHERE tenant_id = $1::uuid AND action = 'extension.package.installed' AND resource_id = $2
		  AND after_summary->>'source_type' = 'market' AND after_summary->>'source_ref' = $3 AND after_summary->>'checksum' = $4`,
		tid(), instID, wantRef, sumV12); cnt < 1 {
		t.Fatalf("extension.package.installed audit for market source missing")
	}
	st, got := pkgAPI(t, ts, http.MethodGet, "/api/admin/v1/extensions/"+instID, nil, adminHdr)
	wantStatus(t, st, 200, got, "get market installation")
	if s(got["plugin_id"]) != pluginID || s(got["version"]) != "1.2.0" || s(got["source"]) != "package:market" {
		t.Fatalf("unexpected installation detail: %v", got)
	}
	st, vers := pkgAPI(t, ts, http.MethodGet, "/api/admin/v1/extensions/"+instID+"/versions", nil, adminHdr)
	wantStatus(t, st, 200, vers, "list market installation versions")
	verItems := list(vers["items"])
	if len(verItems) != 1 || s(m(verItems[0])["source_type"]) != "market" || s(m(verItems[0])["source_ref"]) != wantRef ||
		s(m(verItems[0])["version"]) != "1.2.0" || s(m(verItems[0])["checksum"]) != sumV12 {
		t.Fatalf("unexpected version history: %v", vers)
	}

	// 2) 同 Idempotency-Key 重放：回放首次响应（Idempotency-Replayed: true），不重复下载/写入。
	dlBefore := fake.downloadCount()
	st, replay, hdr := mktPostJSON(t, ts, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "market", "market_listing_id": listingID,
	}, with(adminHdr, "Idempotency-Key", key1))
	wantStatus(t, st, 201, replay, "replay market install")
	if hdr.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("replay header missing: %q", hdr.Get("Idempotency-Replayed"))
	}
	if s(m(replay["installation"])["id"]) != instID || s(replay["checksum"]) != sumV12 {
		t.Fatalf("replayed body differs: %v", replay)
	}
	if fake.downloadCount() != dlBefore {
		t.Fatalf("idempotent replay must not download again: before=%d after=%d", dlBefore, fake.downloadCount())
	}
	// 同键不同请求 → 409 CONFLICT_IDEMPOTENCY（在下载前按请求指纹拒绝）。
	st, conflict, _ := mktPostJSON(t, ts, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "market", "market_listing_id": listingID, "market_version": "1.0.0",
	}, with(adminHdr, "Idempotency-Key", key1))
	wantStatus(t, st, 409, conflict, "market install same key different body")
	wantErrCode(t, conflict, "CONFLICT_IDEMPOTENCY")
	if fake.downloadCount() != dlBefore {
		t.Fatalf("idempotency conflict must not download")
	}
	// 已安装不同版本：新键 + market_version=1.0.0 → 409 CONFLICT_STATE（应使用 upgrade）。
	st, stateConflict := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "market", "market_listing_id": listingID, "market_version": "1.0.0",
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 409, stateConflict, "install different market version while installed")
	wantErrCode(t, stateConflict, "CONFLICT_STATE")

	// 3) 升级到 1.3.0：Market 元数据无签名，请求体显式 signature 优先 → verified；版本历史切换。
	upKey := idemKey()
	upBody := map[string]any{
		"source_type": "market", "market_listing_id": listingID, "market_version": "1.3.0", "signature": sigV13,
	}
	st, up, hdr := mktPostJSON(t, ts, "/api/admin/v1/extensions/"+instID+"/upgrade", upBody, with(adminHdr, "Idempotency-Key", upKey))
	wantStatus(t, st, 200, up, "upgrade market package")
	if hdr.Get("Idempotency-Replayed") != "" {
		t.Fatalf("first upgrade must not carry Idempotency-Replayed")
	}
	if s(up["version"]) != "1.3.0" || s(up["checksum"]) != sumV13 || s(up["signature_status"]) != "verified" || s(m(up["installation"])["source"]) != "package:market" {
		t.Fatalf("unexpected upgrade result: %v", up)
	}
	upRef := listingID + "@1.3.0#" + sumV13
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.installation_versions
		WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND version = '1.3.0' AND status = 'active'
		  AND source_type = 'market' AND source_ref = $3 AND checksum = $4 AND signature_status = 'verified'`, tid(), instID, upRef, sumV13); cnt != 1 {
		t.Fatalf("active upgraded market version row missing")
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.installation_versions
		WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND version = '1.2.0' AND status = 'previous' AND source_type = 'market'`, tid(), instID); cnt != 1 {
		t.Fatalf("previous market version row missing after upgrade")
	}
	// 升级幂等重放：同键同请求回放 200，不再下载。
	dlBefore = fake.downloadCount()
	st, upReplay, hdr := mktPostJSON(t, ts, "/api/admin/v1/extensions/"+instID+"/upgrade", upBody, with(adminHdr, "Idempotency-Key", upKey))
	wantStatus(t, st, 200, upReplay, "replay market upgrade")
	if hdr.Get("Idempotency-Replayed") != "true" || s(upReplay["version"]) != "1.3.0" || s(upReplay["checksum"]) != sumV13 {
		t.Fatalf("unexpected upgrade replay: hdr=%q body=%v", hdr.Get("Idempotency-Replayed"), upReplay)
	}
	if fake.downloadCount() != dlBefore {
		t.Fatalf("upgrade replay must not download again")
	}

	// 4) remote 运行时插件（无签名要求）经 Market 安装：signature_status=not_required。
	remoteID := pkgPluginID()
	remoteZip, remoteSum := pkgBuildZip(t, filepath.Join(root, "remote"), pkgRemoteManifest(remoteID, "1.0.0"), nil)
	remoteListing := ids.New()
	remoteLatest := "1.0.0"
	fake.addListing(&mktFakeListing{
		id: remoteListing, typ: "plugin", identifier: remoteID, name: "W37 Remote Plugin", summary: "remote plugin",
		status: "published", latestVersion: &remoteLatest, order: []string{"1.0.0"},
		versions: map[string]*mktFakeVersion{
			"1.0.0": {version: "1.0.0", zip: remoteZip, signature: nil, compatRange: ">=1.0.0 <2.0.0", published: true},
		},
	})
	st, rr := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "market", "market_listing_id": remoteListing, "market_version": "1.0.0",
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, rr, "install remote plugin from market")
	if s(rr["version"]) != "1.0.0" || s(rr["checksum"]) != remoteSum || s(rr["signature_status"]) != "not_required" ||
		s(m(rr["installation"])["runtime_type"]) != "remote" || s(m(rr["installation"])["source"]) != "package:market" {
		t.Fatalf("unexpected remote market install: %v", rr)
	}
	_ = sumV1
	_ = sumV11
	_ = sumV20
}

// ---------- UC-MKT-002：错误映射、Market 降级与离线回退 ----------

func TestMarketPackageErrorsAndDegrade(t *testing.T) {
	adminHdr := adminAuth(t)
	fake := newMktFake(t)
	root := t.TempDir()
	ts, _ := pkgServer(t, func(cfg *config.Config) {
		cfg.MarketBaseURL = fake.srv.URL
		cfg.MarketHTTPTimeout = 250 * time.Millisecond
		cfg.ExtensionSourceRoots = []string{root}
	})
	signer := pkgNewSigner(t)
	pkgRegisterKey(t, ts, adminHdr, pkgUniqueKeyName(), signer)

	// 常用夹具：一个已签名 sidecar 插件（okListing）。
	okPlugin := pkgPluginID()
	okZip, okSum := pkgBuildSidecarZip(t, filepath.Join(root, "ok"), okPlugin, "1.0.0", "storage:kv")
	okSig := signer.signJSON(t, okZip, okPlugin+"-1.0.0.zip")
	okListing := ids.New()
	okLatest := "1.0.0"
	fake.addListing(&mktFakeListing{
		id: okListing, typ: "plugin", identifier: okPlugin, name: "W37 OK Plugin", summary: "ok plugin",
		status: "published", latestVersion: &okLatest, order: []string{"1.0.0"},
		versions: map[string]*mktFakeVersion{
			"1.0.0": {version: "1.0.0", zip: okZip, signature: &okSig, compatRange: ">=1.0.0 <2.0.0", published: true},
		},
	})
	installBody := map[string]any{"source_type": "market", "market_listing_id": okListing}

	// 1) listing 不存在 → 404 MARKET_LISTING_NOT_FOUND。
	st, body := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "market", "market_listing_id": ids.New(),
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 404, body, "unknown market listing")
	wantErrCode(t, body, "MARKET_LISTING_NOT_FOUND")

	// 2) listing 存在但版本不存在 → 404 MARKET_LISTING_NOT_FOUND。
	st, body = pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "market", "market_listing_id": okListing, "market_version": "9.9.9",
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 404, body, "unknown market version")
	wantErrCode(t, body, "MARKET_LISTING_NOT_FOUND")

	// 3) 类型不符（theme 条目用于扩展安装）→ 404 MARKET_LISTING_NOT_FOUND。
	themeKeyForMismatch := "com.example.w37x-" + suffix8()
	themeZipMismatch := themeArtifact(t, themeTestFiles(themeKeyForMismatch, "1.0.0", themeLogoV1))
	themeListing := ids.New()
	themeLatest := "1.0.0"
	fake.addListing(&mktFakeListing{
		id: themeListing, typ: "theme", identifier: themeKeyForMismatch, name: "W37 Theme", summary: "theme",
		status: "published", latestVersion: &themeLatest, order: []string{"1.0.0"},
		versions: map[string]*mktFakeVersion{
			"1.0.0": {version: "1.0.0", zip: themeZipMismatch, compatRange: ">=1.0.0 <2.0.0", published: true},
		},
	})
	st, body = pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "market", "market_listing_id": themeListing,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 404, body, "theme listing for extension install")
	wantErrCode(t, body, "MARKET_LISTING_NOT_FOUND")

	// 4) 无语义兼容版本 / 已下架条目 → 404 MARKET_LISTING_NOT_FOUND。
	incompatPlugin := pkgPluginID()
	incompatZip, _ := pkgBuildSidecarZip(t, filepath.Join(root, "incompat"), incompatPlugin, "2.0.0", "storage:kv")
	incompatSig := signer.signJSON(t, incompatZip, incompatPlugin+"-2.0.0.zip")
	incompatListing := ids.New()
	incompatLatest := "2.0.0"
	fake.addListing(&mktFakeListing{
		id: incompatListing, typ: "plugin", identifier: incompatPlugin, name: "W37 Incompat", summary: "incompat",
		status: "published", latestVersion: &incompatLatest, order: []string{"2.0.0"},
		versions: map[string]*mktFakeVersion{
			"2.0.0": {version: "2.0.0", zip: incompatZip, signature: &incompatSig, compatRange: ">=2.0.0 <3.0.0", published: true},
		},
	})
	st, body = pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "market", "market_listing_id": incompatListing,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 404, body, "no compatible published market version")
	wantErrCode(t, body, "MARKET_LISTING_NOT_FOUND")

	unpublishedListing := ids.New()
	fake.addListing(&mktFakeListing{
		id: unpublishedListing, typ: "plugin", identifier: pkgPluginID(), name: "W37 Unpublished", summary: "unpublished",
		status: "unpublished", latestVersion: &incompatLatest, order: []string{"2.0.0"},
		versions: map[string]*mktFakeVersion{
			"2.0.0": {version: "2.0.0", zip: incompatZip, signature: &incompatSig, published: true},
		},
	})
	st, body = pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "market", "market_listing_id": unpublishedListing, "market_version": "2.0.0",
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 404, body, "unpublished market listing")
	wantErrCode(t, body, "MARKET_LISTING_NOT_FOUND")

	// 5) checksum 校验失败 → 400 EXT_PACKAGE_CHECKSUM_MISMATCH 且不写入任何安装/版本/审计。
	checksumPlugin := pkgPluginID()
	checksumZip, _ := pkgBuildSidecarZip(t, filepath.Join(root, "chk"), checksumPlugin, "1.0.0", "storage:kv")
	checksumSig := signer.signJSON(t, checksumZip, checksumPlugin+"-1.0.0.zip")
	addChecksumListing := func(headerMode, declared string) string {
		lid := ids.New()
		latest := "1.0.0"
		fake.addListing(&mktFakeListing{
			id: lid, typ: "plugin", identifier: checksumPlugin, name: "W37 Checksum", summary: "checksum",
			status: "published", latestVersion: &latest, order: []string{"1.0.0"},
			versions: map[string]*mktFakeVersion{
				"1.0.0": {version: "1.0.0", zip: checksumZip, signature: &checksumSig, compatRange: ">=1.0.0 <2.0.0", published: true, headerMode: headerMode, declaredChecksum: declared},
			},
		})
		return lid
	}
	checksumCases := []struct {
		name string
		lid  string
	}{
		{"header wrong", addChecksumListing("wrong", "")},
		{"header missing", addChecksumListing("missing", "")},
		{"header malformed", addChecksumListing("malformed", "")},
		{"metadata checksum wrong", addChecksumListing("", marketclient.ChecksumBytes([]byte("some-other-bytes")))},
	}
	for _, tc := range checksumCases {
		st, body = pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
			"source_type": "market", "market_listing_id": tc.lid, "market_version": "1.0.0",
		}, with(adminHdr, "Idempotency-Key", idemKey()))
		wantStatus(t, st, 400, body, "checksum mismatch: "+tc.name)
		wantErrCode(t, body, "EXT_PACKAGE_CHECKSUM_MISMATCH")
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.installations WHERE tenant_id = $1::uuid AND plugin_id = $2`, tid(), checksumPlugin); cnt != 0 {
		t.Fatalf("checksum mismatch must not create installation, count=%d", cnt)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.installation_versions WHERE tenant_id = $1::uuid AND plugin_id = $2`, tid(), checksumPlugin); cnt != 0 {
		t.Fatalf("checksum mismatch must not create version rows, count=%d", cnt)
	}

	// 6) Market 503 → 503 MARKET_UNAVAILABLE 且无本地状态变更；同时本地 zip_file/上传仍可安装（回退能力）。
	installedBefore := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'extension.package.installed' AND after_summary->>'plugin_id' = $2`, tid(), okPlugin)
	fake.setFailStatus(http.StatusServiceUnavailable)
	st, body = pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", installBody, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 503, body, "market 503")
	wantErrCode(t, body, "MARKET_UNAVAILABLE")
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.installations WHERE tenant_id = $1::uuid AND plugin_id = $2`, tid(), okPlugin); cnt != 0 {
		t.Fatalf("market 503 must not create installation, count=%d", cnt)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.installation_versions WHERE tenant_id = $1::uuid AND plugin_id = $2`, tid(), okPlugin); cnt != 0 {
		t.Fatalf("market 503 must not create version rows, count=%d", cnt)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'extension.package.installed' AND after_summary->>'plugin_id' = $2`, tid(), okPlugin); cnt != installedBefore {
		t.Fatalf("market 503 must not write install audit")
	}
	// 失败请求不缓存幂等结果：Market 恢复后同键重试可成功。
	retryKey := idemKey()
	st, failBody := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", installBody, with(adminHdr, "Idempotency-Key", retryKey))
	wantStatus(t, st, 503, failBody, "market 503 second attempt")
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.idempotency_keys WHERE tenant_id = $1::uuid AND scope = 'admin.ext.package.install' AND idempotency_key = $2`, tid(), retryKey); cnt != 0 {
		t.Fatalf("failed market install must not persist idempotency record")
	}

	// 回退：Market 仍返回 503 时，zip_file 与上传安装照常工作。
	localPlugin := pkgPluginID()
	localZip, localSum := pkgBuildSidecarZip(t, filepath.Join(root, "local"), localPlugin, "1.0.0", "storage:kv")
	localSig := signer.signJSON(t, localZip, localPlugin+"-1.0.0.zip")
	localPath := pkgWriteZip(t, root, localPlugin+"-1.0.0.zip", localZip)
	st, localRes := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "zip_file", "path": localPath, "signature": localSig,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, localRes, "zip_file fallback while market is down")
	if s(localRes["checksum"]) != localSum || s(m(localRes["installation"])["source"]) != "package:zip_file" {
		t.Fatalf("unexpected zip_file fallback result: %v", localRes)
	}
	uploadPlugin := pkgPluginID()
	uploadZip, uploadSum := pkgBuildSidecarZip(t, filepath.Join(root, "upload"), uploadPlugin, "1.0.0", "storage:kv")
	uploadSig := signer.signJSON(t, uploadZip, uploadPlugin+"-1.0.0.zip")
	st, uploadRes := pkgUpload(t, ts, map[string]string{"signature": uploadSig}, uploadPlugin+".zip", uploadZip, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, uploadRes, "upload fallback while market is down")
	if s(uploadRes["checksum"]) != uploadSum || s(m(uploadRes["installation"])["source"]) != "package:zip_file" {
		t.Fatalf("unexpected upload fallback result: %v", uploadRes)
	}
	fake.setFailStatus(0)

	// 7) 超时 → 503 MARKET_UNAVAILABLE（超时设置 250ms，服务端延迟 1.5s）。
	fake.setDelay(1500 * time.Millisecond)
	st, body = pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", installBody, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 503, body, "market timeout")
	wantErrCode(t, body, "MARKET_UNAVAILABLE")
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.installations WHERE tenant_id = $1::uuid AND plugin_id = $2`, tid(), okPlugin); cnt != 0 {
		t.Fatalf("market timeout must not create installation")
	}
	fake.setDelay(0)

	// 8) Market 连接失败（服务已关闭）→ 503 MARKET_UNAVAILABLE。
	closedFake := newMktFake(t)
	closedURL := closedFake.srv.URL
	closedFake.srv.Close()
	tsDown, _ := pkgServer(t, func(cfg *config.Config) {
		cfg.MarketBaseURL = closedURL
		cfg.MarketHTTPTimeout = 500 * time.Millisecond
	})
	st, body = pkgAPI(t, tsDown, http.MethodPost, "/api/admin/v1/extension-packages", installBody, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 503, body, "market connection refused")
	wantErrCode(t, body, "MARKET_UNAVAILABLE")

	// 9) MARKET_BASE_URL 为空（未配置）→ 503 MARKET_UNAVAILABLE；本地上传仍正常。
	tsNone, _ := pkgServer(t, nil)
	st, body = pkgAPI(t, tsNone, http.MethodPost, "/api/admin/v1/extension-packages", installBody, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 503, body, "market not configured")
	wantErrCode(t, body, "MARKET_UNAVAILABLE")
	if !strings.Contains(s(body["message"]), "MARKET_BASE_URL") {
		t.Fatalf("unconfigured market message should mention MARKET_BASE_URL: %v", body)
	}

	// 10) 签名策略沿用既有 Ed25519 规则：无签名 sidecar → 422 EXT_SIGNATURE_REQUIRED；非法签名 → 422 EXT_SIGNATURE_INVALID；
	//     服务端允许 unsigned 且请求 allow_unsigned=true 时 → 201 unsigned 并写风险审计。
	unsignedPlugin := pkgPluginID()
	unsignedZip, _ := pkgBuildSidecarZip(t, filepath.Join(root, "unsigned"), unsignedPlugin, "1.0.0", "storage:kv")
	unsignedListing := ids.New()
	unsignedLatest := "1.0.0"
	fake.addListing(&mktFakeListing{
		id: unsignedListing, typ: "plugin", identifier: unsignedPlugin, name: "W37 Unsigned", summary: "unsigned",
		status: "published", latestVersion: &unsignedLatest, order: []string{"1.0.0"},
		versions: map[string]*mktFakeVersion{
			"1.0.0": {version: "1.0.0", zip: unsignedZip, signature: nil, compatRange: ">=1.0.0 <2.0.0", published: true},
		},
	})
	st, body = pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "market", "market_listing_id": unsignedListing, "market_version": "1.0.0",
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 422, body, "unsigned sidecar from market")
	wantErrCode(t, body, "EXT_SIGNATURE_REQUIRED")
	st, body = pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "market", "market_listing_id": unsignedListing, "market_version": "1.0.0", "allow_unsigned": true,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, body, "allow_unsigned disabled on server")
	wantErrCode(t, body, "EXT_UNSIGNED_NOT_ALLOWED")

	badSigPlugin := "com.example.w37badsig." + suffix8()
	badSigZip, _ := pkgBuildSidecarZip(t, filepath.Join(root, "badsig"), badSigPlugin, "1.0.0", "storage:kv")
	badSigListing := ids.New()
	badSig := "not-a-valid-signature"
	fake.addListing(&mktFakeListing{
		id: badSigListing, typ: "plugin", identifier: badSigPlugin, name: "W37 BadSig", summary: "badsig",
		status: "published", latestVersion: &unsignedLatest, order: []string{"1.0.0"},
		versions: map[string]*mktFakeVersion{
			"1.0.0": {version: "1.0.0", zip: badSigZip, signature: &badSig, compatRange: ">=1.0.0 <2.0.0", published: true},
		},
	})
	st, body = pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "market", "market_listing_id": badSigListing, "market_version": "1.0.0",
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 422, body, "invalid signature from market")
	wantErrCode(t, body, "EXT_SIGNATURE_INVALID")

	tsAllow, _ := pkgServer(t, func(cfg *config.Config) {
		cfg.MarketBaseURL = fake.srv.URL
		cfg.MarketHTTPTimeout = 2 * time.Second
		cfg.ExtensionAllowUnsigned = true
	})
	st, allowRes := pkgAPI(t, tsAllow, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "market", "market_listing_id": unsignedListing, "market_version": "1.0.0", "allow_unsigned": true,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, allowRes, "unsigned sidecar from market with allow_unsigned")
	if s(allowRes["signature_status"]) != "unsigned" {
		t.Fatalf("unexpected unsigned result: %v", allowRes)
	}
	allowInstID := s(m(allowRes["installation"])["id"])
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'extension.package.unsigned_installed' AND resource_id = $2`, tid(), allowInstID); cnt < 1 {
		t.Fatalf("unsigned market install must write risk audit")
	}

	// 11) 请求校验：market_listing_id 必填/格式、market_version 格式、market 字段不得用于离线来源、缺 Idempotency-Key。
	validationCases := []struct {
		name   string
		body   map[string]any
		field  string
		status int
		code   string
	}{
		{"missing listing id", map[string]any{"source_type": "market"}, "market_listing_id", 400, "VALIDATION_FAILED"},
		{"invalid listing uuid", map[string]any{"source_type": "market", "market_listing_id": "not-a-uuid"}, "market_listing_id", 400, "VALIDATION_FAILED"},
		{"invalid market version", map[string]any{"source_type": "market", "market_listing_id": okListing, "market_version": "v1"}, "market_version", 400, "VALIDATION_FAILED"},
		{"market field on zip_file", map[string]any{"source_type": "zip_file", "path": localPath, "market_listing_id": okListing}, "market_listing_id", 400, "VALIDATION_FAILED"},
	}
	for _, tc := range validationCases {
		st, body = pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", tc.body, with(adminHdr, "Idempotency-Key", idemKey()))
		wantStatus(t, st, tc.status, body, tc.name)
		wantErrCode(t, body, tc.code)
		if !ncHasDetailField(body, tc.field) {
			t.Fatalf("%s: details missing field %s: %v", tc.name, tc.field, body)
		}
	}
	st, body = pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", installBody, adminHdr)
	wantStatus(t, st, 400, body, "market install missing Idempotency-Key")
	wantErrCode(t, body, "VALIDATION_REQUIRED_FIELD")
	_ = okSum
}

// ---------- UC-MKT-003：主题 POST /api/admin/v1/themes/market ----------

// mktThemeTenant 启动绑定新租户（DefaultTenantID=tenantID）且配置 Market 地址的测试服务器，并创建 themes:manage 管理员。
func mktThemeTenant(t *testing.T, marketURL string, mutate func(*config.Config)) (*httptest.Server, string, map[string]string) {
	t.Helper()
	tenantID := ids.New()
	ts, _ := pkgServer(t, func(cfg *config.Config) {
		cfg.DefaultTenantID = tenantID
		cfg.MarketBaseURL = marketURL
		cfg.MarketHTTPTimeout = 2 * time.Second
		if mutate != nil {
			mutate(cfg)
		}
	})
	email, password := themeCreateAdmin(t, tenantID, []string{themedomain.PermThemeManage})
	st, login := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/auth/login", map[string]any{"email": email, "password": password}, nil)
	wantStatus(t, st, 200, login, "market theme tenant admin login")
	return ts, tenantID, bearer(s(login["access_token"]))
}

func TestMarketThemeInstall(t *testing.T) {
	fake := newMktFake(t)
	ts, tenantID, hdr := mktThemeTenant(t, fake.srv.URL, nil)
	installPath := "/api/admin/v1/themes/market"

	key := "com.example.w37t-" + suffix8()
	filesV1 := themeTestFiles(key, "1.0.0", themeLogoV1)
	filesV2 := themeTestFiles(key, "1.1.0", themeLogoV2)
	zipV1 := themeArtifact(t, filesV1)
	zipV2 := themeArtifact(t, filesV2)
	sumV1, err := themedomain.ComputeBundleChecksum(filesV1)
	if err != nil {
		t.Fatalf("compute v1 checksum: %v", err)
	}
	sumV2, err := themedomain.ComputeBundleChecksum(filesV2)
	if err != nil {
		t.Fatalf("compute v2 checksum: %v", err)
	}
	badFiles := themeTestFiles(key, "1.3.0", themeLogoV1)
	badFiles["assets/app.js"] = []byte("alert(1)")
	zipBad := themeOrdinary(t, badFiles, "")

	listingID := ids.New()
	latest := "1.1.0"
	fake.addListing(&mktFakeListing{
		id: listingID, typ: "theme", identifier: key, name: "W37 Theme", summary: "market theme",
		category: "themes", status: "published", latestVersion: &latest,
		order: []string{"1.1.0", "1.0.0", "1.3.0"},
		versions: map[string]*mktFakeVersion{
			"1.0.0": {version: "1.0.0", zip: zipV1, compatRange: ">=1.0.0 <2.0.0", published: true},
			"1.1.0": {version: "1.1.0", zip: zipV2, compatRange: ">=1.0.0 <2.0.0", published: true},
			"1.3.0": {version: "1.3.0", zip: zipBad, compatRange: ">=1.0.0 <2.0.0", published: true},
		},
	})
	pluginListing := ids.New()
	pluginLatest := "1.0.0"
	fake.addListing(&mktFakeListing{
		id: pluginListing, typ: "plugin", identifier: "com.example.w37plug." + suffix8(), name: "W37 Plugin", summary: "plugin",
		status: "published", latestVersion: &pluginLatest, order: []string{"1.0.0"},
		versions: map[string]*mktFakeVersion{
			"1.0.0": {version: "1.0.0", zip: zipV1, compatRange: ">=1.0.0 <2.0.0", published: true},
		},
	})

	// 1) 首次安装 1.0.0 → 201 ThemeVersion（规范化 checksum 正确），不自动激活。
	k1 := idemKey()
	st, pub1, respHdr := mktPostJSON(t, ts, installPath, map[string]any{"market_listing_id": listingID, "version": "1.0.0"}, with(hdr, "Idempotency-Key", k1))
	wantStatus(t, st, 201, pub1, "install theme from market")
	if respHdr.Get("Idempotency-Replayed") != "" {
		t.Fatalf("first market theme install must not carry Idempotency-Replayed")
	}
	themeID := s(pub1["theme_id"])
	if s(pub1["theme_key"]) != key || s(pub1["version"]) != "1.0.0" || s(pub1["checksum"]) != sumV1 ||
		n(pub1["file_count"]) != int64(len(filesV1)) || n(pub1["size_bytes"]) <= 0 || s(pub1["created_by"]) == "" {
		t.Fatalf("unexpected market theme version: %v (want checksum %s)", pub1, sumV1)
	}
	if themeSlot(t, themeStateOn(t, ts, hdr), "active") != nil {
		t.Fatalf("market theme install must not auto-activate")
	}
	st, listBody := pkgAPI(t, ts, http.MethodGet, "/api/admin/v1/themes", nil, hdr)
	wantStatus(t, st, 200, listBody, "list themes after market install")
	foundTheme := false
	for _, it := range list(listBody["items"]) {
		if s(m(it)["id"]) == themeID && s(m(it)["theme_key"]) == key {
			foundTheme = true
		}
	}
	if !foundTheme {
		t.Fatalf("market-installed theme missing from theme list: %v", listBody)
	}
	st, detail := pkgAPI(t, ts, http.MethodGet, "/api/admin/v1/themes/"+themeID, nil, hdr)
	wantStatus(t, st, 200, detail, "get market theme detail")
	dvers := list(detail["versions"])
	if len(dvers) != 1 || s(m(dvers[0])["version"]) != "1.0.0" || s(m(dvers[0])["checksum"]) != sumV1 {
		t.Fatalf("unexpected theme detail versions: %v", detail["versions"])
	}
	// 审计：theme.version.published after 追加 source=market、market_listing_id、market_version、checksum、file_count。
	auditQ := `SELECT count(*) FROM platform.audit_logs
		WHERE tenant_id = $1::uuid AND action = 'theme.version.published' AND after_summary->>'theme_key' = $2
		  AND after_summary->>'source' = 'market' AND after_summary->>'market_listing_id' = $3
		  AND after_summary->>'market_version' = '1.0.0' AND after_summary->>'checksum' = $4
		  AND (after_summary->>'file_count')::int = $5`
	if cnt := sqlInt(t, auditQ, tenantID, key, listingID, sumV1, len(filesV1)); cnt != 1 {
		t.Fatalf("theme.version.published audit with source=market missing, count=%d", cnt)
	}

	// 2) 同 Idempotency-Key 重放：回放首次响应（Idempotency-Replayed: true），不重复下载/写入/审计。
	dlBefore := fake.downloadCount()
	st, replay, respHdr := mktPostJSON(t, ts, installPath, map[string]any{"market_listing_id": listingID, "version": "1.0.0"}, with(hdr, "Idempotency-Key", k1))
	wantStatus(t, st, 201, replay, "replay market theme install")
	if respHdr.Get("Idempotency-Replayed") != "true" || s(replay["id"]) != s(pub1["id"]) || s(replay["checksum"]) != sumV1 {
		t.Fatalf("unexpected replay: hdr=%q body=%v", respHdr.Get("Idempotency-Replayed"), replay)
	}
	if fake.downloadCount() != dlBefore {
		t.Fatalf("idempotent replay must not download again")
	}
	// 同键不同请求 → 409 CONFLICT_IDEMPOTENCY。
	st, idemConflict, _ := mktPostJSON(t, ts, installPath, map[string]any{"market_listing_id": listingID, "version": "1.1.0"}, with(hdr, "Idempotency-Key", k1))
	wantStatus(t, st, 409, idemConflict, "market theme same key different body")
	wantErrCode(t, idemConflict, "CONFLICT_IDEMPOTENCY")

	// 3) 新 Idempotency-Key 重复安装同版本同内容 → 200 幂等返回既有版本（不新增版本/审计）。
	st, idem200, respHdr := mktPostJSON(t, ts, installPath, map[string]any{"market_listing_id": listingID, "version": "1.0.0"}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, idem200, "idempotent market theme install")
	if respHdr.Get("Idempotency-Replayed") != "" {
		t.Fatalf("200 idempotent hit is a new response, not an Idempotency-Key replay")
	}
	if s(idem200["id"]) != s(pub1["id"]) || s(idem200["checksum"]) != sumV1 {
		t.Fatalf("expected existing version, got %v", idem200)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM theme.theme_versions WHERE tenant_id = $1::uuid AND theme_id = $2::uuid`, tenantID, themeID); cnt != 1 {
		t.Fatalf("idempotent reinstall must not add version, count=%d", cnt)
	}
	if cnt := sqlInt(t, auditQ, tenantID, key, listingID, sumV1, len(filesV1)); cnt != 1 {
		t.Fatalf("idempotent reinstall must not write extra audit, count=%d", cnt)
	}

	// 4) 同版本不同内容（Market 同一 version 返回不同 ZIP）→ 409 CONFLICT_DUPLICATE。
	conflictFiles := themeTestFiles(key, "1.0.0", themeLogoV2)
	fake.setVersionZip(listingID, "1.0.0", themeArtifact(t, conflictFiles))
	st, dup := pkgAPI(t, ts, http.MethodPost, installPath, map[string]any{"market_listing_id": listingID, "version": "1.0.0"}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 409, dup, "market theme conflicting checksum")
	wantErrCode(t, dup, "CONFLICT_DUPLICATE")

	// 5) 安装 1.1.0 → 201；market 安装的版本可 preview / activate（完整性复算通过）。
	st, pub2 := pkgAPI(t, ts, http.MethodPost, installPath, map[string]any{"market_listing_id": listingID, "version": "1.1.0"}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, pub2, "install theme 1.1.0 from market")
	if s(pub2["theme_id"]) != themeID || s(pub2["checksum"]) != sumV2 {
		t.Fatalf("unexpected 1.1.0 publish: %v", pub2)
	}
	st, act1 := themeVersionAction(t, ts, hdr, "activate", themeID, "1.0.0", nil)
	wantStatus(t, st, 200, act1, "activate market theme 1.0.0")
	if s(themeSlot(t, act1, "active")["version"]) != "1.0.0" {
		t.Fatalf("unexpected active slot: %v", act1)
	}
	st, prev2 := themeVersionAction(t, ts, hdr, "preview", themeID, "1.1.0", map[string]any{"color": "#000000"})
	wantStatus(t, st, 200, prev2, "preview market theme 1.1.0")
	if s(themeSlot(t, prev2, "preview")["version"]) != "1.1.0" || s(themeSlot(t, prev2, "active")["version"]) != "1.0.0" {
		t.Fatalf("unexpected pointers after preview: %v", prev2)
	}
	st, act2 := themeVersionAction(t, ts, hdr, "activate", themeID, "1.1.0", nil)
	wantStatus(t, st, 200, act2, "activate market theme 1.1.0")
	if s(themeSlot(t, act2, "active")["version"]) != "1.1.0" || s(themeSlot(t, act2, "previous")["version"]) != "1.0.0" {
		t.Fatalf("unexpected pointers after second activate: %v", act2)
	}

	// 6) 错误映射：未知 listing / 未知版本 / plugin 条目 → 404 MARKET_LISTING_NOT_FOUND；坏主题包 → 400 VALIDATION_FAILED。
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"unknown listing", map[string]any{"market_listing_id": ids.New(), "version": "1.0.0"}},
		{"unknown version", map[string]any{"market_listing_id": listingID, "version": "9.9.9"}},
		{"plugin listing for theme install", map[string]any{"market_listing_id": pluginListing, "version": "1.0.0"}},
	} {
		st, body := pkgAPI(t, ts, http.MethodPost, installPath, tc.body, with(hdr, "Idempotency-Key", idemKey()))
		wantStatus(t, st, 404, body, tc.name)
		wantErrCode(t, body, "MARKET_LISTING_NOT_FOUND")
	}
	st, badBody := pkgAPI(t, ts, http.MethodPost, installPath, map[string]any{"market_listing_id": listingID, "version": "1.3.0"}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, badBody, "invalid theme package from market")
	wantErrCode(t, badBody, "VALIDATION_FAILED")
	if len(list(badBody["details"])) == 0 {
		t.Fatalf("invalid theme package must include details: %v", badBody)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM theme.theme_versions WHERE tenant_id = $1::uuid AND theme_id = $2::uuid`, tenantID, themeID); cnt != 2 {
		t.Fatalf("failed market theme installs must not add versions, count=%d", cnt)
	}

	// 7) checksum 不一致（响应头错误 / 元数据错误）→ 409 THEME_CHECKSUM_MISMATCH，不创建主题。
	chkKey := "com.example.w37c-" + suffix8()
	chkFiles := themeTestFiles(chkKey, "1.0.0", themeLogoV1)
	chkListingHeader := ids.New()
	fake.addListing(&mktFakeListing{
		id: chkListingHeader, typ: "theme", identifier: chkKey, name: "W37 Chk Header", summary: "checksum",
		status: "published", latestVersion: &latest, order: []string{"1.0.0"},
		versions: map[string]*mktFakeVersion{
			"1.0.0": {version: "1.0.0", zip: themeArtifact(t, chkFiles), compatRange: ">=1.0.0 <2.0.0", published: true, headerMode: "wrong"},
		},
	})
	st, chkBody := pkgAPI(t, ts, http.MethodPost, installPath, map[string]any{"market_listing_id": chkListingHeader, "version": "1.0.0"}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 409, chkBody, "theme checksum header mismatch")
	wantErrCode(t, chkBody, "THEME_CHECKSUM_MISMATCH")
	chkKey2 := "com.example.w37d-" + suffix8()
	chkFiles2 := themeTestFiles(chkKey2, "1.0.0", themeLogoV1)
	chkListingMeta := ids.New()
	fake.addListing(&mktFakeListing{
		id: chkListingMeta, typ: "theme", identifier: chkKey2, name: "W37 Chk Meta", summary: "checksum",
		status: "published", latestVersion: &latest, order: []string{"1.0.0"},
		versions: map[string]*mktFakeVersion{
			"1.0.0": {version: "1.0.0", zip: themeArtifact(t, chkFiles2), compatRange: ">=1.0.0 <2.0.0", published: true, declaredChecksum: marketclient.ChecksumBytes([]byte("other-theme-bytes"))},
		},
	})
	st, chkBody2 := pkgAPI(t, ts, http.MethodPost, installPath, map[string]any{"market_listing_id": chkListingMeta, "version": "1.0.0"}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 409, chkBody2, "theme checksum metadata mismatch")
	wantErrCode(t, chkBody2, "THEME_CHECKSUM_MISMATCH")
	for _, k := range []string{chkKey, chkKey2} {
		if cnt := sqlInt(t, `SELECT count(*) FROM theme.themes WHERE tenant_id = $1::uuid AND theme_key = $2`, tenantID, k); cnt != 0 {
			t.Fatalf("checksum mismatch must not create theme %s", k)
		}
	}

	// 8) Market 503 / 超时 → 503 MARKET_UNAVAILABLE，不改变既有主题与指针。
	beforeVersions := sqlInt(t, `SELECT count(*) FROM theme.theme_versions WHERE tenant_id = $1::uuid`, tenantID)
	fake.setFailStatus(http.StatusServiceUnavailable)
	st, down := pkgAPI(t, ts, http.MethodPost, installPath, map[string]any{"market_listing_id": listingID, "version": "1.0.0"}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 503, down, "theme market 503")
	wantErrCode(t, down, "MARKET_UNAVAILABLE")
	fake.setFailStatus(0)
	if cnt := sqlInt(t, `SELECT count(*) FROM theme.theme_versions WHERE tenant_id = $1::uuid`, tenantID); cnt != beforeVersions {
		t.Fatalf("market 503 must not change theme versions: before=%d after=%d", beforeVersions, cnt)
	}
	st, stateAfter := pkgAPI(t, ts, http.MethodGet, "/api/admin/v1/themes/state", nil, hdr)
	wantStatus(t, st, 200, stateAfter, "theme state after market failure")
	if s(themeSlot(t, stateAfter, "active")["version"]) != "1.1.0" || s(themeSlot(t, stateAfter, "previous")["version"]) != "1.0.0" {
		t.Fatalf("market failure must not change theme pointers: %v", stateAfter)
	}

	fake.setDelay(1500 * time.Millisecond)
	tsT, _, hdrT := mktThemeTenant(t, fake.srv.URL, func(cfg *config.Config) { cfg.MarketHTTPTimeout = 200 * time.Millisecond })
	st, timeoutBody := pkgAPI(t, tsT, http.MethodPost, installPath, map[string]any{"market_listing_id": listingID, "version": "1.0.0"}, with(hdrT, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 503, timeoutBody, "theme market timeout")
	wantErrCode(t, timeoutBody, "MARKET_UNAVAILABLE")
	fake.setDelay(0)

	// 9) Market 未配置 → 503 MARKET_UNAVAILABLE；验证校验与权限（env.ts 默认未配置）。
	tsNone, _, hdrNone := mktThemeTenant(t, "", nil)
	st, noneBody := pkgAPI(t, tsNone, http.MethodPost, installPath, map[string]any{"market_listing_id": listingID, "version": "1.0.0"}, with(hdrNone, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 503, noneBody, "theme market not configured")
	wantErrCode(t, noneBody, "MARKET_UNAVAILABLE")
	if !strings.Contains(s(noneBody["message"]), "MARKET_BASE_URL") {
		t.Fatalf("unconfigured market message should mention MARKET_BASE_URL: %v", noneBody)
	}

	st, unauth := api(t, http.MethodPost, installPath, map[string]any{"market_listing_id": listingID, "version": "1.0.0"}, map[string]string{"Idempotency-Key": idemKey()})
	wantStatus(t, st, 401, unauth, "theme market unauthenticated")
	wantErrCode(t, unauth, "AUTH_UNAUTHENTICATED")
	noThemeHdr := pkgLoginLimited(t, []string{"extensions:manage"}, "w37thm")
	st, denied := api(t, http.MethodPost, installPath, map[string]any{"market_listing_id": listingID, "version": "1.0.0"}, with(noThemeHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 403, denied, "theme market without themes:manage")
	wantErrCode(t, denied, "AUTH_FORBIDDEN")

	// 10) 请求校验（在已配置的 ts 上，避免未配置错误遮蔽校验错误）。
	valCases := []struct {
		name  string
		body  map[string]any
		code  string
		field string
	}{
		{"missing listing id", map[string]any{"version": "1.0.0"}, "VALIDATION_REQUIRED_FIELD", "market_listing_id"},
		{"invalid listing uuid", map[string]any{"market_listing_id": "nope", "version": "1.0.0"}, "VALIDATION_INVALID_FORMAT", "market_listing_id"},
		{"missing version", map[string]any{"market_listing_id": listingID}, "VALIDATION_REQUIRED_FIELD", "version"},
		{"invalid version", map[string]any{"market_listing_id": listingID, "version": "v1"}, "VALIDATION_FAILED", "version"},
	}
	for _, tc := range valCases {
		st, body := pkgAPI(t, ts, http.MethodPost, installPath, tc.body, with(hdr, "Idempotency-Key", idemKey()))
		wantStatus(t, st, 400, body, tc.name)
		wantErrCode(t, body, tc.code)
		if !ncHasDetailField(body, tc.field) {
			t.Fatalf("%s: details missing field %s: %v", tc.name, tc.field, body)
		}
	}
	st, missKey := pkgAPI(t, ts, http.MethodPost, installPath, map[string]any{"market_listing_id": listingID, "version": "1.0.0"}, hdr)
	wantStatus(t, st, 400, missKey, "theme market missing Idempotency-Key")
	wantErrCode(t, missKey, "VALIDATION_REQUIRED_FIELD")
}

// ---------- UC-MKT-004：GET /api/admin/v1/market/listings 代理 ----------

func TestMarketListingsProxy(t *testing.T) {
	adminHdr := adminAuth(t)
	fake := newMktFake(t)
	ts, _ := pkgServer(t, func(cfg *config.Config) {
		cfg.MarketBaseURL = fake.srv.URL
		cfg.MarketHTTPTimeout = 2 * time.Second
	})
	proxyPath := "/api/admin/v1/market/listings"

	payID := ids.New()
	shipID := ids.New()
	themeID := ids.New()
	draftID := ids.New()
	payLatest := "1.2.0"
	shipLatest := "0.9.0"
	themeLatest := "1.0.0"
	fake.addListing(&mktFakeListing{
		id: payID, typ: "plugin", identifier: "com.example.w37pay", name: "W37 Pay", summary: "Payment gateway plugin",
		category: "payments", license: "MIT", compatRange: ">=1.0.0 <2.0.0", status: "published",
		developerID: "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5d", developerName: "W37 Dev", latestVersion: &payLatest,
		updatedAt: "2027-01-02T03:04:05Z", order: []string{"1.2.0"},
		versions: map[string]*mktFakeVersion{"1.2.0": {version: "1.2.0", zip: []byte("pay-zip"), published: true}},
	})
	fake.addListing(&mktFakeListing{
		id: shipID, typ: "plugin", identifier: "com.example.w37ship", name: "W37 Ship", summary: "Shipping plugin",
		category: "shipping", latestVersion: &shipLatest, order: []string{"0.9.0"},
		versions: map[string]*mktFakeVersion{"0.9.0": {version: "0.9.0", zip: []byte("ship-zip"), published: true}},
	})
	fake.addListing(&mktFakeListing{
		id: themeID, typ: "theme", identifier: "com.example.w37theme", name: "W37 Theme", summary: "Storefront theme",
		category: "themes", latestVersion: &themeLatest, order: []string{"1.0.0"},
		versions: map[string]*mktFakeVersion{"1.0.0": {version: "1.0.0", zip: []byte("theme-zip"), published: true}},
	})
	fake.addListing(&mktFakeListing{
		id: draftID, typ: "plugin", identifier: "com.example.w37draft", name: "W37 Draft Pay", summary: "Draft plugin",
		status: "draft", latestVersion: nil, order: []string{},
		versions: map[string]*mktFakeVersion{},
	})

	// 1) 透传 type/q/limit，返回 MarketListingList（字段与 admin 契约 MarketListing 一致；不透传草稿）。
	beforeAudit := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid`, tid())
	st, body := pkgAPI(t, ts, http.MethodGet, proxyPath+"?type=plugin&q=PAY&limit=10", nil, adminHdr)
	wantStatus(t, st, 200, body, "proxy listings plugin q")
	items := list(body["items"])
	if len(items) != 1 {
		t.Fatalf("expected 1 filtered listing, got %v", body)
	}
	it := m(items[0])
	if s(it["id"]) != payID || s(it["type"]) != "plugin" || s(it["identifier"]) != "com.example.w37pay" || s(it["name"]) != "W37 Pay" ||
		s(it["summary"]) != "Payment gateway plugin" || s(it["category"]) != "payments" || s(it["latest_version"]) != "1.2.0" ||
		s(it["compat_range"]) != ">=1.0.0 <2.0.0" || s(it["license"]) != "MIT" || s(it["updated_at"]) != "2027-01-02T03:04:05Z" {
		t.Fatalf("unexpected MarketListing fields: %v", it)
	}
	dev := m(it["developer"])
	if s(dev["id"]) != "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5d" || s(dev["name"]) != "W37 Dev" {
		t.Fatalf("unexpected developer ref: %v", dev)
	}
	if _, hasStatus := it["status"]; hasStatus {
		t.Fatalf("proxy MarketListing must not expose status: %v", it)
	}
	if ncVal, ok := body["next_cursor"]; !ok || ncVal != nil {
		t.Fatalf("next_cursor must be explicit null: %v", body)
	}
	q := fake.lastListQuery()
	if q.Get("type") != "plugin" || q.Get("q") != "PAY" || q.Get("limit") != "10" || q.Get("cursor") != "" {
		t.Fatalf("query not passed through to Market: %v", q)
	}

	// 2) type=theme 仅返回主题条目；不带过滤返回全部已发布（3 条，不含 draft）。
	st, themeBody := pkgAPI(t, ts, http.MethodGet, proxyPath+"?type=theme", nil, adminHdr)
	wantStatus(t, st, 200, themeBody, "proxy listings theme")
	if items := list(themeBody["items"]); len(items) != 1 || s(m(items[0])["id"]) != themeID || s(m(items[0])["type"]) != "theme" {
		t.Fatalf("unexpected theme listings: %v", themeBody)
	}
	st, allBody := pkgAPI(t, ts, http.MethodGet, proxyPath, nil, adminHdr)
	wantStatus(t, st, 200, allBody, "proxy listings all")
	allItems := list(allBody["items"])
	if len(allItems) != 3 {
		t.Fatalf("expected 3 published listings (draft hidden), got %d: %v", len(allItems), allBody)
	}
	for _, raw := range allItems {
		if s(m(raw)["id"]) == draftID {
			t.Fatalf("draft listing must never be proxied")
		}
	}

	// 3) 游标分页透传：limit=1 → next_cursor；带 cursor 取下一页且不重复。
	st, page1 := pkgAPI(t, ts, http.MethodGet, proxyPath+"?limit=1", nil, adminHdr)
	wantStatus(t, st, 200, page1, "proxy listings page 1")
	p1 := list(page1["items"])
	if len(p1) != 1 || s(page1["next_cursor"]) == "" {
		t.Fatalf("expected page1 with next_cursor: %v", page1)
	}
	cursor := s(page1["next_cursor"])
	st, page2 := pkgAPI(t, ts, http.MethodGet, proxyPath+"?limit=1&cursor="+url.QueryEscape(cursor), nil, adminHdr)
	wantStatus(t, st, 200, page2, "proxy listings page 2")
	p2 := list(page2["items"])
	if len(p2) != 1 || s(m(p2[0])["id"]) == s(m(p1[0])["id"]) {
		t.Fatalf("page2 must not repeat page1 item: %v vs %v", p2, p1)
	}
	if q := fake.lastListQuery(); q.Get("cursor") != cursor || q.Get("limit") != "1" {
		t.Fatalf("cursor/limit not passed through: %v", q)
	}
	if afterAudit := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid`, tid()); afterAudit != beforeAudit {
		t.Fatalf("listings proxy must not write audit: before=%d after=%d", beforeAudit, afterAudit)
	}

	// 4) 权限：管理员 JWT + extensions:manage 或 themes:manage 任一（super_admin 放行）；无权限 403；未认证 401。
	st, unauth := api(t, http.MethodGet, proxyPath, nil, nil)
	wantStatus(t, st, 401, unauth, "proxy listings unauthenticated")
	wantErrCode(t, unauth, "AUTH_UNAUTHENTICATED")
	noPerm := pkgLoginLimited(t, []string{"order:read"}, "w37mkt_noperm")
	st, denied := api(t, http.MethodGet, proxyPath, nil, noPerm)
	wantStatus(t, st, 403, denied, "proxy listings without permission")
	wantErrCode(t, denied, "AUTH_FORBIDDEN")
	extMgr := pkgLoginLimited(t, []string{"extensions:manage"}, "w37mkt_ext")
	st, extOK := pkgAPI(t, ts, http.MethodGet, proxyPath+"?type=plugin", nil, extMgr)
	wantStatus(t, st, 200, extOK, "proxy listings with extensions:manage")
	themeMgr := pkgLoginLimited(t, []string{"themes:manage"}, "w37mkt_theme")
	st, themeOK := pkgAPI(t, ts, http.MethodGet, proxyPath+"?type=theme", nil, themeMgr)
	wantStatus(t, st, 200, themeOK, "proxy listings with themes:manage")

	// 5) 400：本地参数校验（type/limit/q）与 Market 返回 400（limit=80 透传后超出 Market 上限 50）→ 400 VALIDATION_FAILED。
	badQueries := []string{
		proxyPath + "?type=extension",
		proxyPath + "?limit=0",
		proxyPath + "?limit=101",
		proxyPath + "?limit=abc",
		proxyPath + "?q=" + strings.Repeat("a", 201),
	}
	for _, path := range badQueries {
		st, bad := api(t, http.MethodGet, path, nil, adminHdr)
		wantStatus(t, st, 400, bad, "proxy listings invalid query "+path)
		wantErrCode(t, bad, "VALIDATION_FAILED")
	}
	st, badMarket := pkgAPI(t, ts, http.MethodGet, proxyPath+"?limit=80", nil, adminHdr)
	wantStatus(t, st, 400, badMarket, "proxy listings market 400")
	wantErrCode(t, badMarket, "VALIDATION_FAILED")

	// 6) Market 503 → 503 MARKET_UNAVAILABLE；429 → 429 RATE_LIMITED。
	fake.setFailStatus(http.StatusServiceUnavailable)
	st, down := pkgAPI(t, ts, http.MethodGet, proxyPath, nil, adminHdr)
	wantStatus(t, st, 503, down, "proxy listings market 503")
	wantErrCode(t, down, "MARKET_UNAVAILABLE")
	fake.setFailStatus(http.StatusTooManyRequests)
	st, limited := pkgAPI(t, ts, http.MethodGet, proxyPath, nil, adminHdr)
	wantStatus(t, st, 429, limited, "proxy listings market 429")
	wantErrCode(t, limited, "RATE_LIMITED")
	fake.setFailStatus(0)

	// 7) Market 超时 → 503 MARKET_UNAVAILABLE；未配置（env.ts 默认 MARKET_BASE_URL 为空）→ 503 MARKET_UNAVAILABLE。
	fake.setDelay(1500 * time.Millisecond)
	tsT, _ := pkgServer(t, func(cfg *config.Config) {
		cfg.MarketBaseURL = fake.srv.URL
		cfg.MarketHTTPTimeout = 200 * time.Millisecond
	})
	st, timeoutBody := pkgAPI(t, tsT, http.MethodGet, proxyPath, nil, adminHdr)
	wantStatus(t, st, 503, timeoutBody, "proxy listings timeout")
	wantErrCode(t, timeoutBody, "MARKET_UNAVAILABLE")
	fake.setDelay(0)
	st, noneBody := api(t, http.MethodGet, proxyPath, nil, adminHdr)
	wantStatus(t, st, 503, noneBody, "proxy listings not configured")
	wantErrCode(t, noneBody, "MARKET_UNAVAILABLE")
}
