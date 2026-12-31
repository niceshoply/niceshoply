// spec: UC-EXT-030, UC-EXT-033
package domain

import (
	"archive/zip"
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPackDirectoryPluginKitCompatible(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"plugin.json":    `{"schemaVersion":"1","id":"com.example.hello","name":"Hello","description":"hello fixture","vendor":"Example","version":"1.0.0","license":"MIT","compatibility":{"niceshoply":">=1.0.0 <2.0.0","pluginApi":"1"},"runtime":{"type":"remote","entry":"https://example.com","timeoutMs":5000},"oauth":{"authorizeUrl":"https://example.com/oauth/authorize","tokenUrl":"https://example.com/oauth/token","scopes":["storage:kv"]},"capabilities":["storage:kv"],"data":{"kv":true,"disposition":"delete"}}`,
		"README.md":      "# hello\n",
		"src/main.js":    "export const x = 1;\n",
		"src/server.mjs": "export default {};\n",
		"dist/ignored":   "ignored",
		"build/ignored":  "ignored",
	}
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// 预先创建需被排除的目录（.git/node_modules），内容不应进入包内。
	for _, excluded := range []string{".git/config", "node_modules/pkg/index.js"} {
		p := filepath.Join(dir, filepath.FromSlash(excluded))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("ignored"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b1, err := PackDirectory(dir)
	if err != nil {
		t.Fatalf("pack first: %v", err)
	}
	b2, err := PackDirectory(dir)
	if err != nil {
		t.Fatalf("pack second: %v", err)
	}
	if !bytes.Equal(b1, b2) {
		t.Fatal("deterministic packaging must produce identical bytes")
	}
	const pluginKitChecksum = "sha256:0ff5dd02b1bdf53970cdd6c04621c303ce0cfe09332426941808475961c13d16"
	if got := PackageChecksum(b1); got != pluginKitChecksum {
		t.Fatalf("checksum mismatch with plugin-kit fixture: got %s want %s", got, pluginKitChecksum)
	}
	zr, err := zip.NewReader(bytes.NewReader(b1), int64(len(b1)))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
		if f.Name == "dist/ignored" || f.Name == "build/ignored" || strings.HasPrefix(f.Name, ".git/") || strings.HasPrefix(f.Name, "node_modules/") {
			t.Fatalf("excluded path leaked into archive: %s", f.Name)
		}
		if f.Name != "plugin.json" {
			if f.Name != filepath.ToSlash(f.Name) {
				t.Fatalf("entry path must use '/' separators: %s", f.Name)
			}
		}
	}
	want := []string{"README.md", "plugin.json", "src/main.js", "src/server.mjs"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("entries not sorted as expected: %v", names)
	}
}

func TestPackDirectoryRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("plugin.json", filepath.Join(dir, "link.json")); err != nil {
		t.Fatalf("create symlink: %v", err)
	}
	if _, err := PackDirectory(dir); err == nil {
		t.Fatal("expected symlink to be rejected")
	}
}

func TestPackageSignatureParseAndVerify(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("zip-bytes-for-signature")
	checksum := PackageChecksum(data)
	rawSig := ed25519.Sign(priv, data)
	payload := PackageSignature{
		Algorithm: "Ed25519", Artifact: "com.example.hello-1.0.0.zip", Checksum: checksum,
		Signature: base64.StdEncoding.EncodeToString(rawSig),
	}
	js, _ := json.Marshal(payload)
	sig, err := ParsePackageSignature(string(js), checksum)
	if err != nil {
		t.Fatalf("parse sig: %v", err)
	}
	if err := VerifyPackageSignature(sig, data, pub); err != nil {
		t.Fatalf("verify: %v", err)
	}
	// 裸 base64 签名。
	if _, err := ParsePackageSignature(base64.StdEncoding.EncodeToString(rawSig), checksum); err != nil {
		t.Fatalf("parse raw base64: %v", err)
	}
	// 篡改数据（即使 checksum 字段仍为旧值也失败）。
	tampered := append([]byte(nil), data...)
	tampered[0] ^= 0xff
	if err := VerifyPackageSignature(sig, tampered, pub); err == nil {
		t.Fatal("tampered data must fail verification")
	}
	// 错误公钥。
	otherPub, _, _ := ed25519.GenerateKey(rand.Reader)
	if err := VerifyPackageSignature(sig, data, otherPub); err == nil {
		t.Fatal("wrong key must fail verification")
	}
	// 算法不符。
	badAlg, _ := json.Marshal(PackageSignature{Algorithm: "RSA", Checksum: checksum, Signature: payload.Signature})
	if _, err := ParsePackageSignature(string(badAlg), checksum); err == nil {
		t.Fatal("algorithm mismatch must be rejected")
	}
	// checksum 不符。
	badSum, _ := json.Marshal(PackageSignature{Algorithm: "Ed25519", Checksum: "sha256:0000", Signature: payload.Signature})
	if _, err := ParsePackageSignature(string(badSum), checksum); err == nil {
		t.Fatal("checksum mismatch must be rejected")
	}
	// 非 base64 / 空签名。
	if _, err := ParsePackageSignature("not-base64!!", checksum); err == nil {
		t.Fatal("malformed signature must be rejected")
	}
	if _, err := ParsePackageSignature("", checksum); err == nil {
		t.Fatal("empty signature must be rejected")
	}
}

