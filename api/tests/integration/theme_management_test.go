//go:build integration

// spec: UC-THEME-013, UC-THEME-014, UC-THEME-015, UC-THEME-016, UC-THEME-017, UC-THEME-018
package integration

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"niceshoply/api/internal/platform/config"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/secure"
	"niceshoply/api/internal/theme/domain"
)

const themeStarterFixtureChecksum = "sha256:e8c348a91d6c946eb56688c3ca16902039770c6ecffdb786b2a8d3682b65423a"
const themeStarterFixtureSHA256 = "8b42a8abe4e9b23badbe2bd1516767cf7c0a66a2449ffa9ca16a29820cc2a7d0"

const themeLogoV1 = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><rect width="10" height="10" fill="#111"/></svg>`
const themeLogoV2 = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><rect width="10" height="10" fill="#2563eb"/></svg>`
const themeHeroV2 = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 20 10"><rect width="20" height="10" fill="#f59e0b"/></svg>`

// ---------- 主题集成测试辅助 ----------

type themeZipEntry struct {
	name string
	data []byte
}

func themeZip(t *testing.T, entries []themeZipEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		w, err := zw.Create(e.name)
		if err != nil {
			t.Fatalf("create zip entry %q: %v", e.name, err)
		}
		if _, err := w.Write(e.data); err != nil {
			t.Fatalf("write zip entry %q: %v", e.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func themeManifestJSON(id, version string) []byte {
	return []byte(`{
  "schemaVersion": "1",
  "id": "` + id + `",
  "name": "W21 Theme",
  "description": "W21 integration test theme",
  "vendor": "NiceShoply",
  "version": "` + version + `",
  "license": "MIT",
  "compatibility": {"themeApi": "1", "niceshoply": ">=0.1.0"},
  "tokens": {
    "color": {
      "background": "#ffffff", "surface": "#f5f5f5", "text": "#111111", "muted": "#777777",
      "primary": "#2563eb", "onPrimary": "#ffffff", "border": "#dddddd"
    },
    "typography": {"fontFamily": "system-ui, sans-serif", "baseSize": 16, "headingScale": 1.25},
    "radius": {"small": 4, "medium": 8, "large": 16},
    "spacing": {"unit": 4, "sectionGap": 48},
    "layout": {"pageWidth": 1200}
  },
  "locales": ["en", "zh-CN"]
}`)
}

func themeTestFiles(id, version, logo string) map[string][]byte {
	if logo == "" {
		logo = themeLogoV1
	}
	return map[string][]byte{
		"theme.json":                  themeManifestJSON(id, version),
		"config/settings_schema.json": []byte(`{"type":"object","additionalProperties":false,"properties":{"color":{"type":"color"}}}`),
		"config/settings_data.json":   []byte(`{}`),
		"templates/index.json":        []byte(`{"template":"index","sections":{},"order":[]}`),
		"templates/product.json":      []byte(`{"template":"product","sections":{},"order":[]}`),
		"locales/en.default.json":     []byte(`{"hello":"Hello"}`),
		"locales/zh-CN.json":          []byte(`{"hello":"你好"}`),
		"assets/logo.svg":             []byte(logo),
	}
}

func themeSortedKeys(m map[string][]byte) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// themeArtifact 按 theme-kit 产物格式构造 ZIP：manifest.json + theme/...，checksum 使用 domain 复刻算法。
func themeArtifact(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	canonFiles := make(map[string][]byte, len(files))
	for k, v := range files {
		canonFiles[k] = v
	}
	canon, err := domain.CanonicalThemeJSON(files["theme.json"])
	if err != nil {
		t.Fatalf("canonical theme.json: %v", err)
	}
	canonFiles["theme.json"] = canon
	checksum, err := domain.ComputeBundleChecksum(canonFiles)
	if err != nil {
		t.Fatalf("compute theme checksum: %v", err)
	}
	var mf map[string]any
	if err := json.Unmarshal(canon, &mf); err != nil {
		t.Fatalf("parse canonical theme.json: %v", err)
	}
	paths := themeSortedKeys(canonFiles)
	records := make([]map[string]any, 0, len(paths))
	entries := []themeZipEntry{{name: "manifest.json"}}
	for _, rel := range paths {
		data := canonFiles[rel]
		records = append(records, map[string]any{
			"path": rel, "size": len(data), "sha256": "sha256:" + domain.SHA256Hex(data),
		})
		entries = append(entries, themeZipEntry{name: "theme/" + rel, data: data})
	}
	manifest := map[string]any{
		"format": "niceshoply-theme-artifact", "formatVersion": "1",
		"id": mf["id"], "version": mf["version"], "checksum": checksum,
		"files": records, "createdAt": "2027-01-01T00:00:00.000Z",
	}
	manBytes, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("marshal artifact manifest: %v", err)
	}
	entries[0].data = manBytes
	return themeZip(t, entries)
}

// themeOrdinary 构造普通主题 ZIP（theme.json 位于根或单一顶层目录 prefix 下）。
func themeOrdinary(t *testing.T, files map[string][]byte, prefix string) []byte {
	t.Helper()
	paths := themeSortedKeys(files)
	entries := make([]themeZipEntry, 0, len(paths))
	for _, rel := range paths {
		entries = append(entries, themeZipEntry{name: prefix + rel, data: files[rel]})
	}
	return themeZip(t, entries)
}

func themeRawOn(t *testing.T, ts *httptest.Server, method, path string, body []byte, contentType string, headers map[string]string) (int, []byte, http.Header) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, ts.URL+path, rd)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := env.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw, resp.Header
}

func themeDecode(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("decode response JSON: %v (%s)", err, raw)
		}
	}
	return out
}

func themeMultipart(t *testing.T, field, filename string, data []byte) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if field != "" {
		fw, err := mw.CreateFormFile(field, filename)
		if err != nil {
			t.Fatalf("create form file: %v", err)
		}
		if _, err := fw.Write(data); err != nil {
			t.Fatalf("write form file: %v", err)
		}
	} else if err := mw.WriteField("note", "missing-file-field"); err != nil {
		t.Fatalf("write field: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	return buf.Bytes(), mw.FormDataContentType()
}

func themeUploadOn(t *testing.T, ts *httptest.Server, zipBytes []byte, headers map[string]string) (int, map[string]any, http.Header) {
	t.Helper()
	body, ct := themeMultipart(t, "file", "theme.zip", zipBytes)
	st, raw, hdr := themeRawOn(t, ts, http.MethodPost, "/api/admin/v1/themes", body, ct, with(headers, "Accept", "application/json"))
	return st, themeDecode(t, raw), hdr
}

// themeCreateAdmin 在指定租户创建拥有 perms 的管理员并返回登录凭据。
func themeCreateAdmin(t *testing.T, tenantID string, perms []string) (string, string) {
	t.Helper()
	u := strings.ReplaceAll(ids.New(), "-", "")
	email := "w21-" + u[len(u)-12:] + "@admin.example.test"
	password := "theme-pass-123"
	roleID := ids.New()
	adminID := ids.New()
	hash, err := secure.HashPassword(password)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	sqlExec(t, `INSERT INTO identity.roles (tenant_id, id, name, description, permissions, is_system) VALUES ($1::uuid, $2::uuid, $3, 'w21 theme test role', $4, FALSE)`,
		tenantID, roleID, "w21_theme_role_"+u[len(u)-8:], perms)
	sqlExec(t, `INSERT INTO identity.admin_users (tenant_id, id, email, password_hash, name, is_active) VALUES ($1::uuid, $2::uuid, $3, $4, 'Theme Admin', TRUE)`,
		tenantID, adminID, email, hash)
	sqlExec(t, `INSERT INTO identity.admin_user_roles (tenant_id, admin_user_id, role_id) VALUES ($1::uuid, $2::uuid, $3::uuid)`,
		tenantID, adminID, roleID)
	return email, password
}

// themeTenant 启动一个绑定全新租户与独立默认租户上下文的 server，并创建 themes:manage 管理员。
func themeTenant(t *testing.T) (*httptest.Server, string, map[string]string) {
	t.Helper()
	tenantID := ids.New()
	ts, _ := pkgServer(t, func(cfg *config.Config) {
		cfg.DefaultTenantID = tenantID
	})
	email, password := themeCreateAdmin(t, tenantID, []string{domain.PermThemeManage})
	st, login := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/auth/login", map[string]any{"email": email, "password": password}, nil)
	wantStatus(t, st, 200, login, "tenant admin login")
	return ts, tenantID, bearer(s(login["access_token"]))
}

func themePublish(t *testing.T, ts *httptest.Server, hdr map[string]string, zipBytes []byte) map[string]any {
	t.Helper()
	st, body, _ := themeUploadOn(t, ts, zipBytes, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, body, "publish theme")
	return body
}

func themeStateOn(t *testing.T, ts *httptest.Server, hdr map[string]string) map[string]any {
	t.Helper()
	st, body := pkgAPI(t, ts, http.MethodGet, "/api/admin/v1/themes/state", nil, hdr)
	wantStatus(t, st, 200, body, "get theme state")
	return body
}

func themeSlot(t *testing.T, pointers map[string]any, slot string) map[string]any {
	t.Helper()
	v, ok := pointers[slot]
	if !ok {
		t.Fatalf("pointer slot %q missing in %v", slot, pointers)
	}
	if v == nil {
		return nil
	}
	mv, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("pointer slot %q is not an object: %v", slot, v)
	}
	return mv
}

