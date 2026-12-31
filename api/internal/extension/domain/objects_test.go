// spec: UC-EXT-009, UC-EXT-010, UC-EXT-011
package domain

import (
	"strings"
	"testing"
	"time"
)

func TestObjectKeyValidationAndExtensionPrefix(t *testing.T) {
	tenantID := "00000000-0000-7000-8000-000000000000"
	pluginID := "com.example.objects"

	key, err := ExtensionObjectKey(tenantID, pluginID, "docs/readme.txt")
	if err != nil {
		t.Fatalf("ExtensionObjectKey valid err = %v", err)
	}
	want := "t/" + tenantID + "/extensions/" + pluginID + "/docs/readme.txt"
	if key != want {
		t.Fatalf("ExtensionObjectKey = %q, want %q", key, want)
	}

	// 租户 UUID 大写输入被规范化为小写前缀。
	upper, err := ExtensionObjectKey("00000000-0000-7000-8000-00000000000A", pluginID, "a.txt")
	if err != nil {
		t.Fatalf("ExtensionObjectKey upper tenant err = %v", err)
	}
	if !strings.HasPrefix(upper, "t/00000000-0000-7000-8000-00000000000a/extensions/"+pluginID+"/") {
		t.Fatalf("unexpected normalized prefix: %q", upper)
	}

	valid := []string{
		"a",
		"docs/a.txt",
		"a-b_c.d/e/f.json",
		"x.y",
		strings.Repeat("a", ObjectMaxKeyLen),
	}
	for _, k := range valid {
		if err := ValidateObjectKey(k); err != nil {
			t.Errorf("ValidateObjectKey(%q) err = %v, want nil", k, err)
		}
	}

	invalid := []string{
		"",
		"/",
		"/abs.txt",
		"../escape.txt",
		"docs/../x",
		"a..b",
		"a//b",
		"a/./b",
		"dir/",
		"a\\b",
		"a%2e%2e/b",
		"a b",
		"a\x00b",
		"文件.txt",
		strings.Repeat("a", ObjectMaxKeyLen+1),
	}
	for _, k := range invalid {
		if err := ValidateObjectKey(k); err == nil {
			t.Errorf("ValidateObjectKey(%q) err = nil, want error", k)
		}
		if _, err := ExtensionObjectKey(tenantID, pluginID, k); err == nil {
			t.Errorf("ExtensionObjectKey(%q) err = nil, want error", k)
		}
	}

	if _, err := ExtensionObjectKey("not-a-uuid", pluginID, "a.txt"); err == nil {
		t.Errorf("ExtensionObjectKey invalid tenant err = nil, want error")
	}
	if _, err := ExtensionObjectKey(tenantID, "Bad Plugin", "a.txt"); err == nil {
		t.Errorf("ExtensionObjectKey invalid plugin err = nil, want error")
	}
}

func TestObjectContentTypeAndSizeRules(t *testing.T) {
	allowed := []string{
		"image/png", "image/jpeg", "image/webp",
		"application/json", "text/plain", "application/pdf",
	}
	if len(AllowedObjectContentTypes) != len(allowed) {
		t.Fatalf("AllowedObjectContentTypes len = %d, want %d", len(AllowedObjectContentTypes), len(allowed))
	}
	for _, ct := range allowed {
		if !ValidObjectContentType(ct) {
			t.Errorf("ValidObjectContentType(%q) = false, want true", ct)
		}
	}
	for _, ct := range []string{
		"", "text/html", "application/octet-stream", "image/svg+xml",
		"TEXT/PLAIN", "application/json; charset=utf-8", " text/plain",
	} {
		if ValidObjectContentType(ct) {
			t.Errorf("ValidObjectContentType(%q) = true, want false", ct)
		}
	}

	sizeCases := []struct {
		size int64
		want ObjectSizeError
	}{
		{-10, ObjectSizeInvalid},
		{0, ObjectSizeInvalid},
		{1, ObjectSizeOK},
		{int64(ObjectMaxSizeBytes), ObjectSizeOK},
		{int64(ObjectMaxSizeBytes) + 1, ObjectSizeTooLarge},
	}
	for _, c := range sizeCases {
		if got := CheckObjectSize(c.size); got != c.want {
			t.Errorf("CheckObjectSize(%d) = %v, want %v", c.size, got, c.want)
		}
	}

	if ObjectMaxSizeBytes != 10485760 {
		t.Errorf("ObjectMaxSizeBytes = %d, want 10485760", ObjectMaxSizeBytes)
	}
	if ObjectPresignTTL != 300*time.Second {
		t.Errorf("ObjectPresignTTL = %v, want 300s", ObjectPresignTTL)
	}
	if !AllowedCapabilities[ScopeStorageObject] {
		t.Errorf("ScopeStorageObject %q must be allowed capability", ScopeStorageObject)
	}
}