func TestParsePublisherKeyPEM(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKIXPublicKey(pub)
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	parsed, normalized, fp, err := ParsePublisherKeyPEM(pemText)
	if err != nil {
		t.Fatalf("parse publisher key: %v", err)
	}
	if !bytes.Equal(parsed, pub) || normalized != pemText || len(fp) != 64 {
		t.Fatalf("unexpected parsed key result: fp=%s", fp)
	}
	if _, _, _, err := ParsePublisherKeyPEM("not a pem"); err == nil {
		t.Fatal("invalid PEM must be rejected")
	}
	privDER, _ := x509.MarshalPKCS8PrivateKey(priv)
	privPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privDER}))
	if _, _, _, err := ParsePublisherKeyPEM(privPEM); err == nil {
		t.Fatal("private key PEM must be rejected")
	}
}

func TestValidatePackageRequestAndAllowedPaths(t *testing.T) {
	cases := []PackageRequest{
		{SourceType: "zip_file"},
		{SourceType: "local_dir", Path: "/x", URL: "https://x"},
		{SourceType: "git", URL: "ftp://example.com/repo"},
		{SourceType: "git", URL: "/abs/repo", Subdir: "../escape"},
		{SourceType: "git", URL: "/abs/repo", Ref: "--upload-pack=x"},
		{SourceType: "registry", ID: "Bad_ID"},
		{SourceType: "registry", ID: "com.example.ok", Version: "not-semver"},
		{SourceType: "unknown"},
	}
	for i, req := range cases {
		if errs := ValidatePackageRequest(req); len(errs) == 0 {
			t.Fatalf("case %d expected validation errors: %+v", i, req)
		}
	}
	valid := []PackageRequest{
		{SourceType: "zip_file", Path: "/tmp/a.zip"},
		{SourceType: "local_dir", Path: "/tmp/dir"},
		{SourceType: "git", URL: "https://example.com/repo.git", Ref: "main", Subdir: "pkg"},
		{SourceType: "git", URL: "git@example.com:org/repo.git"},
		{SourceType: "git", URL: "file:///tmp/repo"},
		{SourceType: "registry", ID: "com.example.ok"},
	}
	for i, req := range valid {
		if errs := ValidatePackageRequest(req); len(errs) > 0 {
			t.Fatalf("valid case %d failed: %+v", i, errs)
		}
	}

	root := t.TempDir()
	sub := filepath.Join(root, "pkg")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := ResolveAllowedPath(sub, []string{root})
	if err != nil || got != sub {
		t.Fatalf("allowed path rejected: %q err=%v", got, err)
	}
	// 空 roots 配置必须拒绝。
	if _, err := ResolveAllowedPath(sub, nil); err == nil {
		t.Fatal("empty source roots must reject local path")
	}
	// .. 遍历与同前缀兄弟目录绕过。
	outside := root + "-evil"
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveAllowedPath(filepath.Join(root, "..", filepath.Base(outside)), []string{root}); err == nil {
		t.Fatal("path traversal must be rejected")
	}
	if _, err := ResolveAllowedPath(outside, []string{root}); err == nil {
		t.Fatal("prefix-sibling path must be rejected")
	}
	// symlink 指向根外必须拒绝。
	link := filepath.Join(root, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveAllowedPath(link, []string{root}); err == nil {
		t.Fatal("symlink escaping root must be rejected")
	}
	// 相对路径拒绝。
	if _, err := ResolveAllowedPath("relative/dir", []string{root}); err == nil {
		t.Fatal("relative path must be rejected")
	}
}

func makeZip(t *testing.T, entries []testZipEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		if e.symlink {
			h.SetMode(os.ModeSymlink | 0o777)
		}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(e.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type testZipEntry struct {
	name    string
	data    []byte
	symlink bool
}

func TestExtractZipSafeRejections(t *testing.T) {
	// 正常包可以解出文件。
	okZip := makeZip(t, []testZipEntry{
		{name: "plugin.json", data: []byte("{}")},
		{name: "src/index.js", data: []byte("x")},
	})
	dest := t.TempDir()
	if err := ExtractZipSafe(okZip, dest); err != nil {
		t.Fatalf("valid zip rejected: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(dest, "src", "index.js")); err != nil || string(data) != "x" {
		t.Fatalf("extracted file mismatch: %v %q", err, string(data))
	}
	badCases := map[string][]testZipEntry{
		"dotdot":          {{name: "../x.txt", data: []byte("x")}},
		"nested-dotdot":   {{name: "a/../../x.txt", data: []byte("x")}},
		"absolute":        {{name: "/etc/passwd", data: []byte("x")}},
		"backslash":       {{name: `a\b.txt`, data: []byte("x")}},
		"drive":           {{name: "C:/x.txt", data: []byte("x")}},
		"symlink":         {{name: "link", data: []byte("target"), symlink: true}},
		"duplicate":       {{name: "A.txt", data: []byte("1")}, {name: "A.txt", data: []byte("2")}},
		"case-collision":  {{name: "A.txt", data: []byte("1")}, {name: "a.txt", data: []byte("2")}},
		"empty":           {},
		"dirty-component": {{name: "a//b.txt", data: []byte("x")}},
		"dot-component":   {{name: "./a.txt", data: []byte("x")}},
	}
	for name, entries := range badCases {
		if err := ExtractZipSafe(makeZip(t, entries), t.TempDir()); err == nil {
			t.Fatalf("case %s: expected unsafe zip rejection", name)
		}
	}
	// 单文件超限（声明 UncompressedSize 超 10MiB）。
	big := makeZip(t, []testZipEntry{{name: "big.bin", data: bytes.Repeat([]byte("a"), PackageMaxFileBytes+1)}})
	if err := ExtractZipSafe(big, t.TempDir()); err == nil {
		t.Fatal("oversized file entry must be rejected")
	}
	// 条目数超限。
	entries := make([]testZipEntry, 0, PackageMaxFiles+1)
	for i := 0; i <= PackageMaxFiles; i++ {
		entries = append(entries, testZipEntry{name: "f-" + strings.Repeat("x", 1) + string(rune('a'+i%26)) + "-" + itoaTest(i), data: []byte("x")})
	}
	if err := ExtractZipSafe(makeZip(t, entries), t.TempDir()); err == nil {
		t.Fatal("too many entries must be rejected")
	}
	// 非 zip 字节。
	if err := ExtractZipSafe([]byte("not a zip"), t.TempDir()); err == nil {
		t.Fatal("malformed zip must be rejected")
	}
}

func itoaTest(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func TestCompareSemVerAndPublisherKeyName(t *testing.T) {
	if cmp, err := CompareSemVer("1.2.3", "1.2.0"); err != nil || cmp <= 0 {
		t.Fatalf("expected 1.2.3 > 1.2.0: cmp=%d err=%v", cmp, err)
	}
	if cmp, err := CompareSemVer("1.2.0", "1.2.0"); err != nil || cmp != 0 {
		t.Fatalf("expected equal: cmp=%d err=%v", cmp, err)
	}
	if _, err := CompareSemVer("bad", "1.0.0"); err == nil {
		t.Fatal("invalid semver must error")
	}
	if err := ValidatePublisherKeyName(" "); err == nil {
		t.Fatal("blank key name must be rejected")
	}
	if err := ValidatePublisherKeyName(strings.Repeat("a", PackageMaxNameLen+1)); err == nil {
		t.Fatal("overlong key name must be rejected")
	}
}