func themeVersionAction(t *testing.T, ts *httptest.Server, hdr map[string]string, action, themeID, version string, settings map[string]any) (int, map[string]any) {
	t.Helper()
	payload := map[string]any{"version": version}
	if settings != nil {
		payload["settings_data"] = settings
	}
	st, body := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/themes/"+themeID+"/"+action, payload, with(hdr, "Idempotency-Key", idemKey()))
	return st, body
}

func themeRollbackOn(t *testing.T, ts *httptest.Server, hdr map[string]string, body any) (int, map[string]any) {
	t.Helper()
	st, resp := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/themes/rollback", body, with(hdr, "Idempotency-Key", idemKey()))
	return st, resp
}

// ---------- UC-THEME-013：主题包发布与校验 ----------

func TestThemePublishAndValidate(t *testing.T) {
	adminHdr := adminAuth(t)

	// 1) 真实 theme-kit 产物夹具：发布 201，checksum 与 theme-kit 输出一致。
	fixturePath := filepath.Join("testdata", "theme-kit-starter-theme.zip")
	fixture, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read theme-kit fixture: %v", err)
	}
	fixtureSum := sha256.Sum256(fixture)
	if got := hex.EncodeToString(fixtureSum[:]); got != themeStarterFixtureSHA256 {
		t.Fatalf("fixture sha256 = %s, want %s", got, themeStarterFixtureSHA256)
	}
	st, starter, hdr := themeUploadOn(t, env.ts, fixture, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, starter, "publish starter fixture")
	if s(starter["theme_key"]) != "com.niceshoply.starter" || s(starter["version"]) != "1.0.0" {
		t.Fatalf("unexpected starter theme/version: %v", starter)
	}
	if s(starter["checksum"]) != themeStarterFixtureChecksum {
		t.Fatalf("starter checksum = %s, want %s", s(starter["checksum"]), themeStarterFixtureChecksum)
	}
	if n(starter["file_count"]) != 18 {
		t.Fatalf("starter file_count = %d, want 18", n(starter["file_count"]))
	}
	if n(starter["size_bytes"]) <= 0 || s(starter["created_by"]) == "" || s(starter["theme_id"]) == "" || s(starter["id"]) == "" {
		t.Fatalf("starter response missing metadata: %v", starter)
	}
	if hdr.Get("Idempotency-Replayed") != "" {
		t.Fatalf("first publish must not be replayed")
	}
	starterThemeID := s(starter["theme_id"])
	starterVersionID := s(starter["id"])

	// 列表与详情。
	st, listResp := api(t, http.MethodGet, "/api/admin/v1/themes?limit=100", nil, adminHdr)
	wantStatus(t, st, 200, listResp, "list themes")
	foundStarter := false
	for _, it := range list(listResp["items"]) {
		im := m(it)
		if s(im["theme_key"]) == "com.niceshoply.starter" {
			foundStarter = true
			if s(im["id"]) != starterThemeID || s(im["active_version"]) != "" || s(im["previous_version"]) != "" ||
				s(im["preview_version"]) != "" || n(im["version_count"]) != 1 || s(im["name"]) == "" || s(im["vendor"]) == "" {
				t.Fatalf("unexpected starter summary: %v", im)
			}
		}
	}
	if !foundStarter {
		t.Fatalf("starter theme missing from list: %v", listResp)
	}
	st, detail := api(t, http.MethodGet, "/api/admin/v1/themes/"+starterThemeID, nil, adminHdr)
	wantStatus(t, st, 200, detail, "get starter detail")
	if s(m(detail["theme"])["theme_key"]) != "com.niceshoply.starter" {
		t.Fatalf("unexpected detail theme: %v", detail)
	}
	versions := list(detail["versions"])
	if len(versions) != 1 || s(m(versions[0])["id"]) != starterVersionID || s(m(versions[0])["checksum"]) != themeStarterFixtureChecksum {
		t.Fatalf("unexpected starter versions: %v", detail["versions"])
	}
	if _, ok := detail["pointers"].(map[string]any); !ok {
		t.Fatalf("detail pointers missing: %v", detail)
	}

	// 2) 同包重复上传（新 Idempotency-Key）→ 200 幂等返回既有版本，不新增版本。
	st, again, _ := themeUploadOn(t, env.ts, fixture, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, again, "republish starter fixture")
	if s(again["id"]) != starterVersionID || s(again["checksum"]) != themeStarterFixtureChecksum {
		t.Fatalf("idempotent publish returned different version: %v", again)
	}
	st, detail = api(t, http.MethodGet, "/api/admin/v1/themes/"+starterThemeID, nil, adminHdr)
	wantStatus(t, st, 200, detail, "get starter detail after republish")
	if len(list(detail["versions"])) != 1 {
		t.Fatalf("republish must not add version: %v", detail["versions"])
	}

	// 3) 同 theme_key+version 不同内容 → 409 CONFLICT_DUPLICATE。
	conflictFiles := themeTestFiles("com.niceshoply.starter", "1.0.0", themeLogoV2)
	st, conflict, _ := themeUploadOn(t, env.ts, themeArtifact(t, conflictFiles), with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 409, conflict, "publish conflicting starter version")
	wantErrCode(t, conflict, "CONFLICT_DUPLICATE")

	// 4) Go 构造的 theme-kit 产物与普通 ZIP（根 / 单一顶层目录）均成功，checksum 一致。
	suffix := suffix8()
	keyA := "com.example.w21a-" + suffix
	filesA := themeTestFiles(keyA, "1.0.0", themeLogoV1)
	wantChecksumA, err := domain.ComputeBundleChecksum(filesA)
	if err != nil {
		t.Fatalf("compute expected checksum: %v", err)
	}
	pubA := themePublish(t, env.ts, adminHdr, themeArtifact(t, filesA))
	if s(pubA["checksum"]) != wantChecksumA || s(pubA["theme_key"]) != keyA || s(pubA["version"]) != "1.0.0" {
		t.Fatalf("unexpected artifact publish result: %v (want checksum %s)", pubA, wantChecksumA)
	}
	if n(pubA["file_count"]) != int64(len(filesA)) {
		t.Fatalf("file_count = %d, want %d", n(pubA["file_count"]), len(filesA))
	}
	// 写入对象存储的是规范化后的包体（theme.json 已规范化），size_bytes 为规范化解压总大小。
	canonA, err := domain.CanonicalThemeJSON(filesA["theme.json"])
	if err != nil {
		t.Fatalf("canonical theme.json: %v", err)
	}
	var totalSize int64
	for rel, data := range filesA {
		if rel == "theme.json" {
			data = canonA
		}
		totalSize += int64(len(data))
	}
	if n(pubA["size_bytes"]) != totalSize {
		t.Fatalf("size_bytes = %d, want %d", n(pubA["size_bytes"]), totalSize)
	}
	themeIDA := s(pubA["theme_id"])
	st, detailA := api(t, http.MethodGet, "/api/admin/v1/themes/"+themeIDA, nil, adminHdr)
	wantStatus(t, st, 200, detailA, "get artifact theme detail")
	if s(m(detailA["theme"])["name"]) != "W21 Theme" || s(m(detailA["theme"])["vendor"]) != "NiceShoply" {
		t.Fatalf("unexpected theme summary: %v", detailA["theme"])
	}
	if len(list(detailA["versions"])) != 1 || s(m(list(detailA["versions"])[0])["checksum"]) != wantChecksumA {
		t.Fatalf("unexpected artifact versions: %v", detailA["versions"])
	}

	keyZ := "com.example.w21z-" + suffix
	filesZ := themeTestFiles(keyZ, "1.0.0", themeLogoV1)
	wantChecksumZ, err := domain.ComputeBundleChecksum(filesZ)
	if err != nil {
		t.Fatalf("compute ordinary checksum: %v", err)
	}
	pubZ := themePublish(t, env.ts, adminHdr, themeOrdinary(t, filesZ, ""))
	if s(pubZ["checksum"]) != wantChecksumZ {
		t.Fatalf("ordinary zip checksum = %s, want %s", s(pubZ["checksum"]), wantChecksumZ)
	}
	keyT := "com.example.w21t-" + suffix
	filesT := themeTestFiles(keyT, "1.0.0", themeLogoV1)
	wantChecksumT, err := domain.ComputeBundleChecksum(filesT)
	if err != nil {
		t.Fatalf("compute top-dir checksum: %v", err)
	}
	pubT := themePublish(t, env.ts, adminHdr, themeOrdinary(t, filesT, "my-theme/"))
	if s(pubT["checksum"]) != wantChecksumT {
		t.Fatalf("single top-level dir zip checksum = %s, want %s", s(pubT["checksum"]), wantChecksumT)
	}

	// 5) 非法包 → 400 VALIDATION_FAILED（带 details）且无副作用。
	invalidKeyBase := "com.example.w21bad-" + suffix
	type invalidCase struct {
		name string
		key  string
		zip  func(key string) []byte
	}
	makeBase := func(key string) map[string][]byte { return themeTestFiles(key, "1.0.0", themeLogoV1) }
	invalidCases := []invalidCase{
		{"locked checkout template", invalidKeyBase + "1", func(key string) []byte {
			files := makeBase(key)
			files["templates/checkout.json"] = []byte(`{"template":"checkout","sections":{},"order":[]}`)
			return themeOrdinary(t, files, "")
		}},
		{"forbidden app.js", invalidKeyBase + "2", func(key string) []byte {
			files := makeBase(key)
			files["app.js"] = []byte("alert(1)")
			return themeOrdinary(t, files, "")
		}},
		{"forbidden assets/app.js", invalidKeyBase + "3", func(key string) []byte {
			files := makeBase(key)
			files["assets/app.js"] = []byte("alert(1)")
			return themeOrdinary(t, files, "")
		}},
		{"path traversal entry", invalidKeyBase + "4", func(key string) []byte {
			files := makeBase(key)
			entries := []themeZipEntry{{name: "../evil.json", data: []byte(`{}`)}}
			for _, rel := range themeSortedKeys(files) {
				entries = append(entries, themeZipEntry{name: rel, data: files[rel]})
			}
			return themeZip(t, entries)
		}},
		{"missing theme.json", invalidKeyBase + "5", func(key string) []byte {
			files := makeBase(key)
			delete(files, "theme.json")
			return themeOrdinary(t, files, "")
		}},
		{"oversized asset file", invalidKeyBase + "6", func(key string) []byte {
			files := makeBase(key)
			files["assets/huge.png"] = bytes.Repeat([]byte("a"), domain.MaxFileBytes+1)
			return themeOrdinary(t, files, "")
		}},
		{"hidden file", invalidKeyBase + "7", func(key string) []byte {
			files := makeBase(key)
			files[".env"] = []byte("SECRET=1")
			return themeOrdinary(t, files, "")
		}},
	}
	for _, tc := range invalidCases {
		st, body, _ := themeUploadOn(t, env.ts, tc.zip(tc.key), with(adminHdr, "Idempotency-Key", idemKey()))
		wantStatus(t, st, 400, body, "invalid theme package: "+tc.name)
		wantErrCode(t, body, "VALIDATION_FAILED")
		if len(list(body["details"])) == 0 {
			t.Fatalf("%s: missing validation details: %v", tc.name, body)
		}
		if cnt := sqlInt(t, `SELECT count(*) FROM theme.themes WHERE tenant_id = $1::uuid AND theme_key = $2`, tid(), tc.key); cnt != 0 {
			t.Fatalf("%s: invalid package must not create theme row", tc.name)
		}
		if cnt := sqlInt(t, `SELECT count(*) FROM theme.theme_versions v JOIN theme.themes t ON t.tenant_id = v.tenant_id AND t.id = v.theme_id WHERE v.tenant_id = $1::uuid AND t.theme_key = $2`, tid(), tc.key); cnt != 0 {
			t.Fatalf("%s: invalid package must not create version row", tc.name)
		}
	}

	// 写端点缺少 Idempotency-Key → 400；multipart 缺少 file 字段 → 400。
	st, missIdem, _ := themeUploadOn(t, env.ts, fixture, adminHdr)
	wantStatus(t, st, 400, missIdem, "publish without idempotency key")
	wantErrCode(t, missIdem, "VALIDATION_REQUIRED_FIELD")
	noFileBody, noFileCT := themeMultipart(t, "", "", nil)
	st, raw, _ := themeRawOn(t, env.ts, http.MethodPost, "/api/admin/v1/themes", noFileBody, noFileCT, with(adminHdr, "Idempotency-Key", idemKey(), "Accept", "application/json"))
	wantStatus(t, st, 400, themeDecode(t, raw), "publish without file field")
	wantErrCode(t, themeDecode(t, raw), "VALIDATION_REQUIRED_FIELD")

	// 6) 游标分页（独立租户，两个主题，limit=1）。
	tsP, _, hdrP := themeTenant(t)
	p1 := themePublish(t, tsP, hdrP, themeArtifact(t, themeTestFiles("com.example.w21p1-"+suffix, "1.0.0", themeLogoV1)))
	p2 := themePublish(t, tsP, hdrP, themeArtifact(t, themeTestFiles("com.example.w21p2-"+suffix, "1.0.0", themeLogoV1)))
	if p1["theme_id"] == p2["theme_id"] {
		t.Fatalf("two pagination themes must have distinct ids")
	}
	st, page1 := pkgAPI(t, tsP, http.MethodGet, "/api/admin/v1/themes?limit=1", nil, hdrP)
	wantStatus(t, st, 200, page1, "list page 1")
	if len(list(page1["items"])) != 1 || s(page1["next_cursor"]) == "" {
		t.Fatalf("page 1 unexpected: %v", page1)
	}
	st, page2 := pkgAPI(t, tsP, http.MethodGet, "/api/admin/v1/themes?limit=1&cursor="+url.QueryEscape(s(page1["next_cursor"])), nil, hdrP)
	wantStatus(t, st, 200, page2, "list page 2")
	itemsPage2 := list(page2["items"])
	if len(itemsPage2) != 1 || page2["next_cursor"] != nil {
		t.Fatalf("page 2 unexpected: %v", page2)
	}
	if s(m(list(page1["items"])[0])["theme_key"]) == s(m(itemsPage2[0])["theme_key"]) {
		t.Fatalf("pagination returned duplicate theme")
	}
}

