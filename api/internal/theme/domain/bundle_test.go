// spec: UC-THEME-013, UC-THEME-015
package domain

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const starterChecksum = "sha256:e8c348a91d6c946eb56688c3ca16902039770c6ecffdb786b2a8d3682b65423a"

type zipEntry struct {
	name string
	data []byte
	mode os.FileMode
}

func buildZip(t *testing.T, entries []zipEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		hdr := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		if e.mode != 0 {
			hdr.SetMode(e.mode)
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatalf("create zip entry %s: %v", e.name, err)
		}
		if _, err := w.Write(e.data); err != nil {
			t.Fatalf("write zip entry %s: %v", e.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func validThemeJSON(id, version string) []byte {
	return []byte(`{
  "schemaVersion": "1",
  "id": "` + id + `",
  "name": "Test Theme",
  "description": "test theme",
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
  "locales": ["en"]
}`)
}

// minimalSettingsSchemaJSON 最小合法 settings_schema（theme-settings.schema.json 要求 additionalProperties===false）。
const minimalSettingsSchemaJSON = `{"type":"object","additionalProperties":false,"properties":{}}`

// minimalThemeEntries 返回可通过静态校验的最小普通主题文件集合（索引前缀可选）。
func minimalThemeEntries(prefix string) []zipEntry {
	return []zipEntry{
		{name: prefix + "theme.json", data: validThemeJSON("com.example.minimal", "1.0.0")},
		{name: prefix + "config/settings_schema.json", data: []byte(minimalSettingsSchemaJSON)},
		{name: prefix + "templates/index.json", data: []byte(`{"template":"index","sections":{},"order":[]}`)},
		{name: prefix + "locales/en.default.json", data: []byte(`{"title":"Hello"}`)},
	}
}

func TestParseArtifactFixture(t *testing.T) {
	p := filepath.Join("..", "..", "..", "tests", "integration", "testdata", "theme-kit-starter-theme.zip")
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	if len(data) != 10222 {
		t.Fatalf("fixture size = %d, want 10222", len(data))
	}
	sum := sha256.Sum256(data)
	if got := hex.EncodeToString(sum[:]); got != "8b42a8abe4e9b23badbe2bd1516767cf7c0a66a2449ffa9ca16a29820cc2a7d0" {
		t.Fatalf("fixture sha256 = %s", got)
	}
	b, err := ParseBundle(data)
	if err != nil {
		t.Fatalf("ParseBundle fixture: %v", err)
	}
	if b.Source != SourceArtifactZip {
		t.Fatalf("source = %s, want artifact_zip", b.Source)
	}
	if b.ThemeKey != "com.niceshoply.starter" || b.Version != "1.0.0" {
		t.Fatalf("unexpected id/version: %s@%s", b.ThemeKey, b.Version)
	}
	if b.Checksum != starterChecksum {
		t.Fatalf("checksum = %s, want %s", b.Checksum, starterChecksum)
	}
	if len(b.Files) != 18 || len(b.FileList) != 18 {
		t.Fatalf("file count = %d, list = %d, want 18", len(b.Files), len(b.FileList))
	}
	if _, ok := b.Files["assets/logo.svg"]; !ok {
		t.Fatalf("missing assets/logo.svg in bundle files")
	}
	if _, ok := b.Manifest["checksum"]; ok {
		t.Fatalf("canonical manifest must strip checksum")
	}
	if b.Name != "NiceShoply Starter" || b.Vendor != "NiceShoply" {
		t.Fatalf("unexpected name/vendor: %q %q", b.Name, b.Vendor)
	}
	// 对象存储 key 兼容性：所有文件路径必须能通过 objstore.ValidateKey 字符集（这里做字符集等价断言）。
	for rel := range b.Files {
		if strings.ContainsAny(rel, " \t\\:%?#") {
			t.Fatalf("unexpected path chars in %q", rel)
		}
	}
}

func TestChecksumAndCanonicalizationParity(t *testing.T) {
	files := map[string][]byte{
		"theme.json": []byte(`{"z":1.0,"a":"<x>&","checksum":"sha256:dead","signature":"sig","n":1e-7,"big":1e21,"arr":[1.0,2.50,true,null]}`),
		"b.txt":      []byte("b"),
		"a/c.txt":    []byte("c"),
	}
	canon, err := CanonicalThemeJSON(files["theme.json"])
	if err != nil {
		t.Fatalf("canonical: %v", err)
	}
	want := `{"a":"<x>&","arr":[1,2.5,true,null],"big":1e+21,"n":1e-7,"z":1}` + "\n"
	if string(canon) != want {
		t.Fatalf("canonical mismatch:\n got %s\nwant %s", string(canon), want)
	}
	got, err := ComputeBundleChecksum(files)
	if err != nil {
		t.Fatalf("checksum: %v", err)
	}
	// 手工按 theme-kit 算法复算：records 按主题相对路径排序（a/c.txt、b.txt、theme.json）。
	rec := SHA256Hex([]byte("c")) + "  a/c.txt\n" + SHA256Hex([]byte("b")) + "  b.txt\n" + SHA256Hex(canon) + "  theme.json\n"
	h := sha256.Sum256([]byte(rec))
	wantChecksum := "sha256:" + hex.EncodeToString(h[:])
	if got != wantChecksum {
		t.Fatalf("checksum = %s, want %s", got, wantChecksum)
	}
}

func TestFormatJSNumber(t *testing.T) {
	a, b := 0.1, 0.2
	cases := map[float64]string{
		0: "0", 1: "1", 1.5: "1.5", 100: "100", 1e-5: "0.00001", 1e-6: "0.000001",
		1e-7: "1e-7", 1e20: "100000000000000000000", 1e21: "1e+21", 123.456: "123.456",
		-42.5: "-42.5", a + b: "0.30000000000000004",
	}
	for in, want := range cases {
		if got := FormatJSNumber(in); got != want {
			t.Errorf("FormatJSNumber(%v) = %q, want %q", in, got, want)
		}
	}
	negZero := math.Copysign(0, -1)
	if got := FormatJSNumber(negZero); got != "0" {
		t.Errorf("FormatJSNumber(-0) = %q, want %q", got, "0")
	}
}

func TestStableStringifyUTF16KeyOrder(t *testing.T) {
	// 键包含非 ASCII 时按 UTF-16 code unit 排序（与 JS 默认 sort 一致）。
	v := map[string]any{"😀": 1.0, "\uFF5E": 2.0, "a": 3.0}
	s, err := StableStringify(v)
	if err != nil {
		t.Fatalf("stable stringify: %v", err)
	}
	// "\uFF5E" (0xFF5E) < "😀" (surrogate 0xD83D)！UTF-16 code unit 比较：0xD83D < 0xFF5E，故 😀 在前。
	want := `{"a":3,"😀":1,"～":2}`
	if s != want {
		t.Fatalf("stable stringify = %s, want %s", s, want)
	}
}

func TestParseOrdinaryThemeZip(t *testing.T) {
	// 根目录 theme.json
	b, err := ParseBundle(buildZip(t, minimalThemeEntries("")))
	if err != nil {
		t.Fatalf("parse root theme zip: %v", err)
	}
	if b.Source != SourceThemeZip || b.ThemeKey != "com.example.minimal" || b.Version != "1.0.0" {
		t.Fatalf("unexpected bundle: %+v", b)
	}
	if _, ok := b.Files["config/settings_schema.json"]; !ok {
		t.Fatalf("settings_schema missing")
	}
	// 单一顶层目录
	b2, err := ParseBundle(buildZip(t, minimalThemeEntries("my-theme/")))
	if err != nil {
		t.Fatalf("parse single top dir zip: %v", err)
	}
	if b2.Checksum != b.Checksum {
		t.Fatalf("normalized checksum differs: %s vs %s", b2.Checksum, b.Checksum)
	}
	// 多顶层目录且无根 theme.json → 拒绝
	multi := append(minimalThemeEntries("a/"), zipEntry{name: "b/x.txt", data: []byte("x")})
	if _, err := ParseBundle(buildZip(t, multi)); err == nil {
		t.Fatalf("expected multi top-level dir rejection")
	}
	// theme.json 带 checksum/signature 仍按规范化 checksum 计算，且与剥离后一致
	withSig := minimalThemeEntries("")
	withSig[0].data = []byte(strings.Replace(string(validThemeJSON("com.example.minimal", "1.0.0")), `"locales": ["en"]`, `"checksum": "sha256:abc", "signature": "x", "locales": ["en"]`, 1))
	b3, err := ParseBundle(buildZip(t, withSig))
	if err != nil {
		t.Fatalf("parse with checksum/signature: %v", err)
	}
	if b3.Checksum != b.Checksum {
		t.Fatalf("checksum with signature fields = %s, want %s", b3.Checksum, b.Checksum)
	}
}

func TestParseArtifactChecksumAndManifestChecks(t *testing.T) {
	files := map[string][]byte{
		"theme.json":                  validThemeJSON("com.example.art", "2.0.0"),
		"config/settings_schema.json": []byte(minimalSettingsSchemaJSON),
		"templates/index.json":        []byte(`{"template":"index","sections":{},"order":[]}`),
		"locales/en.default.json":     []byte(`{"t":"x"}`),
	}
	checksum, err := ComputeBundleChecksum(files)
	if err != nil {
		t.Fatalf("checksum: %v", err)
	}
	manifest := func(cs string, tamperFile bool) []byte {
		entries := make([]map[string]any, 0, len(files))
		for rel, data := range files {
			sum := "sha256:" + SHA256Hex(data)
			if tamperFile && rel == "templates/index.json" {
				sum = "sha256:" + strings.Repeat("0", 64)
			}
			entries = append(entries, map[string]any{"path": rel, "size": len(data), "sha256": sum})
		}
		m := map[string]any{
			"format": ArtifactFormat, "formatVersion": "1", "id": "com.example.art", "version": "2.0.0",
			"checksum": cs, "files": entries, "createdAt": "2027-01-01T00:00:00.000Z",
		}
		b, _ := json.Marshal(m)
		return b
	}
	artifactZip := func(man []byte) []byte {
		entries := []zipEntry{{name: "manifest.json", data: man}}
		for rel, data := range files {
			entries = append(entries, zipEntry{name: "theme/" + rel, data: data})
		}
		return buildZip(t, entries)
	}
	b, err := ParseBundle(artifactZip(manifest(checksum, false)))
	if err != nil {
		t.Fatalf("valid artifact rejected: %v", err)
	}
	if b.Checksum != checksum || b.Source != SourceArtifactZip {
		t.Fatalf("unexpected artifact bundle: %+v", b)
	}
	// checksum 与 manifest 不符
	if _, err := ParseBundle(artifactZip(manifest("sha256:"+strings.Repeat("a", 64), false))); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("expected checksum mismatch, got %v", err)
	}
	// 文件 sha 不符
	if _, err := ParseBundle(artifactZip(manifest(checksum, true))); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("expected file sha mismatch, got %v", err)
	}
	// manifest id 与 theme.json 不一致
	badIDMan := bytes.Replace(manifest(checksum, false), []byte(`"id":"com.example.art"`), []byte(`"id":"com.example.other"`), 1)
	if _, err := ParseBundle(artifactZip(badIDMan)); err == nil || !strings.Contains(err.Error(), "id does not match") {
		t.Fatalf("expected id mismatch, got %v", err)
	}
	// 产物中多余根文件
	extraEntries := []zipEntry{{name: "manifest.json", data: manifest(checksum, false)}}
	for rel, data := range files {
		extraEntries = append(extraEntries, zipEntry{name: "theme/" + rel, data: data})
	}
	extraEntries = append(extraEntries, zipEntry{name: "extra.txt", data: []byte("x")})
	if _, err := ParseBundle(buildZip(t, extraEntries)); err == nil || !strings.Contains(err.Error(), "unexpected artifact entry") {
		t.Fatalf("expected unexpected artifact entry, got %v", err)
	}
}

func TestParseRejectsUnsafeAndInvalidZips(t *testing.T) {
	base := minimalThemeEntries("")
	withExtra := func(extra ...zipEntry) []byte {
		es := append([]zipEntry(nil), base...)
		es = append(es, extra...)
		return buildZip(t, es)
	}
	cases := []struct {
		name string
		zip  []byte
		want string
	}{
		{"malformed", []byte("not a zip"), "malformed zip"},
		{"empty", []byte{}, "empty file"},
		{"missing theme.json", buildZip(t, []zipEntry{
			{name: "config/settings_schema.json", data: []byte(minimalSettingsSchemaJSON)},
			{name: "templates/index.json", data: []byte(`{}`)},
			{name: "locales/en.default.json", data: []byte(`{}`)},
		}), "theme.json must be at archive root"},
		{"locked template", withExtra(zipEntry{name: "templates/checkout.json", data: []byte(`{}`)}), "locked commerce page"},
		{"unknown template", withExtra(zipEntry{name: "templates/landing.json", data: []byte(`{}`)}), "v1 whitelist"},
		{"template bad json", withExtra(zipEntry{name: "templates/product.json", data: []byte(`{bad`)}), "invalid JSON"},
		{"forbidden extension", withExtra(zipEntry{name: "app.js", data: []byte("alert(1)")}), "forbidden file extension"},
		{"forbidden extension assets", withExtra(zipEntry{name: "assets/app.js", data: []byte("x")}), "forbidden file extension"},
		{"asset not allowed ext", withExtra(zipEntry{name: "assets/readme.txt", data: []byte("x")}), "assets only allow"},
		{"asset uppercase name", withExtra(zipEntry{name: "assets/Logo.png", data: []byte("x")}), "asset file name"},
		{"hidden file", withExtra(zipEntry{name: ".env", data: []byte("x")}), "hidden"},
		{"hidden dir", withExtra(zipEntry{name: ".git/config", data: []byte("x")}), "hidden"},
		{"node_modules", withExtra(zipEntry{name: "node_modules/x.json", data: []byte("{}")}), "node_modules"},
		{"parent traversal", withExtra(zipEntry{name: "../evil.json", data: []byte("{}")}), "path traversal"},
		{"dot segment", withExtra(zipEntry{name: "./evil.json", data: []byte("{}")}), "path traversal"},
		{"absolute", withExtra(zipEntry{name: "/etc/passwd", data: []byte("x")}), "absolute path"},
		{"backslash", withExtra(zipEntry{name: "templates\\evil.json", data: []byte("{}")}), "backslash"},
		{"drive", withExtra(zipEntry{name: "C:/evil.json", data: []byte("{}")}), "drive letter"},
		{"symlink", withExtra(zipEntry{name: "templates/link.json", data: []byte("x"), mode: os.ModeSymlink | 0o777}), "symlink"},
		{"template non top-level", withExtra(zipEntry{name: "templates/sub/index.json", data: []byte("{}")}), "top level"},
		{"locales non top-level", withExtra(zipEntry{name: "locales/sub/en.json", data: []byte("{}")}), "top level"},
		{"locales bad json", withExtra(zipEntry{name: "locales/zh-CN.json", data: []byte("[]")}), "invalid JSON"},
		{"missing locales", buildZip(t, []zipEntry{
			{name: "theme.json", data: validThemeJSON("com.example.minimal", "1.0.0")},
			{name: "config/settings_schema.json", data: []byte(minimalSettingsSchemaJSON)},
			{name: "templates/index.json", data: []byte(`{}`)},
		}), "locales/"},
		{"missing default en locale", buildZip(t, []zipEntry{
			{name: "theme.json", data: validThemeJSON("com.example.minimal", "1.0.0")},
			{name: "config/settings_schema.json", data: []byte(minimalSettingsSchemaJSON)},
			{name: "templates/index.json", data: []byte(`{}`)},
			{name: "locales/zh-CN.json", data: []byte(`{}`)},
		}), "default locale file is required"},
		{"manifest locales missing en", buildZip(t, []zipEntry{
			{name: "theme.json", data: []byte(strings.Replace(string(validThemeJSON("com.example.minimal", "1.0.0")), `"locales": ["en"]`, `"locales": ["zh-CN"]`, 1))},
			{name: "config/settings_schema.json", data: []byte(minimalSettingsSchemaJSON)},
			{name: "templates/index.json", data: []byte(`{}`)},
			{name: "locales/en.default.json", data: []byte(`{}`)},
		}), `must include "en"`},
		{"missing templates", buildZip(t, []zipEntry{
			{name: "theme.json", data: validThemeJSON("com.example.minimal", "1.0.0")},
			{name: "config/settings_schema.json", data: []byte(minimalSettingsSchemaJSON)},
			{name: "locales/en.default.json", data: []byte(`{}`)},
		}), "templates/"},
		{"missing settings schema", buildZip(t, []zipEntry{
			{name: "theme.json", data: validThemeJSON("com.example.minimal", "1.0.0")},
			{name: "templates/index.json", data: []byte(`{}`)},
			{name: "locales/en.default.json", data: []byte(`{}`)},
		}), "config/settings_schema.json"},
		{"bad theme id", buildZip(t, []zipEntry{
			{name: "theme.json", data: validThemeJSON("Bad_ID", "1.0.0")},
			{name: "config/settings_schema.json", data: []byte(minimalSettingsSchemaJSON)},
			{name: "templates/index.json", data: []byte(`{}`)},
			{name: "locales/en.default.json", data: []byte(`{}`)},
		}), "reverse-domain"},
		{"bad semver", buildZip(t, []zipEntry{
			{name: "theme.json", data: validThemeJSON("com.example.minimal", "1.0")},
			{name: "config/settings_schema.json", data: []byte(minimalSettingsSchemaJSON)},
			{name: "templates/index.json", data: []byte(`{}`)},
			{name: "locales/en.default.json", data: []byte(`{}`)},
		}), "SemVer"},
		{"svg too large", withExtra(zipEntry{name: "assets/big.svg", data: bytes.Repeat([]byte("a"), MaxSVGBytes+1)}), "SVG exceeds"},
		{"file too large", withExtra(zipEntry{name: "assets/big.png", data: bytes.Repeat([]byte("a"), MaxFileBytes+1)}), "exceeds maximum size"},
		{"duplicate entry", withExtra(zipEntry{name: "locales/en.default.json", data: []byte(`{"dup":true}`)}), "duplicate"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseBundle(tc.zip)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want contains %q", err, tc.want)
			}
		})
	}
}

