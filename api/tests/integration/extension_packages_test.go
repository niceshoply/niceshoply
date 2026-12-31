//go:build integration

// spec: UC-EXT-030, UC-EXT-031, UC-EXT-032, UC-EXT-033, UC-EXT-034, UC-EXT-035, UC-EXT-036, UC-EXT-037, UC-EXT-038
package integration

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"niceshoply/api/internal/extension/domain"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/config"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
	"niceshoply/api/internal/server"
)

func pkgServer(t *testing.T, mutate func(*config.Config)) (*httptest.Server, *server.Server) {
	t.Helper()
	cfg := env.cfg
	cfg.RedisURL = "off"
	cfg.ExtensionRegistryDir = ""
	cfg.ExtensionSourceRoots = nil
	cfg.ExtensionAllowUnsigned = false
	if mutate != nil {
		mutate(&cfg)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := server.New(env.db, cfg, logger)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, srv
}

func pkgAPI(t *testing.T, ts *httptest.Server, method, path string, body any, headers map[string]string) (int, map[string]any) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, ts.URL+path, rd)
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

func pkgRaw(t *testing.T, ts *httptest.Server, method, path string, body []byte, contentType string, headers map[string]string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(method, ts.URL+path, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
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

func pkgUpload(t *testing.T, ts *httptest.Server, fields map[string]string, fileName string, fileData []byte, headers map[string]string) (int, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if err := mw.WriteField(k, fields[k]); err != nil {
			t.Fatalf("write multipart field: %v", err)
		}
	}
	fw, err := mw.CreateFormFile("file", fileName)
	if err != nil {
		t.Fatalf("create multipart file: %v", err)
	}
	if _, err := fw.Write(fileData); err != nil {
		t.Fatalf("write multipart file: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	return pkgRaw(t, ts, http.MethodPost, "/api/admin/v1/extension-packages/upload", buf.Bytes(), mw.FormDataContentType(), headers)
}

type pkgSigner struct {
	pub     ed25519.PublicKey
	priv    ed25519.PrivateKey
	pemText string
}

func pkgNewSigner(t *testing.T) pkgSigner {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 key: %v", err)
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatalf("marshal public key: %v", err)
	}
	return pkgSigner{
		pub: pub, priv: priv,
		pemText: string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})),
	}
}

func (sg pkgSigner) signJSON(t *testing.T, zipBytes []byte, artifact string) string {
	t.Helper()
	sig := domain.PackageSignature{
		Algorithm: "Ed25519",
		Artifact:  artifact,
		Checksum:  domain.PackageChecksum(zipBytes),
		Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(sg.priv, zipBytes)),
	}
	b, err := json.Marshal(sig)
	if err != nil {
		t.Fatalf("marshal signature: %v", err)
	}
	return string(b)
}

func pkgWriteFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
}

func pkgSidecarManifest(pluginID, version string, caps ...string) map[string]any {
	capsAny := make([]any, len(caps))
	for i, c := range caps {
		capsAny[i] = c
	}
	return map[string]any{
		"schemaVersion": "1",
		"id":            pluginID,
		"name":          "W14 Sidecar",
		"description":   "W14 package test sidecar extension",
		"vendor":        "W14",
		"version":       version,
		"license":       "MIT",
		"compatibility": map[string]any{"niceshoply": ">=1.0.0 <2.0.0", "pluginApi": "1"},
		"runtime":       map[string]any{"type": "sidecar", "entry": "registry.example.test/w14-sidecar:" + version, "healthcheck": "/healthz"},
		"capabilities":  capsAny,
	}
}

func pkgRemoteManifest(pluginID, version string) map[string]any {
	m := extBaseManifest(pluginID, "retain")
	m["version"] = version
	return m
}

func pkgManifestJSON(t *testing.T, manifest map[string]any) string {
	t.Helper()
	b, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	return string(b)
}

func pkgBuildZip(t *testing.T, dir string, manifest map[string]any, extra map[string]string) ([]byte, string) {
	t.Helper()
	files := map[string]string{"plugin.json": pkgManifestJSON(t, manifest)}
	for k, v := range extra {
		files[k] = v
	}
	pkgWriteFiles(t, dir, files)
	zipBytes, err := domain.PackDirectory(dir)
	if err != nil {
		t.Fatalf("pack dir %s: %v", dir, err)
	}
	return zipBytes, domain.PackageChecksum(zipBytes)
}

func pkgBuildSidecarZip(t *testing.T, dir, pluginID, version string, caps ...string) ([]byte, string) {
	t.Helper()
	return pkgBuildZip(t, dir, pkgSidecarManifest(pluginID, version, caps...), map[string]string{"src/index.js": "export default {};\n"})
}

func pkgWriteZip(t *testing.T, dir, name string, zipBytes []byte) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, zipBytes, 0o644); err != nil {
		t.Fatalf("write zip %s: %v", p, err)
	}
	return p
}

func pkgUniqueKeyName() string {
	return "w14-key-" + strings.ReplaceAll(ids.New(), "-", "")[:12]
}

// pkgPluginID 使用完整 UUIDv7 随机部分，避免同一毫秒内多次调用 extPluginID 前缀碰撞。
func pkgPluginID() string {
	return "com.w14.p" + strings.ReplaceAll(ids.New(), "-", "")
}

func pkgRegisterKey(t *testing.T, ts *httptest.Server, hdr map[string]string, name string, signer pkgSigner) map[string]any {
	t.Helper()
	st, body := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-publisher-keys", map[string]any{
		"name": name, "public_key_pem": signer.pemText,
	}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, body, "register publisher key")
	return body
}

func pkgWantStrings(t *testing.T, v any, want ...string) {
	t.Helper()
	got := make([]string, 0, len(list(v)))
	for _, it := range list(v) {
		got = append(got, s(it))
	}
	sort.Strings(got)
	exp := append([]string(nil), want...)
	sort.Strings(exp)
	if strings.Join(got, ",") != strings.Join(exp, ",") {
		t.Fatalf("strings mismatch: got %v want %v", got, exp)
	}
}

func pkgLoginLimited(t *testing.T, perms []string, rolePrefix string) map[string]string {
	t.Helper()
	// UUIDv7 前段是毫秒时间戳前缀，截前 10 位会在同一时间桶内碰撞；改用尾部随机段保证邮箱/角色名唯一。
	u := strings.ReplaceAll(ids.New(), "-", "")
	email := "w14-" + u[len(u)-12:] + "@admin.example.test"
	createLimitedAdmin(t, email, "limited-pass-123", rolePrefix+"_"+u[len(u)-8:], perms)
	st, login := api(t, http.MethodPost, "/api/admin/v1/auth/login", map[string]any{"email": email, "password": "limited-pass-123"}, nil)
	wantStatus(t, st, 200, login, "limited admin login")
	return bearer(s(login["access_token"]))
}