// ---------- UC-THEME-014：preview / activate / rollback 状态机与 settings_data 快照 ----------

func TestThemeStateMachine(t *testing.T) {
	ts, _, hdr := themeTenant(t)
	key := "com.example.w21sm-" + suffix8()
	filesV1 := themeTestFiles(key, "1.0.0", themeLogoV1)
	filesV2 := themeTestFiles(key, "1.1.0", themeLogoV1)
	filesV3 := themeTestFiles(key, "2.0.0", themeLogoV1)
	pub1 := themePublish(t, ts, hdr, themeArtifact(t, filesV1))
	pub2 := themePublish(t, ts, hdr, themeOrdinary(t, filesV2, ""))
	pub3 := themePublish(t, ts, hdr, themeArtifact(t, filesV3))
	themeID := s(pub1["theme_id"])
	if s(pub2["theme_id"]) != themeID || s(pub3["theme_id"]) != themeID {
		t.Fatalf("versions must share theme id: %s %s %s", themeID, s(pub2["theme_id"]), s(pub3["theme_id"]))
	}

	state := themeStateOn(t, ts, hdr)
	for _, slot := range []string{"active", "previous", "preview"} {
		if themeSlot(t, state, slot) != nil {
			t.Fatalf("fresh tenant %s slot should be null: %v", slot, state)
		}
	}

	// preview 只改 preview，不影响 active/previous。
	st, body := themeVersionAction(t, ts, hdr, "preview", themeID, "1.0.0", map[string]any{"color": "#ff0000"})
	wantStatus(t, st, 200, body, "preview v1")
	if themeSlot(t, body, "active") != nil || themeSlot(t, body, "previous") != nil {
		t.Fatalf("preview must not touch active/previous: %v", body)
	}
	prevSlot := themeSlot(t, body, "preview")
	if s(prevSlot["version"]) != "1.0.0" || s(m(prevSlot["settings_data"])["color"]) != "#ff0000" || s(prevSlot["theme_key"]) != key {
		t.Fatalf("unexpected preview pointer: %v", prevSlot)
	}
	st, body = themeVersionAction(t, ts, hdr, "preview", themeID, "1.1.0", map[string]any{"color": "#0000ff"})
	wantStatus(t, st, 200, body, "preview v2")
	if themeSlot(t, body, "active") != nil || themeSlot(t, body, "previous") != nil {
		t.Fatalf("second preview must not touch active/previous: %v", body)
	}
	if s(themeSlot(t, body, "preview")["version"]) != "1.1.0" || s(m(themeSlot(t, body, "preview")["settings_data"])["color"]) != "#0000ff" {
		t.Fatalf("unexpected preview after second preview: %v", body)
	}

	// activate v1：active=目标，settings_data=red；preview 保持 v2/blue。
	st, body = themeVersionAction(t, ts, hdr, "activate", themeID, "1.0.0", map[string]any{"color": "#ff0000"})
	wantStatus(t, st, 200, body, "activate v1")
	active := themeSlot(t, body, "active")
	if active == nil || s(active["version"]) != "1.0.0" || s(m(active["settings_data"])["color"]) != "#ff0000" {
		t.Fatalf("unexpected active after activating v1: %v", body)
	}
	if themeSlot(t, body, "previous") != nil {
		t.Fatalf("previous must stay null after first activation: %v", body)
	}
	if s(themeSlot(t, body, "preview")["version"]) != "1.1.0" || s(m(themeSlot(t, body, "preview")["settings_data"])["color"]) != "#0000ff" {
		t.Fatalf("activate must not touch preview: %v", body)
	}

	// activate v2（省略 settings_data）→ active v2 settings_data={}；previous=v1 且保留 red 快照。
	st, body = themeVersionAction(t, ts, hdr, "activate", themeID, "1.1.0", nil)
	wantStatus(t, st, 200, body, "activate v2")
	active = themeSlot(t, body, "active")
	if s(active["version"]) != "1.1.0" || len(m(active["settings_data"])) != 0 {
		t.Fatalf("active v2 must default settings_data to {}: %v", active)
	}
	prevSlot = themeSlot(t, body, "previous")
	if prevSlot == nil || s(prevSlot["version"]) != "1.0.0" || s(m(prevSlot["settings_data"])["color"]) != "#ff0000" {
		t.Fatalf("previous must keep v1 settings_data snapshot: %v", prevSlot)
	}

	// activate v3 → previous=v2（快照 {}）。
	st, body = themeVersionAction(t, ts, hdr, "activate", themeID, "2.0.0", map[string]any{"color": "#008000"})
	wantStatus(t, st, 200, body, "activate v3")
	active = themeSlot(t, body, "active")
	if s(active["version"]) != "2.0.0" || s(m(active["settings_data"])["color"]) != "#008000" {
		t.Fatalf("unexpected active v3: %v", body)
	}
	prevSlot = themeSlot(t, body, "previous")
	if prevSlot == nil || s(prevSlot["version"]) != "1.1.0" || len(m(prevSlot["settings_data"])) != 0 {
		t.Fatalf("previous must be v2 with empty snapshot: %v", prevSlot)
	}

	// 再次 activate 当前 active（同 theme/version/checksum）→ 幂等，不覆盖 previous，不改动 active settings。
	st, body = themeVersionAction(t, ts, hdr, "activate", themeID, "2.0.0", map[string]any{"color": "#ffff00"})
	wantStatus(t, st, 200, body, "idempotent activate v3")
	if s(themeSlot(t, body, "active")["version"]) != "2.0.0" || s(m(themeSlot(t, body, "active")["settings_data"])["color"]) != "#008000" {
		t.Fatalf("idempotent activate must keep active settings: %v", body)
	}
	if s(themeSlot(t, body, "previous")["version"]) != "1.1.0" {
		t.Fatalf("idempotent activate must not overwrite previous: %v", body)
	}

	// rollback（空 body）：active↔previous 交换，恢复 previous 的 settings_data 快照。
	st, body = themeRollbackOn(t, ts, hdr, nil)
	wantStatus(t, st, 200, body, "rollback empty body")
	active = themeSlot(t, body, "active")
	if s(active["version"]) != "1.1.0" || len(m(active["settings_data"])) != 0 {
		t.Fatalf("rollback active must be v2 with its empty snapshot: %v", active)
	}
	prevSlot = themeSlot(t, body, "previous")
	if prevSlot == nil || s(prevSlot["version"]) != "2.0.0" || s(m(prevSlot["settings_data"])["color"]) != "#008000" {
		t.Fatalf("rollback previous must be v3 with green snapshot: %v", prevSlot)
	}
	if s(themeSlot(t, body, "preview")["version"]) != "1.1.0" || s(m(themeSlot(t, body, "preview")["settings_data"])["color"]) != "#0000ff" {
		t.Fatalf("rollback must not touch preview: %v", body)
	}

	// rollback 带 settings_data：恢复 previous 版本但用请求设置覆盖快照。
	st, body = themeRollbackOn(t, ts, hdr, map[string]any{"settings_data": map[string]any{"color": "#ffa500"}})
	wantStatus(t, st, 200, body, "rollback with settings override")
	active = themeSlot(t, body, "active")
	if s(active["version"]) != "2.0.0" || s(m(active["settings_data"])["color"]) != "#ffa500" {
		t.Fatalf("rollback override active unexpected: %v", active)
	}
	prevSlot = themeSlot(t, body, "previous")
	if prevSlot == nil || s(prevSlot["version"]) != "1.1.0" || len(m(prevSlot["settings_data"])) != 0 {
		t.Fatalf("rollback override previous unexpected: %v", prevSlot)
	}

	// 未知 theme / version → 404 NOT_FOUND。
	unknownTheme := ids.New()
	st, body = themeVersionAction(t, ts, hdr, "preview", unknownTheme, "1.0.0", nil)
	wantStatus(t, st, 404, body, "preview unknown theme")
	wantErrCode(t, body, "NOT_FOUND")
	st, body = themeVersionAction(t, ts, hdr, "activate", unknownTheme, "1.0.0", nil)
	wantStatus(t, st, 404, body, "activate unknown theme")
	wantErrCode(t, body, "NOT_FOUND")
	st, body = pkgAPI(t, ts, http.MethodGet, "/api/admin/v1/themes/"+unknownTheme, nil, hdr)
	wantStatus(t, st, 404, body, "get unknown theme")
	wantErrCode(t, body, "NOT_FOUND")
	st, body = themeVersionAction(t, ts, hdr, "preview", themeID, "9.9.9", nil)
	wantStatus(t, st, 404, body, "preview unknown version")
	wantErrCode(t, body, "NOT_FOUND")
	st, body = themeVersionAction(t, ts, hdr, "activate", themeID, "9.9.9", nil)
	wantStatus(t, st, 404, body, "activate unknown version")
	wantErrCode(t, body, "NOT_FOUND")

	// 严格 JSON：未知字段 / settings_data 非对象 / 缺 version → 400。
	st, body = pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/themes/"+themeID+"/preview",
		map[string]any{"version": "2.0.0", "bogus": true}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, body, "preview unknown field")
	wantErrCode(t, body, "VALIDATION_FAILED")
	st, body = pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/themes/"+themeID+"/preview",
		map[string]any{"version": "2.0.0", "settings_data": []any{"not", "object"}}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, body, "preview non-object settings_data")
	wantErrCode(t, body, "VALIDATION_FAILED")
	st, body = pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/themes/"+themeID+"/activate",
		map[string]any{"settings_data": map[string]any{"color": "x"}}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, body, "activate missing version")
	wantErrCode(t, body, "VALIDATION_REQUIRED_FIELD")

	// 仅有一个版本（无 previous）时 rollback → 409 CONFLICT_NO_PREVIOUS_VERSION 且指针不变。
	ts2, _, hdr2 := themeTenant(t)
	key2 := "com.example.w21sm2-" + suffix8()
	pub := themePublish(t, ts2, hdr2, themeArtifact(t, themeTestFiles(key2, "1.0.0", themeLogoV1)))
	themeID2 := s(pub["theme_id"])
	st, body = themeVersionAction(t, ts2, hdr2, "activate", themeID2, "1.0.0", map[string]any{"color": "#008080"})
	wantStatus(t, st, 200, body, "activate only version")
	st, body = themeRollbackOn(t, ts2, hdr2, nil)
	wantStatus(t, st, 409, body, "rollback without previous")
	wantErrCode(t, body, "CONFLICT_NO_PREVIOUS_VERSION")
	state2 := themeStateOn(t, ts2, hdr2)
	if s(themeSlot(t, state2, "active")["version"]) != "1.0.0" || s(m(themeSlot(t, state2, "active")["settings_data"])["color"]) != "#008080" || themeSlot(t, state2, "previous") != nil {
		t.Fatalf("failed rollback must keep pointers unchanged: %v", state2)
	}
}