func TestParseRejectsTooManyFilesAndTotalSize(t *testing.T) {
	// 超过 500 个文件。
	es := minimalThemeEntries("")
	for i := 0; i < MaxFiles; i++ {
		es = append(es, zipEntry{name: "extra/f" + strings.Repeat("x", 2) + string(rune('a'+i%26)) + string(rune('a'+(i/26)%26)) + ".json", data: []byte(`{}`)})
	}
	if _, err := ParseBundle(buildZip(t, es)); err == nil || !strings.Contains(err.Error(), "maximum of 500 files") {
		t.Fatalf("expected max files error, got %v", err)
	}
	// 总解压大小超过 15 MiB：8 个 2 MiB 资源（每文件均未超过 2 MiB 单文件限制）。
	es2 := minimalThemeEntries("")
	chunk := bytes.Repeat([]byte("a"), MaxFileBytes)
	for i := 0; i < 8; i++ {
		es2 = append(es2, zipEntry{name: "assets/img" + string(rune('a'+i)) + ".png", data: chunk})
	}
	if _, err := ParseBundle(buildZip(t, es2)); err == nil || !(strings.Contains(err.Error(), "maximum uncompressed size") || strings.Contains(err.Error(), "assets total size")) {
		t.Fatalf("expected total size error, got %v", err)
	}
	// 含目录条目：合法目录条目应被忽略而不是报错。
	es3 := append([]zipEntry{{name: "assets/", mode: os.ModeDir | 0o755}}, minimalThemeEntries("")...)
	if _, err := ParseBundle(buildZip(t, es3)); err != nil {
		t.Fatalf("directory entry should be ignored: %v", err)
	}
}

func TestValidateAssetRelPath(t *testing.T) {
	good := []string{"logo.svg", "images/hero.webp", "fonts/inter.woff2", "a-b_c.png"}
	for _, p := range good {
		if !ValidateAssetRelPath(p) {
			t.Errorf("ValidateAssetRelPath(%q) = false, want true", p)
		}
	}
	bad := []string{"", "../x.png", "a/../b.png", "/x.png", "a\\b.png", ".hidden.png", "x.js", "x.txt",
		"images/Logo.png", "a b.png", "a%2e.png", "node_modules/x.png", "Images/Hero.png"}
	for _, p := range bad {
		if ValidateAssetRelPath(p) {
			t.Errorf("ValidateAssetRelPath(%q) = true, want false", p)
		}
	}
	if AssetContentType("logo.svg") != "image/svg+xml" || AssetContentType("x.woff2") != "font/woff2" || AssetContentType("x.jpeg") != "image/jpeg" {
		t.Errorf("unexpected content type mapping")
	}
}