// UC-EXT-031：ZIP 包安装与签名校验：先注册 Ed25519 发布者公钥，再安装已签名 sidecar ZIP；
// 版本历史 active/verified、DB installation 更新、重复安装 409。
func TestExtensionPackageZipInstallAndSignature(t *testing.T) {
	adminHdr := adminAuth(t)
	root := t.TempDir()
	ts, _ := pkgServer(t, func(cfg *config.Config) {
		cfg.ExtensionSourceRoots = []string{root}
	})
	signer := pkgNewSigner(t)
	key := pkgRegisterKey(t, ts, adminHdr, pkgUniqueKeyName(), signer)
	keyID := s(key["id"])

	pluginID := pkgPluginID()
	zipBytes, checksum := pkgBuildSidecarZip(t, filepath.Join(root, "pkg"), pluginID, "1.0.0", "storage:kv")
	sig := signer.signJSON(t, zipBytes, pluginID+"-1.0.0.zip")
	zipPath := pkgWriteZip(t, root, pluginID+"-1.0.0.zip", zipBytes)

	st, res := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "zip_file", "path": zipPath, "signature": sig,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, res, "install signed sidecar zip")
	inst := m(res["installation"])
	instID := s(inst["id"])
	if s(inst["plugin_id"]) != pluginID || s(inst["version"]) != "1.0.0" || s(inst["runtime_type"]) != "sidecar" || s(inst["status"]) != "installed" {
		t.Fatalf("unexpected installation: %v", inst)
	}
	if s(inst["source"]) != "package:zip_file" {
		t.Fatalf("unexpected source: %v", inst)
	}
	pkgWantStrings(t, inst["capabilities"], "storage:kv")
	pkgWantStrings(t, inst["granted_capabilities"], "storage:kv")
	if s(res["version"]) != "1.0.0" || s(res["checksum"]) != checksum || s(res["signature_status"]) != "verified" || s(res["signature_key_id"]) != keyID {
		t.Fatalf("unexpected package result: %v (want checksum %s key %s)", res, checksum, keyID)
	}

	if cnt := sqlInt(t, `SELECT count(*) FROM extension.installations WHERE tenant_id = $1::uuid AND id = $2::uuid AND version = '1.0.0' AND manifest->>'id' = $3 AND manifest->'runtime'->>'type' = 'sidecar'`, tid(), instID, pluginID); cnt != 1 {
		t.Fatalf("installation DB row not updated")
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.installation_versions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND version = '1.0.0' AND status = 'active' AND signature_status = 'verified' AND checksum = $3 AND source_type = 'zip_file' AND signature_key_id = $4::uuid`, tid(), instID, checksum, keyID); cnt != 1 {
		t.Fatalf("active verified version row missing")
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'extension.package.installed' AND resource_id = $2`, tid(), instID); cnt < 1 {
		t.Fatalf("expected extension.package.installed audit row")
	}

	st, vers := pkgAPI(t, ts, http.MethodGet, "/api/admin/v1/extensions/"+instID+"/versions", nil, adminHdr)
	wantStatus(t, st, 200, vers, "list versions after install")
	items := list(vers["items"])
	if len(items) != 1 {
		t.Fatalf("expected 1 version row, got %v", vers)
	}
	v0 := m(items[0])
	if s(v0["version"]) != "1.0.0" || s(v0["status"]) != "active" || s(v0["signature_status"]) != "verified" ||
		s(v0["checksum"]) != checksum || s(v0["source_type"]) != "zip_file" || s(v0["signature_key_id"]) != keyID ||
		s(v0["runtime_type"]) != "sidecar" || s(v0["plugin_id"]) != pluginID || s(v0["installation_id"]) != instID {
		t.Fatalf("unexpected version row: %v", v0)
	}

	// 重复安装同版本（新幂等键）→ 409 CONFLICT_DUPLICATE。
	st, dup := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "zip_file", "path": zipPath, "signature": sig,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 409, dup, "duplicate package install")
	wantErrCode(t, dup, "CONFLICT_DUPLICATE")
}