// ---------- UC-THEME-015：完整性 checksum 篡改拒绝 ----------

func TestThemeIntegrityChecksumMismatch(t *testing.T) {
	ts, tenantID, hdr := themeTenant(t)
	key := "com.example.w21int-" + suffix8()
	pub1 := themePublish(t, ts, hdr, themeArtifact(t, themeTestFiles(key, "1.0.0", themeLogoV1)))
	themePublish(t, ts, hdr, themeArtifact(t, themeTestFiles(key, "1.1.0", themeLogoV1)))
	themePublish(t, ts, hdr, themeArtifact(t, themeTestFiles(key, "2.0.0", themeLogoV1)))
	themeID := s(pub1["theme_id"])
	st, body := themeVersionAction(t, ts, hdr, "activate", themeID, "1.0.0", map[string]any{"color": "#ff0000"})
	wantStatus(t, st, 200, body, "activate v1")
	st, body = themeVersionAction(t, ts, hdr, "activate", themeID, "1.1.0", map[string]any{"color": "#0000ff"})
	wantStatus(t, st, 200, body, "activate v2")
	if s(themeSlot(t, body, "active")["version"]) != "1.1.0" || s(themeSlot(t, body, "previous")["version"]) != "1.0.0" {
		t.Fatalf("unexpected initial pointers: %v", body)
	}

	objectPath := func(version, rel string) string {
		return filepath.Join(env.cfg.MediaRoot, "objects", "t", tenantID, "themes", key, version, filepath.FromSlash(rel))
	}

	// 篡改 previous（v1）对象存储中的 logo.svg。
	v1Logo := objectPath("1.0.0", "assets/logo.svg")
	orig, err := os.ReadFile(v1Logo)
	if err != nil {
		t.Fatalf("read stored v1 logo: %v", err)
	}
	tampered := append(append([]byte(nil), orig...), []byte("<!--tampered-->")...)
	if err := os.WriteFile(v1Logo, tampered, 0o644); err != nil {
		t.Fatalf("tamper v1 logo: %v", err)
	}

	// rollback 目标 previous 被篡改 → 409 THEME_CHECKSUM_MISMATCH，指针不变。
	st, body = themeRollbackOn(t, ts, hdr, nil)
	wantStatus(t, st, 409, body, "rollback tampered previous")
	wantErrCode(t, body, "THEME_CHECKSUM_MISMATCH")
	state := themeStateOn(t, ts, hdr)
	if s(themeSlot(t, state, "active")["version"]) != "1.1.0" || s(themeSlot(t, state, "previous")["version"]) != "1.0.0" {
		t.Fatalf("failed rollback must not change pointers: %v", state)
	}

	// activate 被篡改的 v1 → 409 THEME_CHECKSUM_MISMATCH，指针不变。
	st, body = themeVersionAction(t, ts, hdr, "activate", themeID, "1.0.0", nil)
	wantStatus(t, st, 409, body, "activate tampered v1")
	wantErrCode(t, body, "THEME_CHECKSUM_MISMATCH")
	state = themeStateOn(t, ts, hdr)
	if s(themeSlot(t, state, "active")["version"]) != "1.1.0" || s(themeSlot(t, state, "previous")["version"]) != "1.0.0" {
		t.Fatalf("failed activate must not change pointers: %v", state)
	}

	// 篡改当前 active（v2）的模板文件 → 再次 activate v2 拒绝；公开 active 返回 503 THEME_STORAGE_UNAVAILABLE。
	v2Template := objectPath("1.1.0", "templates/index.json")
	if err := os.WriteFile(v2Template, []byte(`{"template":"index","sections":{"hacked":{}},"order":[]}`), 0o644); err != nil {
		t.Fatalf("tamper v2 template: %v", err)
	}
	st, body = themeVersionAction(t, ts, hdr, "activate", themeID, "1.1.0", nil)
	wantStatus(t, st, 409, body, "activate tampered current active")
	wantErrCode(t, body, "THEME_CHECKSUM_MISMATCH")
	state = themeStateOn(t, ts, hdr)
	if s(themeSlot(t, state, "active")["version"]) != "1.1.0" || s(themeSlot(t, state, "previous")["version"]) != "1.0.0" {
		t.Fatalf("failed activate (tampered active) must not change pointers: %v", state)
	}
	st, raw, _ := themeRawOn(t, ts, http.MethodGet, "/api/v1/theme/active", nil, "", map[string]string{"Accept": "application/json"})
	wantStatus(t, st, 503, themeDecode(t, raw), "public active with tampered content")
	wantErrCode(t, themeDecode(t, raw), "THEME_STORAGE_UNAVAILABLE")

	// 删除未激活 v3 的对象文件 → activate v3 返回 409 THEME_CHECKSUM_MISMATCH，指针不变。
	v3Logo := objectPath("2.0.0", "assets/logo.svg")
	if err := os.Remove(v3Logo); err != nil {
		t.Fatalf("remove v3 logo: %v", err)
	}
	st, body = themeVersionAction(t, ts, hdr, "activate", themeID, "2.0.0", nil)
	wantStatus(t, st, 409, body, "activate v3 with missing object")
	wantErrCode(t, body, "THEME_CHECKSUM_MISMATCH")
	state = themeStateOn(t, ts, hdr)
	if s(themeSlot(t, state, "active")["version"]) != "1.1.0" || s(themeSlot(t, state, "previous")["version"]) != "1.0.0" {
		t.Fatalf("failed activate v3 must not change pointers: %v", state)
	}
}

// ---------- UC-THEME-016：权限与租户隔离 ----------

func TestThemePermissionsAndTenantIsolation(t *testing.T) {
	adminHdr := adminAuth(t)
	suffix := suffix8()

	// 未认证 → 401。
	st, body := api(t, http.MethodGet, "/api/admin/v1/themes", nil, nil)
	wantStatus(t, st, 401, body, "themes list unauthenticated")
	wantErrCode(t, body, "AUTH_UNAUTHENTICATED")
	st, body, _ = themeUploadOn(t, env.ts, themeArtifact(t, themeTestFiles("com.example.w21unauth-"+suffix, "1.0.0", themeLogoV1)), nil)
	wantStatus(t, st, 401, body, "publish unauthenticated")
	wantErrCode(t, body, "AUTH_UNAUTHENTICATED")

	// 无 themes:manage 权限管理员 → 403 AUTH_FORBIDDEN。
	noPermHdr := pkgLoginLimited(t, []string{"order:read"}, "w21_noperm")
	st, body = api(t, http.MethodGet, "/api/admin/v1/themes", nil, noPermHdr)
	wantStatus(t, st, 403, body, "themes list without permission")
	wantErrCode(t, body, "AUTH_FORBIDDEN")
	st, body, _ = themeUploadOn(t, env.ts, themeArtifact(t, themeTestFiles("com.example.w21noperm-"+suffix, "1.0.0", themeLogoV1)), with(noPermHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 403, body, "publish without permission")
	wantErrCode(t, body, "AUTH_FORBIDDEN")
	st, body = api(t, http.MethodPost, "/api/admin/v1/themes/rollback", nil, with(noPermHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 403, body, "rollback without permission")
	wantErrCode(t, body, "AUTH_FORBIDDEN")

	// 拥有 themes:manage 的受限管理员可读可写。
	themeHdr := pkgLoginLimited(t, []string{domain.PermThemeManage}, "w21_themeperm")
	st, body = api(t, http.MethodGet, "/api/admin/v1/themes", nil, themeHdr)
	wantStatus(t, st, 200, body, "themes list with permission")
	st, body = api(t, http.MethodGet, "/api/admin/v1/themes/state", nil, themeHdr)
	wantStatus(t, st, 200, body, "theme state with permission")
	limitedKey := "com.example.w21limited-" + suffix
	st, body, _ = themeUploadOn(t, env.ts, themeArtifact(t, themeTestFiles(limitedKey, "1.0.0", themeLogoV1)), with(themeHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, body, "publish with permission")

	// 租户 A 发布并激活主题。
	keyA := "com.example.w21tenanta-" + suffix
	pubA1 := themePublish(t, env.ts, adminHdr, themeArtifact(t, themeTestFiles(keyA, "1.0.0", themeLogoV1)))
	themeIDA := s(pubA1["theme_id"])
	st, body = themeVersionAction(t, env.ts, adminHdr, "activate", themeIDA, "1.0.0", map[string]any{"color": "#ff0000"})
	wantStatus(t, st, 200, body, "tenant A activate")
	st, rawA, _ := themeRawOn(t, env.ts, http.MethodGet, "/api/v1/theme/active", nil, "", map[string]string{"Accept": "application/json"})
	wantStatus(t, st, 200, themeDecode(t, rawA), "tenant A public active")
	if s(themeDecode(t, rawA)["theme_key"]) != keyA {
		t.Fatalf("tenant A public active theme = %s, want %s", s(themeDecode(t, rawA)["theme_key"]), keyA)
	}

	// 租户 B：独立 server/默认租户上下文；看不到租户 A 的主题与指针，且公开 active 无激活主题 → 404。
	tsB, _, hdrB := themeTenant(t)
	stateB := themeStateOn(t, tsB, hdrB)
	for _, slot := range []string{"active", "previous", "preview"} {
		if themeSlot(t, stateB, slot) != nil {
			t.Fatalf("tenant B %s slot must be null, got %v", slot, stateB)
		}
	}
	st, listB := pkgAPI(t, tsB, http.MethodGet, "/api/admin/v1/themes?limit=100", nil, hdrB)
	wantStatus(t, st, 200, listB, "tenant B list themes")
	if len(list(listB["items"])) != 0 {
		t.Fatalf("tenant B must see no themes, got %v", listB["items"])
	}
	st, body = pkgAPI(t, tsB, http.MethodGet, "/api/admin/v1/themes/"+themeIDA, nil, hdrB)
	wantStatus(t, st, 404, body, "tenant B get tenant A theme")
	wantErrCode(t, body, "NOT_FOUND")
	st, body = themeVersionAction(t, tsB, hdrB, "preview", themeIDA, "1.0.0", nil)
	wantStatus(t, st, 404, body, "tenant B preview tenant A theme")
	wantErrCode(t, body, "NOT_FOUND")
	st, body = themeVersionAction(t, tsB, hdrB, "activate", themeIDA, "1.0.0", nil)
	wantStatus(t, st, 404, body, "tenant B activate tenant A theme")
	wantErrCode(t, body, "NOT_FOUND")
	st, rawB, _ := themeRawOn(t, tsB, http.MethodGet, "/api/v1/theme/active", nil, "", map[string]string{"Accept": "application/json"})
	wantStatus(t, st, 404, themeDecode(t, rawB), "tenant B public active without theme")
	wantErrCode(t, themeDecode(t, rawB), "THEME_NOT_ACTIVE")

	// 租户 B 发布并激活自己的主题；双方列表与公开 active 互不串租户。
	keyB := "com.example.w21tenantb-" + suffix
	pubB1 := themePublish(t, tsB, hdrB, themeArtifact(t, themeTestFiles(keyB, "1.0.0", themeLogoV2)))
	themeIDB := s(pubB1["theme_id"])
	st, body = themeVersionAction(t, tsB, hdrB, "activate", themeIDB, "1.0.0", map[string]any{"color": "#0000ff"})
	wantStatus(t, st, 200, body, "tenant B activate")
	st, rawB, _ = themeRawOn(t, tsB, http.MethodGet, "/api/v1/theme/active", nil, "", map[string]string{"Accept": "application/json"})
	wantStatus(t, st, 200, themeDecode(t, rawB), "tenant B public active")
	if s(themeDecode(t, rawB)["theme_key"]) != keyB {
		t.Fatalf("tenant B public active theme = %s, want %s", s(themeDecode(t, rawB)["theme_key"]), keyB)
	}
	// 租户 A 的公开 active 仍为 A 主题。
	st, rawA, _ = themeRawOn(t, env.ts, http.MethodGet, "/api/v1/theme/active", nil, "", map[string]string{"Accept": "application/json"})
	wantStatus(t, st, 200, themeDecode(t, rawA), "tenant A public active after tenant B")
	if s(themeDecode(t, rawA)["theme_key"]) != keyA {
		t.Fatalf("tenant A public active leaked: %v", themeDecode(t, rawA))
	}
	st, detailB := pkgAPI(t, tsB, http.MethodGet, "/api/admin/v1/themes/"+themeIDB, nil, hdrB)
	wantStatus(t, st, 200, detailB, "tenant B get own theme")
	if s(m(detailB["theme"])["theme_key"]) != keyB {
		t.Fatalf("tenant B detail unexpected: %v", detailB)
	}
	// 租户 A 列表包含自己的主题但不包含租户 B 的主题。
	st, listA := api(t, http.MethodGet, "/api/admin/v1/themes?limit=100", nil, adminHdr)
	wantStatus(t, st, 200, listA, "tenant A list themes")
	hasA, hasB := false, false
	for _, it := range list(listA["items"]) {
		switch s(m(it)["theme_key"]) {
		case keyA:
			hasA = true
		case keyB:
			hasB = true
		}
	}
	if !hasA || hasB {
		t.Fatalf("tenant A list isolation failed: hasA=%v hasB=%v", hasA, hasB)
	}
	st, listB = pkgAPI(t, tsB, http.MethodGet, "/api/admin/v1/themes?limit=100", nil, hdrB)
	wantStatus(t, st, 200, listB, "tenant B list themes again")
	if len(list(listB["items"])) != 1 || s(m(list(listB["items"])[0])["theme_key"]) != keyB {
		t.Fatalf("tenant B list unexpected: %v", listB)
	}
}

// ---------- UC-THEME-017：公开 active 主题与静态资源读取 ----------

func TestThemePublicActiveAndAssets(t *testing.T) {
	ts, _, hdr := themeTenant(t)
	key := "com.example.w21pub-" + suffix8()
	filesV1 := themeTestFiles(key, "1.0.0", themeLogoV1)
	filesV2 := themeTestFiles(key, "1.1.0", themeLogoV2)
	filesV2["assets/images/hero.svg"] = []byte(themeHeroV2)
	pubSettingsSchema := `{"type":"object","additionalProperties":false,"properties":{"color":{"type":"color"},"note":{"type":"text","maxLength":50}}}`
	filesV1["config/settings_schema.json"] = []byte(pubSettingsSchema)
	filesV2["config/settings_schema.json"] = []byte(pubSettingsSchema)

	// 激活前公开 active → 404 THEME_NOT_ACTIVE。
	st, raw, _ := themeRawOn(t, ts, http.MethodGet, "/api/v1/theme/active", nil, "", map[string]string{"Accept": "application/json"})
	wantStatus(t, st, 404, themeDecode(t, raw), "public active before activation")
	wantErrCode(t, themeDecode(t, raw), "THEME_NOT_ACTIVE")

	checksumV1, err := domain.ComputeBundleChecksum(filesV1)
	if err != nil {
		t.Fatalf("compute v1 checksum: %v", err)
	}
	checksumV2, err := domain.ComputeBundleChecksum(filesV2)
	if err != nil {
		t.Fatalf("compute v2 checksum: %v", err)
	}
	pub1 := themePublish(t, ts, hdr, themeArtifact(t, filesV1))
	pub2 := themePublish(t, ts, hdr, themeArtifact(t, filesV2))
	themeID := s(pub1["theme_id"])
	if s(pub2["theme_id"]) != themeID {
		t.Fatalf("version theme ids differ")
	}

	settings := map[string]any{"color": "#ff0000", "note": "public active settings"}
	st, body := themeVersionAction(t, ts, hdr, "activate", themeID, "1.0.0", settings)
	wantStatus(t, st, 200, body, "activate v1 for public")

	st, raw, _ = themeRawOn(t, ts, http.MethodGet, "/api/v1/theme/active", nil, "", map[string]string{"Accept": "application/json"})
	wantStatus(t, st, 200, themeDecode(t, raw), "public active v1")
	active := themeDecode(t, raw)
	if s(active["theme_key"]) != key || s(active["version"]) != "1.0.0" || s(active["checksum"]) != checksumV1 {
		t.Fatalf("unexpected public active header fields: %v", active)
	}
	manifest := m(active["manifest"])
	if s(manifest["id"]) != key || s(manifest["version"]) != "1.0.0" {
		t.Fatalf("unexpected manifest: %v", manifest)
	}
	if _, has := manifest["checksum"]; has {
		t.Fatalf("manifest must strip checksum: %v", manifest)
	}
	if _, has := manifest["signature"]; has {
		t.Fatalf("manifest must strip signature: %v", manifest)
	}
	schema := m(active["settings_schema"])
	if s(schema["type"]) != "object" || len(m(schema["properties"])) == 0 {
		t.Fatalf("unexpected settings_schema: %v", schema)
	}
	sd := m(active["settings_data"])
	if s(sd["color"]) != "#ff0000" || s(sd["note"]) != "public active settings" {
		t.Fatalf("unexpected settings_data: %v", sd)
	}
	templates := m(active["templates"])
	if len(templates) != 2 || m(templates["index"]) == nil || m(templates["product"]) == nil {
		t.Fatalf("unexpected templates: %v", templates)
	}
	locales := m(active["locales"])
	if len(locales) != 2 || locales["en"] == nil || locales["zh-CN"] == nil {
		t.Fatalf("unexpected locales: %v", locales)
	}
	assets := list(active["assets"])
	if len(assets) != 1 {
		t.Fatalf("v1 assets = %v, want 1", assets)
	}
	a0 := m(assets[0])
	if s(a0["path"]) != "assets/logo.svg" || s(a0["url"]) != "/api/v1/theme/active/assets/logo.svg" ||
		s(a0["sha256"]) != domain.SHA256Hex([]byte(themeLogoV1)) || n(a0["size_bytes"]) != int64(len(themeLogoV1)) {
		t.Fatalf("unexpected v1 asset entry: %v", a0)
	}

	// 资源读取：字节一致 + 响应头（Content-Type/ETag/Cache-Control/nosniff）。
	st, assetBytes, assetHdr := themeRawOn(t, ts, http.MethodGet, "/api/v1/theme/active/assets/logo.svg", nil, "", nil)
	if st != 200 {
		t.Fatalf("GET active logo.svg status=%d body=%s", st, assetBytes)
	}
	if string(assetBytes) != themeLogoV1 {
		t.Fatalf("asset bytes mismatch: %q", string(assetBytes))
	}
	wantETag := `"` + domain.SHA256Hex([]byte(themeLogoV1)) + `"`
	if assetHdr.Get("Content-Type") != "image/svg+xml" {
		t.Fatalf("asset Content-Type = %q", assetHdr.Get("Content-Type"))
	}
	if assetHdr.Get("ETag") != wantETag {
		t.Fatalf("asset ETag = %q, want %q", assetHdr.Get("ETag"), wantETag)
	}
	if assetHdr.Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Fatalf("asset Cache-Control = %q", assetHdr.Get("Cache-Control"))
	}
	if assetHdr.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("asset X-Content-Type-Options = %q", assetHdr.Get("X-Content-Type-Options"))
	}

	// If-None-Match 命中（含弱 ETag）→ 304；不匹配 → 200。
	st, noneBytes, _ := themeRawOn(t, ts, http.MethodGet, "/api/v1/theme/active/assets/logo.svg", nil, "", map[string]string{"If-None-Match": wantETag})
	if st != 304 || len(noneBytes) != 0 {
		t.Fatalf("If-None-Match exact: status=%d bodyLen=%d, want 304 empty", st, len(noneBytes))
	}
	st, _, _ = themeRawOn(t, ts, http.MethodGet, "/api/v1/theme/active/assets/logo.svg", nil, "", map[string]string{"If-None-Match": "W/" + wantETag})
	if st != 304 {
		t.Fatalf("If-None-Match weak: status=%d, want 304", st)
	}
	st, _, _ = themeRawOn(t, ts, http.MethodGet, "/api/v1/theme/active/assets/logo.svg", nil, "", map[string]string{"If-None-Match": `"deadbeef"`})
	if st != 200 {
		t.Fatalf("If-None-Match mismatch: status=%d, want 200", st)
	}

	// 非法 / 不存在 / 非 active 版本资源 → 404。
	for _, badPath := range []string{
		"/api/v1/theme/active/assets/missing.svg",
		"/api/v1/theme/active/assets/app.js",
		"/api/v1/theme/active/assets/images/hero.svg",
		"/api/v1/theme/active/assets/..%2ftheme.json",
		"/api/v1/theme/active/assets/../theme.json",
	} {
		st, raw, _ := themeRawOn(t, ts, http.MethodGet, badPath, nil, "", map[string]string{"Accept": "application/json"})
		if st != 404 {
			t.Fatalf("GET %s status=%d body=%s, want 404", badPath, st, raw)
		}
	}

	// 激活 v2：公开响应随之切换（settings_data、assets 按 path 排序、新增 images/hero.svg）。
	st, body = themeVersionAction(t, ts, hdr, "activate", themeID, "1.1.0", map[string]any{"color": "#0000ff"})
	wantStatus(t, st, 200, body, "activate v2 for public")
	st, raw, _ = themeRawOn(t, ts, http.MethodGet, "/api/v1/theme/active", nil, "", map[string]string{"Accept": "application/json"})
	wantStatus(t, st, 200, themeDecode(t, raw), "public active v2")
	active = themeDecode(t, raw)
	if s(active["version"]) != "1.1.0" || s(active["checksum"]) != checksumV2 || s(m(active["settings_data"])["color"]) != "#0000ff" {
		t.Fatalf("unexpected public active v2: %v", active)
	}
	assets = list(active["assets"])
	if len(assets) != 2 {
		t.Fatalf("v2 assets = %v, want 2", assets)
	}
	if s(m(assets[0])["path"]) != "assets/images/hero.svg" || s(m(assets[1])["path"]) != "assets/logo.svg" {
		t.Fatalf("v2 assets must be sorted by path: %v", assets)
	}
	if s(m(assets[0])["url"]) != "/api/v1/theme/active/assets/images/hero.svg" {
		t.Fatalf("unexpected hero url: %v", assets[0])
	}
	st, logoV2Bytes, _ := themeRawOn(t, ts, http.MethodGet, "/api/v1/theme/active/assets/logo.svg", nil, "", nil)
	if st != 200 || string(logoV2Bytes) != themeLogoV2 {
		t.Fatalf("active v2 logo mismatch: status=%d bytes=%q", st, string(logoV2Bytes))
	}
	st, heroBytes, heroHdr := themeRawOn(t, ts, http.MethodGet, "/api/v1/theme/active/assets/images/hero.svg", nil, "", nil)
	if st != 200 || string(heroBytes) != themeHeroV2 {
		t.Fatalf("hero asset mismatch: status=%d bytes=%q", st, string(heroBytes))
	}
	if heroHdr.Get("Content-Type") != "image/svg+xml" {
		t.Fatalf("hero Content-Type = %q", heroHdr.Get("Content-Type"))
	}
}

// ---------- UC-THEME-018：幂等、审计与并发 ----------

func TestThemeIdempotencyAuditAndConcurrency(t *testing.T) {
	ts, tenantID, hdr := themeTenant(t)
	key := "com.example.w21idem-" + suffix8()
	filesV1 := themeTestFiles(key, "1.0.0", themeLogoV1)
	filesV2 := themeTestFiles(key, "1.1.0", themeLogoV1)
	filesV3 := themeTestFiles(key, "2.0.0", themeLogoV1)
	zipV1 := themeArtifact(t, filesV1)
	zipV2 := themeArtifact(t, filesV2)
	zipV3 := themeArtifact(t, filesV3)

	// 发布幂等：同 Idempotency-Key 重放返回相同响应（201 + Idempotency-Replayed）。
	pubKey := idemKey()
	st1, body1, hdr1 := themeUploadOn(t, ts, zipV1, with(hdr, "Idempotency-Key", pubKey))
	wantStatus(t, st1, 201, body1, "publish first")
	if hdr1.Get("Idempotency-Replayed") != "" {
		t.Fatalf("first publish must not carry replay header")
	}
	st2, body2, hdr2 := themeUploadOn(t, ts, zipV1, with(hdr, "Idempotency-Key", pubKey))
	wantStatus(t, st2, 201, body2, "publish replay")
	if hdr2.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("replay header missing: %q", hdr2.Get("Idempotency-Replayed"))
	}
	if s(body1["id"]) != s(body2["id"]) || s(body1["checksum"]) != s(body2["checksum"]) {
		t.Fatalf("replayed publish body differs: %v vs %v", body1, body2)
	}
	themeID := s(body1["theme_id"])

	// 同键不同请求 → 409 CONFLICT_IDEMPOTENCY。
	differentZip := themeOrdinary(t, themeTestFiles(key, "1.0.0", themeLogoV2), "")
	st3, body3, _ := themeUploadOn(t, ts, differentZip, with(hdr, "Idempotency-Key", pubKey))
	wantStatus(t, st3, 409, body3, "publish same idempotency key different body")
	wantErrCode(t, body3, "CONFLICT_IDEMPOTENCY")
	if cnt := sqlInt(t, `SELECT count(*) FROM theme.theme_versions WHERE tenant_id = $1::uuid AND theme_id = $2::uuid`, tenantID, themeID); cnt != 1 {
		t.Fatalf("idempotency conflict must not create version, count=%d", cnt)
	}

	// preview 幂等：同键同请求回放相同响应；同键不同请求 409。
	pvKey := idemKey()
	pvPayload := map[string]any{"version": "1.0.0", "settings_data": map[string]any{"color": "#ff0000"}}
	st4, pv1 := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/themes/"+themeID+"/preview", pvPayload, with(hdr, "Idempotency-Key", pvKey))
	wantStatus(t, st4, 200, pv1, "preview first")
	st5, pv2 := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/themes/"+themeID+"/preview", pvPayload, with(hdr, "Idempotency-Key", pvKey))
	wantStatus(t, st5, 200, pv2, "preview replay")
	if s(themeSlot(t, pv1, "preview")["version"]) != s(themeSlot(t, pv2, "preview")["version"]) ||
		s(themeSlot(t, pv1, "preview")["version_id"]) != s(themeSlot(t, pv2, "preview")["version_id"]) {
		t.Fatalf("preview replay body differs: %v vs %v", pv1, pv2)
	}
	st6, pvConflict := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/themes/"+themeID+"/preview",
		map[string]any{"version": "1.0.0", "settings_data": map[string]any{"color": "#0000ff"}}, with(hdr, "Idempotency-Key", pvKey))
	wantStatus(t, st6, 409, pvConflict, "preview same key different payload")
	wantErrCode(t, pvConflict, "CONFLICT_IDEMPOTENCY")

	// 发布 v2/v3 并走一遍 activate / rollback 以产生审计记录。
	pub2 := themePublish(t, ts, hdr, zipV2)
	pub3 := themePublish(t, ts, hdr, zipV3)
	if s(pub2["theme_id"]) != themeID || s(pub3["theme_id"]) != themeID {
		t.Fatalf("v2/v3 must belong to theme %s", themeID)
	}
	ak1 := idemKey()
	st7, act1 := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/themes/"+themeID+"/activate",
		map[string]any{"version": "1.0.0", "settings_data": map[string]any{"color": "#ff0000"}}, with(hdr, "Idempotency-Key", ak1))
	wantStatus(t, st7, 200, act1, "activate v1 first")
	st8, act1Replay := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/themes/"+themeID+"/activate",
		map[string]any{"version": "1.0.0", "settings_data": map[string]any{"color": "#ff0000"}}, with(hdr, "Idempotency-Key", ak1))
	wantStatus(t, st8, 200, act1Replay, "activate v1 replay")
	if s(themeSlot(t, act1, "active")["version_id"]) != s(themeSlot(t, act1Replay, "active")["version_id"]) {
		t.Fatalf("activate replay differs: %v vs %v", act1, act1Replay)
	}
	st9, body := themeVersionAction(t, ts, hdr, "activate", themeID, "1.1.0", map[string]any{"color": "#0000ff"})
	wantStatus(t, st9, 200, body, "activate v2")
	st10, rb := themeRollbackOn(t, ts, hdr, nil)
	wantStatus(t, st10, 200, rb, "rollback after activate v2")
	if s(themeSlot(t, rb, "active")["version"]) != "1.0.0" || s(themeSlot(t, rb, "previous")["version"]) != "1.1.0" {
		t.Fatalf("unexpected state after rollback: %v", rb)
	}

	// 审计表存在四类动作记录。
	for _, action := range []string{"theme.version.published", "theme.previewed", "theme.activated", "theme.rolled_back"} {
		if cnt := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = $2`, tenantID, action); cnt < 1 {
			t.Fatalf("missing audit action %s for tenant %s", action, tenantID)
		}
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'theme.version.published' AND after_summary->>'theme_key' = $2`, tenantID, key); cnt < 1 {
		t.Fatalf("published audit missing theme_key after summary")
	}

	// 并发：当前 active=v1、previous=v2；两个 goroutine 同时 activate v2 与 v3。
	activatedBefore := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'theme.activated'`, tenantID)
	type activateOutcome struct {
		status int
		body   []byte
		err    error
	}
	outcomes := make([]activateOutcome, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	versions := []string{"1.1.0", "2.0.0"}
	for i, ver := range versions {
		wg.Add(1)
		go func(idx int, version string) {
			defer wg.Done()
			hexColor := map[string]string{"1.1.0": "#000110", "2.0.0": "#000200"}[version]
			payload, _ := json.Marshal(map[string]any{"version": version, "settings_data": map[string]any{"color": hexColor}})
			req, err := http.NewRequest(http.MethodPost, ts.URL+"/api/admin/v1/themes/"+themeID+"/activate", bytes.NewReader(payload))
			if err != nil {
				outcomes[idx].err = err
				return
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json")
			req.Header.Set("Idempotency-Key", idemKey())
			req.Header.Set("Authorization", hdr["Authorization"])
			<-start
			resp, err := env.client.Do(req)
			if err != nil {
				outcomes[idx].err = err
				return
			}
			defer resp.Body.Close()
			raw, _ := io.ReadAll(resp.Body)
			outcomes[idx].status = resp.StatusCode
			outcomes[idx].body = raw
		}(i, ver)
	}
	close(start)
	wg.Wait()
	for i, out := range outcomes {
		if out.err != nil {
			t.Fatalf("concurrent activate %s request error: %v", versions[i], out.err)
		}
		if out.status != 200 {
			t.Fatalf("concurrent activate %s status=%d body=%s", versions[i], out.status, out.body)
		}
	}
	finalState := themeStateOn(t, ts, hdr)
	finalActive := themeSlot(t, finalState, "active")
	finalPrevious := themeSlot(t, finalState, "previous")
	if finalActive == nil || finalPrevious == nil {
		t.Fatalf("concurrent activate lost pointer slot: %v", finalState)
	}
	gotPair := []string{s(finalActive["version"]), s(finalPrevious["version"])}
	sort.Strings(gotPair)
	wantPair := []string{"1.1.0", "2.0.0"}
	if strings.Join(gotPair, ",") != strings.Join(wantPair, ",") {
		t.Fatalf("concurrent activate final pair = %v, want %v", gotPair, wantPair)
	}
	if s(finalActive["theme_key"]) != key || s(finalPrevious["theme_key"]) != key ||
		s(finalActive["version_id"]) == s(finalPrevious["version_id"]) || s(finalActive["checksum"]) == "" || s(finalPrevious["checksum"]) == "" {
		t.Fatalf("concurrent activate pointers inconsistent: active=%v previous=%v", finalActive, finalPrevious)
	}
	// 两次并发 activate 均串行执行并各写一条审计。
	activatedAfter := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'theme.activated'`, tenantID)
	if activatedAfter != activatedBefore+2 {
		t.Fatalf("concurrent activate audit count = %d, want %d (+2)", activatedAfter, activatedBefore+2)
	}
	// 并发后指针行仍成对（active/previous 各一行，无丢失）。
	if cnt := sqlInt(t, `SELECT count(*) FROM theme.theme_pointers WHERE tenant_id = $1::uuid AND slot IN ('active','previous')`, tenantID); cnt != 2 {
		t.Fatalf("pointer rows active+previous = %d, want 2", cnt)
	}
}