// UC-032：签名策略矩阵与负例：未签名 sidecar 拒绝、篡改/未注册/已撤销公钥拒绝、
// allow_unsigned 服务端关闭拒绝、开启后 unsigned 安装并写审计；remote 无签名 not_required、带坏签名拒绝。
func TestExtensionPackageSignaturePolicy(t *testing.T) {
	adminHdr := adminAuth(t)
	root := t.TempDir()
	ts, _ := pkgServer(t, func(cfg *config.Config) {
		cfg.ExtensionSourceRoots = []string{root}
	})
	tsAllow, _ := pkgServer(t, func(cfg *config.Config) {
		cfg.ExtensionSourceRoots = []string{root}
		cfg.ExtensionAllowUnsigned = true
	})
	signer := pkgNewSigner(t)
	pkgRegisterKey(t, ts, adminHdr, pkgUniqueKeyName(), signer)

	// 未签名 sidecar → 422 EXT_SIGNATURE_REQUIRED，不落库。
	pidUnsigned := pkgPluginID()
	unsignedZip, unsignedChecksum := pkgBuildSidecarZip(t, filepath.Join(root, "unsigned"), pidUnsigned, "1.0.0", "storage:kv")
	unsignedPath := pkgWriteZip(t, root, pidUnsigned+".zip", unsignedZip)
	st, noSig := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "zip_file", "path": unsignedPath,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 422, noSig, "unsigned sidecar rejected")
	wantErrCode(t, noSig, "EXT_SIGNATURE_REQUIRED")
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.installations WHERE tenant_id = $1::uuid AND plugin_id = $2`, tid(), pidUnsigned); cnt != 0 {
		t.Fatalf("rejected package must not create installation")
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.installation_versions WHERE tenant_id = $1::uuid AND plugin_id = $2`, tid(), pidUnsigned); cnt != 0 {
		t.Fatalf("rejected package must not create version row")
	}

	// 服务端未开启 allow_unsigned 时请求 allow_unsigned → 400 EXT_UNSIGNED_NOT_ALLOWED。
	st, notAllowed := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "zip_file", "path": unsignedPath, "allow_unsigned": true,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, notAllowed, "allow_unsigned disabled on server")
	wantErrCode(t, notAllowed, "EXT_UNSIGNED_NOT_ALLOWED")
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.installations WHERE tenant_id = $1::uuid AND plugin_id = $2`, tid(), pidUnsigned); cnt != 0 {
		t.Fatalf("allow_unsigned rejection must not create installation")
	}

	// 篡改 ZIP 内容（重新生成有效但内容不同的 ZIP，保持原签名）：签名校验失败 422 EXT_SIGNATURE_INVALID。
	pidTamper := pkgPluginID()
	tamperDir := filepath.Join(root, "tamper")
	zipTamper, _ := pkgBuildSidecarZip(t, tamperDir, pidTamper, "1.0.0", "storage:kv")
	sigTamper := signer.signJSON(t, zipTamper, pidTamper+"-1.0.0.zip")
	if err := os.WriteFile(filepath.Join(tamperDir, "src", "index.js"), []byte("export default {tampered:true};\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tampered, err := domain.PackDirectory(tamperDir)
	if err != nil {
		t.Fatalf("repack tampered dir: %v", err)
	}
	tamperPath := pkgWriteZip(t, root, pidTamper+".zip", tampered)
	st, tamperRes := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "zip_file", "path": tamperPath, "signature": sigTamper,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 422, tamperRes, "tampered zip rejected")
	wantErrCode(t, tamperRes, "EXT_SIGNATURE_INVALID")
	// 即使 allow_unsigned=true，提供的无效签名也必须验证通过（不跳过验签）。
	st, tamperAllow := pkgAPI(t, tsAllow, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "zip_file", "path": tamperPath, "signature": sigTamper, "allow_unsigned": true,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 422, tamperAllow, "invalid signature rejected even with allow_unsigned")
	wantErrCode(t, tamperAllow, "EXT_SIGNATURE_INVALID")

	// 未注册公钥签名 → 422 EXT_SIGNATURE_INVALID。
	unregistered := pkgNewSigner(t)
	pidUnreg := pkgPluginID()
	unregZip, _ := pkgBuildSidecarZip(t, filepath.Join(root, "unreg"), pidUnreg, "1.0.0", "storage:kv")
	unregSig := unregistered.signJSON(t, unregZip, pidUnreg+"-1.0.0.zip")
	unregPath := pkgWriteZip(t, root, pidUnreg+".zip", unregZip)
	st, unregRes := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "zip_file", "path": unregPath, "signature": unregSig,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 422, unregRes, "unregistered key signature rejected")
	wantErrCode(t, unregRes, "EXT_SIGNATURE_INVALID")

	// 已撤销公钥不再通过验签。
	revokedSigner := pkgNewSigner(t)
	revokedKey := pkgRegisterKey(t, ts, adminHdr, pkgUniqueKeyName(), revokedSigner)
	pidRevoked := pkgPluginID()
	revokedZip, _ := pkgBuildSidecarZip(t, filepath.Join(root, "revoked"), pidRevoked, "1.0.0", "storage:kv")
	revokedSig := revokedSigner.signJSON(t, revokedZip, pidRevoked+"-1.0.0.zip")
	revokedPath := pkgWriteZip(t, root, pidRevoked+".zip", revokedZip)
	st, revoke := pkgAPI(t, ts, http.MethodDelete, "/api/admin/v1/extension-publisher-keys/"+s(revokedKey["id"]), nil, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, revoke, "revoke publisher key")
	if s(revoke["status"]) != "revoked" {
		t.Fatalf("expected revoked key status, got %v", revoke)
	}
	st, revokedRes := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "zip_file", "path": revokedPath, "signature": revokedSig,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 422, revokedRes, "revoked key signature rejected")
	wantErrCode(t, revokedRes, "EXT_SIGNATURE_INVALID")

	// 服务端开启 EXTENSION_ALLOW_UNSIGNED=true + allow_unsigned=true → 201 unsigned + 审计。
	st, unsignedRes := pkgAPI(t, tsAllow, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "zip_file", "path": unsignedPath, "allow_unsigned": true,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, unsignedRes, "allow_unsigned sidecar install")
	unsignedInst := m(unsignedRes["installation"])
	unsignedInstID := s(unsignedInst["id"])
	if s(unsignedRes["signature_status"]) != "unsigned" || s(unsignedRes["checksum"]) != unsignedChecksum || unsignedRes["signature_key_id"] != nil {
		t.Fatalf("unexpected unsigned result: %v", unsignedRes)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.installation_versions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND signature_status = 'unsigned' AND status = 'active' AND checksum = $3`, tid(), unsignedInstID, unsignedChecksum); cnt != 1 {
		t.Fatalf("unsigned version row missing")
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'extension.package.unsigned_installed' AND resource_id = $2 AND (after_summary->>'risk') IS NOT NULL`, tid(), unsignedInstID); cnt < 1 {
		t.Fatalf("expected extension.package.unsigned_installed audit row with risk")
	}

	// remote 包无签名 → not_required。
	pidRemote := pkgPluginID()
	remoteZip, remoteChecksum := pkgBuildZip(t, filepath.Join(root, "remote"), pkgRemoteManifest(pidRemote, "1.2.3"), map[string]string{"app.js": "console.log('ok');\n"})
	remotePath := pkgWriteZip(t, root, pidRemote+".zip", remoteZip)
	st, remoteRes := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "zip_file", "path": remotePath,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, remoteRes, "remote package without signature")
	if s(remoteRes["signature_status"]) != "not_required" || s(remoteRes["checksum"]) != remoteChecksum || remoteRes["signature_key_id"] != nil {
		t.Fatalf("unexpected remote result: %v", remoteRes)
	}
	remoteInstID := s(m(remoteRes["installation"])["id"])
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.installation_versions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND signature_status = 'not_required' AND status = 'active'`, tid(), remoteInstID); cnt != 1 {
		t.Fatalf("remote not_required version row missing")
	}

	// remote 包若提供无效签名 → 拒绝。
	pidRemoteBad := pkgPluginID()
	badZip, _ := pkgBuildZip(t, filepath.Join(root, "remote-bad"), pkgRemoteManifest(pidRemoteBad, "1.2.3"), map[string]string{"app.js": "x"})
	badPath := pkgWriteZip(t, root, pidRemoteBad+".zip", badZip)
	st, remoteBad := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "zip_file", "path": badPath, "signature": `{"algorithm":"Ed25519","artifact":"x.zip","checksum":"sha256:0000","signature":"AAAA"}`,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 422, remoteBad, "remote package with invalid signature rejected")
	wantErrCode(t, remoteBad, "EXT_SIGNATURE_INVALID")
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.installations WHERE tenant_id = $1::uuid AND plugin_id = $2`, tid(), pidRemoteBad); cnt != 0 {
		t.Fatalf("remote bad signature must not create installation")
	}
}

// UC-034：local_dir 确定性打包安装、Registry 本地索引安装（最新版本/校验/缺失）、上传端点与允许根安全校验。
func TestExtensionPackageLocalRegistryUploadSources(t *testing.T) {
	adminHdr := adminAuth(t)
	root := t.TempDir()
	registryDir := t.TempDir()
	ts, _ := pkgServer(t, func(cfg *config.Config) {
		cfg.ExtensionSourceRoots = []string{root}
		cfg.ExtensionRegistryDir = registryDir
	})
	tsNoRegistry, _ := pkgServer(t, func(cfg *config.Config) {
		cfg.ExtensionSourceRoots = []string{root}
	})
	signer := pkgNewSigner(t)
	pkgRegisterKey(t, ts, adminHdr, pkgUniqueKeyName(), signer)

	// local_dir + 针对确定性 ZIP 的签名 → 201 verified。
	pidLocal := pkgPluginID()
	localDir := filepath.Join(root, "local-"+strings.ReplaceAll(ids.New(), "-", "")[:8])
	localZip, localChecksum := pkgBuildSidecarZip(t, localDir, pidLocal, "1.0.0", "storage:kv")
	localSig := signer.signJSON(t, localZip, pidLocal+"-1.0.0.zip")
	st, localRes := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "local_dir", "path": localDir, "signature": localSig,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, localRes, "install signed local_dir")
	if s(localRes["signature_status"]) != "verified" || s(localRes["checksum"]) != localChecksum {
		t.Fatalf("unexpected local_dir result: %v", localRes)
	}
	localInstID := s(m(localRes["installation"])["id"])
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.installation_versions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND source_type = 'local_dir' AND status = 'active' AND checksum = $3`, tid(), localInstID, localChecksum); cnt != 1 {
		t.Fatalf("local_dir version row missing")
	}

	// 未签名 sidecar local_dir → 拒绝。
	pidLocalUnsigned := pkgPluginID()
	localUnsignedDir := filepath.Join(root, "local-unsigned-"+strings.ReplaceAll(ids.New(), "-", "")[:8])
	pkgBuildSidecarZip(t, localUnsignedDir, pidLocalUnsigned, "1.0.0", "storage:kv")
	st, localNoSig := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "local_dir", "path": localUnsignedDir,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 422, localNoSig, "unsigned local_dir sidecar rejected")
	wantErrCode(t, localNoSig, "EXT_SIGNATURE_REQUIRED")

	// 允许根外路径 / 路径遍历 / 同前缀兄弟目录绕过 → 400 EXT_PACKAGE_SOURCE_INVALID。
	outsideDir := t.TempDir()
	outsideSig := signer.signJSON(t, localZip, pidLocal+"-1.0.0.zip")
	st, outsideRes := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "local_dir", "path": outsideDir, "signature": outsideSig,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, outsideRes, "local_dir outside roots rejected")
	wantErrCode(t, outsideRes, "EXT_PACKAGE_SOURCE_INVALID")
	for _, p := range []string{
		filepath.Join(root, "..", filepath.Base(outsideDir)),
		root + "-evil",
	} {
		st, bad := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
			"source_type": "local_dir", "path": p, "signature": outsideSig,
		}, with(adminHdr, "Idempotency-Key", idemKey()))
		wantStatus(t, st, 400, bad, "path escape rejected: "+p)
		wantErrCode(t, bad, "EXT_PACKAGE_SOURCE_INVALID")
	}
	zipOutside := pkgWriteZip(t, outsideDir, "outside.zip", localZip)
	st, badZipPath := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "zip_file", "path": zipOutside, "signature": outsideSig,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, badZipPath, "zip_file outside roots rejected")
	wantErrCode(t, badZipPath, "EXT_PACKAGE_SOURCE_INVALID")

	// Registry：准备两个版本（1.0.0 与 1.1.0）的插件制品/元数据/签名与 index.json。
	pidReg := pkgPluginID()
	var releases []map[string]any
	for _, ver := range []string{"1.0.0", "1.1.0"} {
		z, cs := pkgBuildSidecarZip(t, filepath.Join(root, "reg-"+pidReg+"-"+ver), pidReg, ver, "storage:kv")
		artifact := pidReg + "-" + ver + ".zip"
		if err := os.WriteFile(filepath.Join(registryDir, artifact), z, 0o644); err != nil {
			t.Fatal(err)
		}
		meta := map[string]any{"id": pidReg, "version": ver, "runtime": "sidecar", "artifact": artifact, "checksum": cs}
		metaBytes, _ := json.Marshal(meta)
		if err := os.WriteFile(filepath.Join(registryDir, strings.TrimSuffix(artifact, ".zip")+".manifest.json"), metaBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(registryDir, artifact+".sig"), []byte(signer.signJSON(t, z, artifact)), 0o644); err != nil {
			t.Fatal(err)
		}
		releases = append(releases, map[string]any{"id": pidReg, "version": ver, "runtime": "sidecar", "artifact": artifact, "checksum": cs})
	}
	pidRegBad := pkgPluginID()
	badRegZip, _ := pkgBuildSidecarZip(t, filepath.Join(root, "regbad"), pidRegBad, "1.0.0", "storage:kv")
	badRegArtifact := pidRegBad + "-1.0.0.zip"
	if err := os.WriteFile(filepath.Join(registryDir, badRegArtifact), badRegZip, 0o644); err != nil {
		t.Fatal(err)
	}
	badMeta := map[string]any{"id": pidRegBad, "version": "1.0.0", "runtime": "sidecar", "artifact": badRegArtifact, "checksum": domain.PackageChecksum(badRegZip)}
	badMetaBytes, _ := json.Marshal(badMeta)
	if err := os.WriteFile(filepath.Join(registryDir, pidRegBad+"-1.0.0.manifest.json"), badMetaBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(registryDir, badRegArtifact+".sig"), []byte(signer.signJSON(t, badRegZip, badRegArtifact)), 0o644); err != nil {
		t.Fatal(err)
	}
	releases = append(releases, map[string]any{"id": pidRegBad, "version": "1.0.0", "runtime": "sidecar", "artifact": badRegArtifact, "checksum": "sha256:" + strings.Repeat("0", 64)})
	indexBytes, _ := json.Marshal(map[string]any{"plugins": releases})
	if err := os.WriteFile(filepath.Join(registryDir, "index.json"), indexBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	st, regRes := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "registry", "id": pidReg,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, regRes, "install latest registry version")
	if s(regRes["version"]) != "1.1.0" || s(regRes["signature_status"]) != "verified" {
		t.Fatalf("registry should pick latest semver 1.1.0: %v", regRes)
	}
	regInstID := s(m(regRes["installation"])["id"])
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.installation_versions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND source_type = 'registry' AND source_ref = $3 AND status = 'active'`, tid(), regInstID, pidReg+"@1.1.0"); cnt != 1 {
		t.Fatalf("registry version row missing or wrong source_ref")
	}
	st, regMissing := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "registry", "id": pkgPluginID(),
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 404, regMissing, "registry unknown plugin")
	wantErrCode(t, regMissing, "EXT_PACKAGE_NOT_FOUND")
	st, regMissingVer := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "registry", "id": pidReg, "version": "9.9.9",
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 404, regMissingVer, "registry unknown version")
	wantErrCode(t, regMissingVer, "EXT_PACKAGE_NOT_FOUND")
	st, regBadSum := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "registry", "id": pidRegBad,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, regBadSum, "registry checksum mismatch")
	wantErrCode(t, regBadSum, "EXT_PACKAGE_CHECKSUM_MISMATCH")
	st, regUnconfigured := pkgAPI(t, tsNoRegistry, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "registry", "id": pidReg,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 503, regUnconfigured, "registry not configured")
	wantErrCode(t, regUnconfigured, "EXT_PACKAGE_SOURCE_UNAVAILABLE")

	// 上传 multipart：带签名 → 201 verified；未签名 sidecar → 422；source_ref=upload:<checksum>。
	pidUpload := pkgPluginID()
	uploadZip, uploadChecksum := pkgBuildSidecarZip(t, filepath.Join(root, "upload"), pidUpload, "1.0.0", "storage:kv")
	uploadSig := signer.signJSON(t, uploadZip, pidUpload+"-1.0.0.zip")
	st, upRes := pkgUpload(t, ts, map[string]string{"signature": uploadSig}, "pkg.zip", uploadZip, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, upRes, "upload signed zip")
	if s(upRes["signature_status"]) != "verified" || s(upRes["checksum"]) != uploadChecksum {
		t.Fatalf("unexpected upload result: %v", upRes)
	}
	upInstID := s(m(upRes["installation"])["id"])
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.installation_versions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND source_type = 'zip_file' AND source_ref = $3 AND status = 'active'`, tid(), upInstID, "upload:"+uploadChecksum); cnt != 1 {
		t.Fatalf("upload version row source_ref mismatch")
	}
	pidUploadUnsigned := pkgPluginID()
	upUnsignedZip, _ := pkgBuildSidecarZip(t, filepath.Join(root, "upload-unsigned"), pidUploadUnsigned, "1.0.0", "storage:kv")
	st, upUnsigned := pkgUpload(t, ts, nil, "pkg.zip", upUnsignedZip, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 422, upUnsigned, "upload unsigned sidecar rejected")
	wantErrCode(t, upUnsigned, "EXT_SIGNATURE_REQUIRED")
}

func pkgGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=W14", "GIT_AUTHOR_EMAIL=w14@example.test",
		"GIT_COMMITTER_NAME=W14", "GIT_COMMITTER_EMAIL=w14@example.test",
		"GIT_TERMINAL_PROMPT=0",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// UC-035：Git 来源安装：本地仓库分支（ref）、tag、subdir 生效；非允许根本地路径/file:// 拒绝；subdir 遍历拒绝。
func TestExtensionPackageGitSource(t *testing.T) {
	adminHdr := adminAuth(t)
	root := t.TempDir()
	ts, _ := pkgServer(t, func(cfg *config.Config) {
		cfg.ExtensionSourceRoots = []string{root}
	})
	repoDir := filepath.Join(root, "repo")
	pidMain := pkgPluginID()
	pidSub := pkgPluginID()
	pkgWriteFiles(t, repoDir, map[string]string{
		"plugin.json":              pkgManifestJSON(t, pkgRemoteManifest(pidMain, "1.0.0")),
		"packages/sub/plugin.json": pkgManifestJSON(t, pkgRemoteManifest(pidSub, "2.0.0")),
		"app.js":                   "export default 1;\n",
	})
	pkgGit(t, repoDir, "init")
	pkgGit(t, repoDir, "checkout", "-b", "main")
	pkgGit(t, repoDir, "add", "-A")
	pkgGit(t, repoDir, "commit", "-m", "initial")
	pkgGit(t, repoDir, "tag", "v1.0.0")
	pkgGit(t, repoDir, "checkout", "-b", "release")
	if err := os.WriteFile(filepath.Join(repoDir, "plugin.json"), []byte(pkgManifestJSON(t, pkgRemoteManifest(pidMain, "1.1.0"))), 0o644); err != nil {
		t.Fatal(err)
	}
	pkgGit(t, repoDir, "add", "plugin.json")
	pkgGit(t, repoDir, "commit", "-m", "release 1.1.0")

	// 本地绝对路径 + 分支 ref release → 1.1.0。
	st, res := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "git", "url": repoDir, "ref": "release",
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, res, "git install local path branch")
	if s(res["version"]) != "1.1.0" || s(res["signature_status"]) != "not_required" || !strings.HasPrefix(s(res["checksum"]), "sha256:") {
		t.Fatalf("unexpected git branch result: %v", res)
	}
	instID := s(m(res["installation"])["id"])
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.installation_versions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND source_type = 'git' AND status = 'active'`, tid(), instID); cnt != 1 {
		t.Fatalf("git version row missing")
	}

	// file:// URL + tag ref v1.0.0 + subdir packages/sub → 2.0.0。
	fileURL := (&url.URL{Scheme: "file", Path: filepath.ToSlash(repoDir)}).String()
	st, subRes := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "git", "url": fileURL, "ref": "v1.0.0", "subdir": "packages/sub",
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, subRes, "git install file url tag subdir")
	if s(subRes["version"]) != "2.0.0" || s(subRes["signature_status"]) != "not_required" {
		t.Fatalf("unexpected git subdir result: %v", subRes)
	}

	// 非允许根的本地路径与 file:// 均拒绝 400 EXT_PACKAGE_SOURCE_INVALID。
	outside := t.TempDir()
	_ = os.WriteFile(filepath.Join(outside, "plugin.json"), []byte(pkgManifestJSON(t, pkgRemoteManifest(pkgPluginID(), "1.0.0"))), 0o644)
	st, outPath := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "git", "url": outside, "ref": "main",
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, outPath, "git local path outside roots rejected")
	wantErrCode(t, outPath, "EXT_PACKAGE_SOURCE_INVALID")
	outsideURL := (&url.URL{Scheme: "file", Path: filepath.ToSlash(outside)}).String()
	st, outURL := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "git", "url": outsideURL,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, outURL, "git file url outside roots rejected")
	wantErrCode(t, outURL, "EXT_PACKAGE_SOURCE_INVALID")

	// subdir 遍历请求校验失败；不存在的 ref git clone 失败 → 503。
	st, badSub := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "git", "url": repoDir, "subdir": "../escape",
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, badSub, "git subdir traversal rejected")
	wantErrCode(t, badSub, "VALIDATION_FAILED")
	st, badRef := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "git", "url": repoDir, "ref": "no-such-branch",
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 503, badRef, "git missing ref unavailable")
	wantErrCode(t, badRef, "EXT_PACKAGE_SOURCE_UNAVAILABLE")
}

func pkgInstallSignedSidecar(t *testing.T, ts *httptest.Server, hdr map[string]string, root, pluginID, version string, signer pkgSigner, caps ...string) (string, string, string) {
	t.Helper()
	zipBytes, checksum := pkgBuildSidecarZip(t, filepath.Join(root, pluginID+"-"+version), pluginID, version, caps...)
	sig := signer.signJSON(t, zipBytes, pluginID+"-"+version+".zip")
	zipPath := pkgWriteZip(t, root, pluginID+"-"+version+".zip", zipBytes)
	st, res := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "zip_file", "path": zipPath, "signature": sig,
	}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, res, "install sidecar "+pluginID+"@"+version)
	if s(res["checksum"]) != checksum || s(res["signature_status"]) != "verified" {
		t.Fatalf("unexpected install result: %v", res)
	}
	return s(m(res["installation"])["id"]), zipPath, sig
}

// UC-036：升级：同能力升级保持状态但撤销全部旧令牌、新授权可用、版本历史 active/previous；
// 能力扩大未显式授权降为 installed + granted 交集；显式 granted 保持状态并生效；非法 granted/降级/跨插件拒绝。
func TestExtensionPackageUpgradeAndGrantedCapabilities(t *testing.T) {
	adminHdr := adminAuth(t)
	root := t.TempDir()
	ts, _ := pkgServer(t, func(cfg *config.Config) {
		cfg.ExtensionSourceRoots = []string{root}
	})
	signer := pkgNewSigner(t)
	pkgRegisterKey(t, ts, adminHdr, pkgUniqueKeyName(), signer)

	// A：v1 → v2 同能力。
	pidA := pkgPluginID()
	instA, pathA1, sigA1 := pkgInstallSignedSidecar(t, ts, adminHdr, root, pidA, "1.0.0", signer, "storage:kv")
	st, en := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extensions/"+instA+"/enable", nil, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, en, "enable v1")
	access1, refresh1 := extTokenFor(t, adminHdr, pidA, "storage:kv")
	st, put := extKVPut(t, access1, "upgrade-key", map[string]any{"value": "before"})
	wantStatus(t, st, 200, put, "kv put before upgrade")
	zipA2, csA2 := pkgBuildSidecarZip(t, filepath.Join(root, "a-v2"), pidA, "2.0.0", "storage:kv")
	sigA2 := signer.signJSON(t, zipA2, pidA+"-2.0.0.zip")
	pathA2 := pkgWriteZip(t, root, pidA+"-2.0.0.zip", zipA2)
	st, upA := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extensions/"+instA+"/upgrade", map[string]any{
		"source_type": "zip_file", "path": pathA2, "signature": sigA2,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, upA, "upgrade v1 to v2 same capabilities")
	upInstA := m(upA["installation"])
	if s(upInstA["status"]) != "enabled" || s(upInstA["version"]) != "2.0.0" {
		t.Fatalf("same-capability upgrade must keep enabled and update version: %v", upInstA)
	}
	pkgWantStrings(t, upInstA["capabilities"], "storage:kv")
	pkgWantStrings(t, upInstA["granted_capabilities"], "storage:kv")
	if s(upA["checksum"]) != csA2 || s(upA["signature_status"]) != "verified" || s(upA["version"]) != "2.0.0" {
		t.Fatalf("unexpected upgrade result: %v", upA)
	}
	st, oldKV := extKVGet(t, access1, "upgrade-key")
	wantStatus(t, st, 401, oldKV, "old access token revoked by upgrade")
	wantErrCode(t, oldKV, "AUTH_UNAUTHENTICATED")
	st, oldRefresh := extTokenRefresh(t, pidA, refresh1)
	wantStatus(t, st, 401, oldRefresh, "old refresh token revoked by upgrade")
	access2, _ := extTokenFor(t, adminHdr, pidA, "storage:kv")
	st, getKV := extKVGet(t, access2, "upgrade-key")
	wantStatus(t, st, 200, getKV, "new token works after upgrade")
	if s(getKV["value"]) != "before" {
		t.Fatalf("data should be retained across upgrade: %v", getKV)
	}
	st, vers := pkgAPI(t, ts, http.MethodGet, "/api/admin/v1/extensions/"+instA+"/versions", nil, adminHdr)
	wantStatus(t, st, 200, vers, "list versions after upgrade")
	if len(list(vers["items"])) != 2 {
		t.Fatalf("expected 2 version rows, got %v", vers)
	}
	statuses := map[string]string{}
	for _, it := range list(vers["items"]) {
		vm := m(it)
		statuses[s(vm["version"])] = s(vm["status"])
	}
	if statuses["2.0.0"] != "active" || statuses["1.0.0"] != "previous" {
		t.Fatalf("unexpected version statuses: %v", statuses)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'extension.upgraded' AND resource_id = $2 AND (after_summary->>'from_version') = '1.0.0' AND (after_summary->>'to_version') = '2.0.0' AND (after_summary->>'checksum') = $3 AND (after_summary->>'signature_status') = 'verified'`, tid(), instA, csA2); cnt < 1 {
		t.Fatalf("expected extension.upgraded audit with versions/checksum/signature")
	}
	// 降级请求 / 同版本重复升级被拒。
	st, down := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extensions/"+instA+"/upgrade", map[string]any{
		"source_type": "zip_file", "path": pathA1, "signature": sigA1,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, down, "downgrade rejected")
	st, dupUp := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extensions/"+instA+"/upgrade", map[string]any{
		"source_type": "zip_file", "path": pathA2, "signature": sigA2,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 409, dupUp, "upgrade same version conflict")
	wantErrCode(t, dupUp, "CONFLICT_DUPLICATE")

	// B：v2 新增 capability 未显式授权 → 状态降 installed，granted=交集，令牌撤销。
	pidB := pkgPluginID()
	instB, _, _ := pkgInstallSignedSidecar(t, ts, adminHdr, root, pidB, "1.0.0", signer, "storage:kv")
	st, enB := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extensions/"+instB+"/enable", nil, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, enB, "enable B v1")
	accessB1, _ := extTokenFor(t, adminHdr, pidB, "storage:kv")
	zipB2, _ := pkgBuildSidecarZip(t, filepath.Join(root, "b-v2"), pidB, "2.0.0", "storage:kv", "storage:records")
	sigB2 := signer.signJSON(t, zipB2, pidB+"-2.0.0.zip")
	pathB2 := pkgWriteZip(t, root, pidB+"-2.0.0.zip", zipB2)
	st, upB := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extensions/"+instB+"/upgrade", map[string]any{
		"source_type": "zip_file", "path": pathB2, "signature": sigB2,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, upB, "upgrade B with expanded capabilities")
	upInstB := m(upB["installation"])
	if s(upInstB["status"]) != "installed" || s(upInstB["version"]) != "2.0.0" {
		t.Fatalf("expanded capabilities without explicit grant must downgrade to installed: %v", upInstB)
	}
	pkgWantStrings(t, upInstB["capabilities"], "storage:kv", "storage:records")
	pkgWantStrings(t, upInstB["granted_capabilities"], "storage:kv")
	st, oldB := extKVGet(t, accessB1, "k")
	wantStatus(t, st, 401, oldB, "expanded upgrade revokes tokens")
	_, challenge := extPKCE()
	st, azNewScope := api(t, http.MethodPost, "/api/ext/v1/oauth/authorize", map[string]any{
		"plugin_id": pidB, "redirect_uri": extTestRedirect, "scope": "storage:records",
		"state": "state-w14-b-new", "code_challenge": challenge, "code_challenge_method": "S256",
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, azNewScope, "new scope not granted after intersection")
	wantErrCode(t, azNewScope, "VALIDATION_FAILED")

	// C：显式 granted_capabilities 包含新 scope → 状态保持 enabled、granted 更新、旧令牌撤销。
	pidC := pkgPluginID()
	instC, _, _ := pkgInstallSignedSidecar(t, ts, adminHdr, root, pidC, "1.0.0", signer, "storage:kv")
	st, enC := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extensions/"+instC+"/enable", nil, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, enC, "enable C v1")
	accessC1, _ := extTokenFor(t, adminHdr, pidC, "storage:kv")
	zipC2, _ := pkgBuildSidecarZip(t, filepath.Join(root, "c-v2"), pidC, "2.0.0", "storage:kv", "storage:records")
	sigC2 := signer.signJSON(t, zipC2, pidC+"-2.0.0.zip")
	pathC2 := pkgWriteZip(t, root, pidC+"-2.0.0.zip", zipC2)
	st, upC := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extensions/"+instC+"/upgrade", map[string]any{
		"source_type": "zip_file", "path": pathC2, "signature": sigC2,
		"granted_capabilities": []string{"storage:kv", "storage:records"},
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, upC, "upgrade C with explicit granted_capabilities")
	upInstC := m(upC["installation"])
	if s(upInstC["status"]) != "enabled" || s(upInstC["version"]) != "2.0.0" {
		t.Fatalf("explicit grant must keep enabled: %v", upInstC)
	}
	pkgWantStrings(t, upInstC["granted_capabilities"], "storage:kv", "storage:records")
	st, oldC := extKVGet(t, accessC1, "k")
	wantStatus(t, st, 401, oldC, "explicit grant upgrade still revokes old tokens")
	accessC2, _ := extTokenFor(t, adminHdr, pidC, "storage:kv storage:records")
	st, putC2 := extKVPut(t, accessC2, "k-c2", map[string]any{"value": 1})
	wantStatus(t, st, 200, putC2, "new token with granted new scope works")
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'extension.upgraded' AND resource_id = $2 AND (after_summary->>'granted_explicit') = 'true' AND (after_summary->>'to_version') = '2.0.0'`, tid(), instC); cnt < 1 {
		t.Fatalf("expected explicit grant audit detail")
	}

	// D：非法 granted（不在 capabilities / 空）与跨插件包 → 400，installation 保持 v1。
	pidD := pkgPluginID()
	instD, _, _ := pkgInstallSignedSidecar(t, ts, adminHdr, root, pidD, "1.0.0", signer, "storage:kv")
	zipD2, _ := pkgBuildSidecarZip(t, filepath.Join(root, "d-v2"), pidD, "2.0.0", "storage:kv", "storage:records")
	sigD2 := signer.signJSON(t, zipD2, pidD+"-2.0.0.zip")
	pathD2 := pkgWriteZip(t, root, pidD+"-2.0.0.zip", zipD2)
	for _, granted := range [][]string{{"orders:read"}, {}} {
		st, badGrant := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extensions/"+instD+"/upgrade", map[string]any{
			"source_type": "zip_file", "path": pathD2, "signature": sigD2, "granted_capabilities": granted,
		}, with(adminHdr, "Idempotency-Key", idemKey()))
		wantStatus(t, st, 400, badGrant, "invalid granted_capabilities rejected")
		wantErrCode(t, badGrant, "VALIDATION_FAILED")
	}
	st, crossPlugin := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extensions/"+instD+"/upgrade", map[string]any{
		"source_type": "zip_file", "path": pathC2, "signature": sigC2,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, crossPlugin, "cross-plugin upgrade rejected")
	wantErrCode(t, crossPlugin, "VALIDATION_FAILED")
	st, gotD := api(t, http.MethodGet, "/api/admin/v1/extensions/"+instD, nil, adminHdr)
	wantStatus(t, st, 200, gotD, "installation D unchanged")
	if s(gotD["version"]) != "1.0.0" {
		t.Fatalf("failed upgrades must leave installation at v1: %v", gotD)
	}
}

// UC-037：回滚：无 previous 409；回滚恢复版本/manifest/能力、active/previous 交替、令牌撤销；
// 权限扩大版本不得静默扩权；失败升级事务原子（installation 与版本历史不变）。
func TestExtensionPackageRollbackAndAtomicity(t *testing.T) {
	adminHdr := adminAuth(t)
	root := t.TempDir()
	ts, _ := pkgServer(t, func(cfg *config.Config) {
		cfg.ExtensionSourceRoots = []string{root}
	})
	signer := pkgNewSigner(t)
	pkgRegisterKey(t, ts, adminHdr, pkgUniqueKeyName(), signer)

	// A：基本回滚 + 连续回滚交替。
	pidA := pkgPluginID()
	instA, _, _ := pkgInstallSignedSidecar(t, ts, adminHdr, root, pidA, "1.0.0", signer, "storage:kv")
	st, noPrev := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extensions/"+instA+"/rollback", nil, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 409, noPrev, "rollback without previous version")
	wantErrCode(t, noPrev, "CONFLICT_NO_PREVIOUS_VERSION")
	st, enA := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extensions/"+instA+"/enable", nil, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, enA, "enable A v1")
	accessA1, _ := extTokenFor(t, adminHdr, pidA, "storage:kv")
	st, putA := extKVPut(t, accessA1, "rollback-key", map[string]any{"value": "keep"})
	wantStatus(t, st, 200, putA, "kv put before upgrade")
	zipA2, _ := pkgBuildSidecarZip(t, filepath.Join(root, "ra-v2"), pidA, "2.0.0", "storage:kv")
	sigA2 := signer.signJSON(t, zipA2, pidA+"-2.0.0.zip")
	pathA2 := pkgWriteZip(t, root, pidA+"-2.0.0.zip", zipA2)
	st, upA := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extensions/"+instA+"/upgrade", map[string]any{
		"source_type": "zip_file", "path": pathA2, "signature": sigA2,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, upA, "upgrade A v2")
	accessA2, _ := extTokenFor(t, adminHdr, pidA, "storage:kv")

	st, rbA := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extensions/"+instA+"/rollback", nil, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, rbA, "rollback A to v1")
	rbInst := m(rbA["installation"])
	if s(rbA["version"]) != "1.0.0" || s(rbInst["version"]) != "1.0.0" || s(rbInst["status"]) != "enabled" {
		t.Fatalf("unexpected rollback result: %v", rbA)
	}
	pkgWantStrings(t, rbInst["capabilities"], "storage:kv")
	pkgWantStrings(t, rbInst["granted_capabilities"], "storage:kv")
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.installations WHERE tenant_id = $1::uuid AND id = $2::uuid AND manifest->>'version' = '1.0.0'`, tid(), instA); cnt != 1 {
		t.Fatalf("installation manifest not restored to v1")
	}
	st, oldA2 := extKVGet(t, accessA2, "rollback-key")
	wantStatus(t, st, 401, oldA2, "token revoked by rollback")
	wantErrCode(t, oldA2, "AUTH_UNAUTHENTICATED")
	accessA3, _ := extTokenFor(t, adminHdr, pidA, "storage:kv")
	st, getA3 := extKVGet(t, accessA3, "rollback-key")
	wantStatus(t, st, 200, getA3, "new token works after rollback")
	st, versA := pkgAPI(t, ts, http.MethodGet, "/api/admin/v1/extensions/"+instA+"/versions", nil, adminHdr)
	wantStatus(t, st, 200, versA, "list versions after rollback")
	statuses := map[string]string{}
	for _, it := range list(versA["items"]) {
		vm := m(it)
		statuses[s(vm["version"])] = s(vm["status"])
	}
	if statuses["1.0.0"] != "active" || statuses["2.0.0"] != "previous" {
		t.Fatalf("unexpected rollback version statuses: %v", statuses)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'extension.rolled_back' AND resource_id = $2 AND (after_summary->>'from_version') = '2.0.0' AND (after_summary->>'to_version') = '1.0.0'`, tid(), instA); cnt < 1 {
		t.Fatalf("expected extension.rolled_back audit")
	}
	// 连续回滚：active/previous 交换，可回到 v2。
	st, rbA2 := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extensions/"+instA+"/rollback", nil, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, rbA2, "second rollback alternates to v2")
	if s(rbA2["version"]) != "2.0.0" {
		t.Fatalf("expected alternating rollback to 2.0.0: %v", rbA2)
	}

	// B：回滚到权限更小版本保持 enabled 且 granted 缩减；再回滚到权限更大版本不得静默扩权。
	pidB := pkgPluginID()
	instB, _, _ := pkgInstallSignedSidecar(t, ts, adminHdr, root, pidB, "1.0.0", signer, "storage:kv")
	st, enB := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extensions/"+instB+"/enable", nil, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, enB, "enable B v1")
	zipB2, _ := pkgBuildSidecarZip(t, filepath.Join(root, "rb-v2"), pidB, "2.0.0", "storage:kv", "storage:records")
	sigB2 := signer.signJSON(t, zipB2, pidB+"-2.0.0.zip")
	pathB2 := pkgWriteZip(t, root, pidB+"-2.0.0.zip", zipB2)
	st, upB := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extensions/"+instB+"/upgrade", map[string]any{
		"source_type": "zip_file", "path": pathB2, "signature": sigB2,
		"granted_capabilities": []string{"storage:kv", "storage:records"},
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, upB, "upgrade B with explicit both")
	accessB2, _ := extTokenFor(t, adminHdr, pidB, "storage:kv storage:records")
	st, rbB := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extensions/"+instB+"/rollback", nil, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, rbB, "rollback B to smaller capability version")
	rbInstB := m(rbB["installation"])
	if s(rbB["version"]) != "1.0.0" || s(rbInstB["status"]) != "enabled" {
		t.Fatalf("rollback to smaller capabilities should keep enabled: %v", rbB)
	}
	pkgWantStrings(t, rbInstB["granted_capabilities"], "storage:kv")
	st, oldB2 := extKVGet(t, accessB2, "k")
	wantStatus(t, st, 401, oldB2, "rollback B revokes tokens")
	st, rbB2 := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extensions/"+instB+"/rollback", nil, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, rbB2, "rollback B back to larger capability version")
	rbInstB2 := m(rbB2["installation"])
	if s(rbB2["version"]) != "2.0.0" || s(rbInstB2["status"]) != "installed" {
		t.Fatalf("rollback to larger capabilities without explicit grant must downgrade to installed: %v", rbB2)
	}
	pkgWantStrings(t, rbInstB2["capabilities"], "storage:kv", "storage:records")
	pkgWantStrings(t, rbInstB2["granted_capabilities"], "storage:kv")

	// C：升级校验失败（坏签名 / 跨插件）原子，installation 与版本历史保持 v1。
	pidC := pkgPluginID()
	instC, _, _ := pkgInstallSignedSidecar(t, ts, adminHdr, root, pidC, "1.0.0", signer, "storage:kv")
	c2Dir := filepath.Join(root, "rc-v2")
	zipC2, _ := pkgBuildSidecarZip(t, c2Dir, pidC, "2.0.0", "storage:kv")
	sigC2 := signer.signJSON(t, zipC2, pidC+"-2.0.0.zip")
	if err := os.WriteFile(filepath.Join(c2Dir, "src", "index.js"), []byte("export default {tampered:true};\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	badC2, err := domain.PackDirectory(c2Dir)
	if err != nil {
		t.Fatalf("repack tampered upgrade dir: %v", err)
	}
	badC2Path := pkgWriteZip(t, root, pidC+"-2.0.0-bad.zip", badC2)
	st, badUp := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extensions/"+instC+"/upgrade", map[string]any{
		"source_type": "zip_file", "path": badC2Path, "signature": sigC2,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 422, badUp, "upgrade bad signature")
	wantErrCode(t, badUp, "EXT_SIGNATURE_INVALID")
	st, crossUp := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extensions/"+instC+"/upgrade", map[string]any{
		"source_type": "zip_file", "path": pathB2, "signature": sigB2,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, crossUp, "upgrade wrong plugin id")
	st, gotC := api(t, http.MethodGet, "/api/admin/v1/extensions/"+instC, nil, adminHdr)
	wantStatus(t, st, 200, gotC, "installation C unchanged after failed upgrades")
	if s(gotC["version"]) != "1.0.0" || s(gotC["status"]) != "installed" {
		t.Fatalf("failed upgrade must leave installation unchanged: %v", gotC)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.installation_versions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid`, tid(), instC); cnt != 1 {
		t.Fatalf("failed upgrade must not add version rows, got %d", cnt)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.installation_versions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND version = '1.0.0' AND status = 'active'`, tid(), instC); cnt != 1 {
		t.Fatalf("failed upgrade must keep v1 active")
	}
}

// UC-038：信任公钥 CRUD/权限拆分/审计/租户隔离；卸载与重装版本历史（卸载保留历史、重装归档旧版本并新建 active）。
func TestExtensionPackagePublisherKeysIsolationAndReinstall(t *testing.T) {
	adminHdr := adminAuth(t)
	root := t.TempDir()
	ts, srv := pkgServer(t, func(cfg *config.Config) {
		cfg.ExtensionSourceRoots = []string{root}
	})

	// 未登录 401。
	st, noAuth := pkgAPI(t, ts, http.MethodGet, "/api/admin/v1/extension-publisher-keys", nil, nil)
	wantStatus(t, st, 401, noAuth, "list keys without auth")
	wantErrCode(t, noAuth, "AUTH_UNAUTHENTICATED")
	st, noAuthCreate := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-publisher-keys", map[string]any{"name": "x", "public_key_pem": "y"}, nil)
	wantStatus(t, st, 401, noAuthCreate, "create key without auth")

	// 无权限 admin 403。
	noPermHdr := pkgLoginLimited(t, []string{"order:read"}, "w14_no_perm")
	signerX := pkgNewSigner(t)
	st, deniedList := pkgAPI(t, ts, http.MethodGet, "/api/admin/v1/extension-publisher-keys", nil, noPermHdr)
	wantStatus(t, st, 403, deniedList, "list keys without permission")
	wantErrCode(t, deniedList, "AUTH_FORBIDDEN")
	st, deniedCreate := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-publisher-keys", map[string]any{
		"name": pkgUniqueKeyName(), "public_key_pem": signerX.pemText,
	}, with(noPermHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 403, deniedCreate, "create key without permission")
	wantErrCode(t, deniedCreate, "AUTH_FORBIDDEN")

	// 权限拆分：仅有 extensions:install 可创建但不可列表；仅有 extensions:manage 可列表但不可创建。
	installerHdr := pkgLoginLimited(t, []string{"extensions:install"}, "w14_installer")
	signerInst := pkgNewSigner(t)
	st, instCreate := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-publisher-keys", map[string]any{
		"name": pkgUniqueKeyName(), "public_key_pem": signerInst.pemText,
	}, with(installerHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, instCreate, "installer creates publisher key")
	st, instList := pkgAPI(t, ts, http.MethodGet, "/api/admin/v1/extension-publisher-keys", nil, installerHdr)
	wantStatus(t, st, 403, instList, "installer cannot list keys")
	wantErrCode(t, instList, "AUTH_FORBIDDEN")
	managerHdr := pkgLoginLimited(t, []string{"extensions:manage"}, "w14_manager")
	st, mgrList := pkgAPI(t, ts, http.MethodGet, "/api/admin/v1/extension-publisher-keys?limit=100", nil, managerHdr)
	wantStatus(t, st, 200, mgrList, "manager lists keys")
	st, mgrCreate := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-publisher-keys", map[string]any{
		"name": pkgUniqueKeyName(), "public_key_pem": pkgNewSigner(t).pemText,
	}, with(managerHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 403, mgrCreate, "manager cannot create key")
	wantErrCode(t, mgrCreate, "AUTH_FORBIDDEN")

	// CRUD：创建、重名 409、重复指纹 409、非法 PEM 400、列表、撤销幂等与审计。
	signerA := pkgNewSigner(t)
	nameA := pkgUniqueKeyName()
	keyA := pkgRegisterKey(t, ts, adminHdr, nameA, signerA)
	keyAID := s(keyA["id"])
	if s(keyA["algorithm"]) != "Ed25519" || s(keyA["status"]) != "active" || len(s(keyA["fingerprint"])) != 64 || s(keyA["public_key_pem"]) == "" {
		t.Fatalf("unexpected publisher key: %v", keyA)
	}
	st, dupName := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-publisher-keys", map[string]any{
		"name": nameA, "public_key_pem": pkgNewSigner(t).pemText,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 409, dupName, "duplicate key name")
	wantErrCode(t, dupName, "CONFLICT_DUPLICATE")
	st, dupFP := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-publisher-keys", map[string]any{
		"name": pkgUniqueKeyName(), "public_key_pem": signerA.pemText,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 409, dupFP, "duplicate key fingerprint")
	wantErrCode(t, dupFP, "CONFLICT_DUPLICATE")
	st, badPEM := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-publisher-keys", map[string]any{
		"name": pkgUniqueKeyName(), "public_key_pem": "not-a-pem",
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, badPEM, "invalid publisher key PEM")
	wantErrCode(t, badPEM, "VALIDATION_FAILED")
	st, lst := pkgAPI(t, ts, http.MethodGet, "/api/admin/v1/extension-publisher-keys?limit=100", nil, adminHdr)
	wantStatus(t, st, 200, lst, "list publisher keys")
	foundA := false
	for _, it := range list(lst["items"]) {
		if s(m(it)["id"]) == keyAID {
			foundA = true
		}
	}
	if !foundA {
		t.Fatalf("created publisher key missing from list: %v", lst)
	}
	st, rev := pkgAPI(t, ts, http.MethodDelete, "/api/admin/v1/extension-publisher-keys/"+keyAID, nil, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, rev, "revoke publisher key")
	if s(rev["status"]) != "revoked" || rev["revoked_at"] == nil {
		t.Fatalf("unexpected revoked key: %v", rev)
	}
	revokedAt := s(rev["revoked_at"])
	st, revAgain := pkgAPI(t, ts, http.MethodDelete, "/api/admin/v1/extension-publisher-keys/"+keyAID, nil, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, revAgain, "revoke publisher key idempotent")
	if s(revAgain["revoked_at"]) != revokedAt {
		t.Fatalf("idempotent revoke must not change revoked_at: %v vs %v", revAgain["revoked_at"], revokedAt)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'extension.publisher_key.created' AND resource_id = $2`, tid(), keyAID); cnt != 1 {
		t.Fatalf("expected exactly 1 publisher_key.created audit, got %d", cnt)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'extension.publisher_key.revoked' AND resource_id = $2`, tid(), keyAID); cnt != 1 {
		t.Fatalf("expected exactly 1 publisher_key.revoked audit, got %d", cnt)
	}

	// 租户隔离：租户 B 公钥/撤销/验签互不可用、不可见。
	signerB := pkgNewSigner(t)
	tenantB := ids.New()
	ctxB := tenant.WithTenant(context.Background(), tenantB)
	keyB, err := srv.ExtensionPkgs.CreatePublisherKey(ctxB, pkgUniqueKeyName(), signerB.pemText, "", "", "")
	if err != nil {
		t.Fatalf("tenant B create publisher key: %v", err)
	}
	st, lstB := pkgAPI(t, ts, http.MethodGet, "/api/admin/v1/extension-publisher-keys?limit=100", nil, adminHdr)
	wantStatus(t, st, 200, lstB, "list tenant A keys")
	for _, it := range list(lstB["items"]) {
		if s(m(it)["id"]) == keyB.ID {
			t.Fatalf("tenant B publisher key leaked into tenant A list")
		}
	}
	st, delCross := pkgAPI(t, ts, http.MethodDelete, "/api/admin/v1/extension-publisher-keys/"+keyB.ID, nil, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 404, delCross, "tenant A delete tenant B key")
	wantErrCode(t, delCross, "NOT_FOUND")
	if _, err := srv.ExtensionPkgs.RevokePublisherKey(ctxB, keyAID, "", "", ""); err == nil {
		t.Fatalf("tenant B must not revoke tenant A key")
	}

	// 租户 B 用自己的公钥可安装；用租户 A 公钥签名的包在租户 B 验签失败；租户 A 不能用租户 B 公钥。
	pidB := pkgPluginID()
	zipB, _ := pkgBuildSidecarZip(t, filepath.Join(root, "tenant-b"), pidB, "1.0.0", "storage:kv")
	sigB := signerB.signJSON(t, zipB, pidB+"-1.0.0.zip")
	pathB := pkgWriteZip(t, root, pidB+"-1.0.0.zip", zipB)
	if _, err := srv.ExtensionPkgs.Install(ctxB, domain.PackageRequest{SourceType: "zip_file", Path: pathB, Signature: sigB}, "", "", ""); err != nil {
		t.Fatalf("tenant B install with own key: %v", err)
	}
	pidBA := pkgPluginID()
	zipBA, _ := pkgBuildSidecarZip(t, filepath.Join(root, "tenant-b-a"), pidBA, "1.0.0", "storage:kv")
	sigAForB := signerA.signJSON(t, zipBA, pidBA+"-1.0.0.zip")
	pathBA := pkgWriteZip(t, root, pidBA+"-1.0.0.zip", zipBA)
	_, err = srv.ExtensionPkgs.Install(ctxB, domain.PackageRequest{SourceType: "zip_file", Path: pathBA, Signature: sigAForB}, "", "", "")
	if ae := apperr.As(err); ae == nil || ae.Code != domain.CodeSignatureInvalid {
		t.Fatalf("tenant B must not accept tenant A signature, got %v", err)
	}
	// 租户 A 不能用仅注册在租户 B 的公钥验签。
	pidAB := pkgPluginID()
	zipAB, _ := pkgBuildSidecarZip(t, filepath.Join(root, "tenant-a-b"), pidAB, "1.0.0", "storage:kv")
	sigAB := signerB.signJSON(t, zipAB, pidAB+"-1.0.0.zip")
	pathAB := pkgWriteZip(t, root, pidAB+"-1.0.0.zip", zipAB)
	st, useBInA := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "zip_file", "path": pathAB, "signature": sigAB,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 422, useBInA, "tenant A cannot verify with tenant B key")
	wantErrCode(t, useBInA, "EXT_SIGNATURE_INVALID")

	// 卸载/重装版本历史：v1 安装 → v2 升级 → W6 卸载保留历史 → 重装同版本归档旧版本并新增 active。
	signerC := pkgNewSigner(t)
	pkgRegisterKey(t, ts, adminHdr, pkgUniqueKeyName(), signerC)
	pidR := pkgPluginID()
	instR, _, _ := pkgInstallSignedSidecar(t, ts, adminHdr, root, pidR, "1.0.0", signerC, "storage:kv")
	zipR2, _ := pkgBuildSidecarZip(t, filepath.Join(root, "rr-v2"), pidR, "2.0.0", "storage:kv")
	sigR2 := signerC.signJSON(t, zipR2, pidR+"-2.0.0.zip")
	pathR2 := pkgWriteZip(t, root, pidR+"-2.0.0.zip", zipR2)
	st, upR := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extensions/"+instR+"/upgrade", map[string]any{
		"source_type": "zip_file", "path": pathR2, "signature": sigR2,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, upR, "upgrade R to v2")
	st, unR := pkgAPI(t, ts, http.MethodDelete, "/api/admin/v1/extensions/"+instR, nil, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, unR, "uninstall R")
	if s(unR["status"]) != "uninstalled" {
		t.Fatalf("uninstall did not mark uninstalled: %v", unR)
	}
	st, versUn := pkgAPI(t, ts, http.MethodGet, "/api/admin/v1/extensions/"+instR+"/versions", nil, adminHdr)
	wantStatus(t, st, 200, versUn, "versions retained after uninstall")
	if len(list(versUn["items"])) != 2 {
		t.Fatalf("uninstall must retain version history, got %v", versUn)
	}
	st, upUn := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extensions/"+instR+"/upgrade", map[string]any{
		"source_type": "zip_file", "path": pathR2, "signature": sigR2,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 409, upUn, "upgrade uninstalled")
	wantErrCode(t, upUn, "CONFLICT_STATE")
	st, reRes := pkgAPI(t, ts, http.MethodPost, "/api/admin/v1/extension-packages", map[string]any{
		"source_type": "zip_file", "path": pathR2, "signature": sigR2,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, reRes, "reinstall uninstalled extension package")
	if s(m(reRes["installation"])["id"]) != instR || s(m(reRes["installation"])["status"]) != "installed" {
		t.Fatalf("reinstall must reuse installation row and reset status: %v", reRes)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.installation_versions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND status = 'active'`, tid(), instR); cnt != 1 {
		t.Fatalf("reinstall must leave exactly one active version, got %d", cnt)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.installation_versions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND status = 'archived'`, tid(), instR); cnt != 2 {
		t.Fatalf("reinstall must archive previous active/previous rows, got %d", cnt)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.installation_versions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid`, tid(), instR); cnt != 3 {
		t.Fatalf("reinstall must keep old history and add active row, got %d", cnt)
	}
}
