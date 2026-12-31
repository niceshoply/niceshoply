// spec: UC-OBJ-001
package objstore

import (
	"errors"
	"strings"
	"testing"
)

const testTenantID = "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"

func TestValidateKeyAcceptsSafeKeys(t *testing.T) {
	valid := []string{
		"t/" + testTenantID + "/catalog/product/0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b/image-1_v2.png",
		"t/" + testTenantID + "/extensions/com.test.w9/notes/a.json",
		"t/" + testTenantID + "/extensions/com.test.w9/archive-2026_v1.0.tar.gz",
		"a",
		"t/x/y",
		"t/" + strings.Repeat("a", MaxKeyLength-2), // 恰好 MaxKeyLength 字节
	}
	for _, key := range valid {
		if err := ValidateKey(key); err != nil {
			t.Errorf("ValidateKey(%q) = %v, want nil", key, err)
		}
	}
}

func TestValidateKeyRejectsUnsafeKeys(t *testing.T) {
	bad := []struct {
		name string
		key  string
	}{
		{"empty", ""},
		{"absolute", "/t/" + testTenantID + "/a.txt"},
		{"dotdot segment", "t/" + testTenantID + "/../a.txt"},
		{"dot segment", "t/" + testTenantID + "/./a.txt"},
		{"dotdot middle", "t/" + testTenantID + "/extensions/../../a.txt"},
		{"backslash", "t\\" + testTenantID + "\\a.txt"},
		{"percent encoded dotdot", "t/" + testTenantID + "/%2e%2e/a.txt"},
		{"percent encoded slash", "t/" + testTenantID + "/%2F/a.txt"},
		{"percent encoded space", "t/" + testTenantID + "/a%20b.txt"},
		{"duplicate slash", "t/" + testTenantID + "//a.txt"},
		{"trailing slash", "t/" + testTenantID + "/a.txt/"},
		{"nul byte", "t/" + testTenantID + "/a\x00b"},
		{"newline", "t/" + testTenantID + "/a\nb"},
		{"del char", "t/" + testTenantID + "/a\x7fb"},
		{"space", "t/" + testTenantID + "/a b.txt"},
		{"colon", "t/" + testTenantID + "/a:b.txt"},
		{"non ascii", "t/" + testTenantID + "/文件.txt"},
		{"too long", "t/" + testTenantID + "/" + strings.Repeat("a", MaxKeyLength)},
	}
	for _, tc := range bad {
		err := ValidateKey(tc.key)
		if !errors.Is(err, ErrInvalidKey) {
			t.Errorf("%s: ValidateKey(%q) = %v, want ErrInvalidKey", tc.name, tc.key, err)
		}
	}
}

func TestTenantAndExtensionKeyPrefixes(t *testing.T) {
	if got, want := TenantPrefix(testTenantID), "t/"+testTenantID+"/"; got != want {
		t.Fatalf("TenantPrefix = %q, want %q", got, want)
	}
	if got, want := ExtensionPrefix(testTenantID, "com.test.w9"), "t/"+testTenantID+"/extensions/com.test.w9/"; got != want {
		t.Fatalf("ExtensionPrefix = %q, want %q", got, want)
	}
	key, err := ExtensionKey(testTenantID, "com.test.w9", "notes/a.json")
	if err != nil {
		t.Fatalf("ExtensionKey: %v", err)
	}
	want := "t/" + testTenantID + "/extensions/com.test.w9/notes/a.json"
	if key != want {
		t.Fatalf("ExtensionKey = %q, want %q", key, want)
	}
	if !strings.HasPrefix(key, ExtensionPrefix(testTenantID, "com.test.w9")) {
		t.Fatalf("ExtensionKey %q missing extension prefix", key)
	}
	// 大写 UUID 规范化为小写后再拼前缀
	upperKey, err := ExtensionKey(strings.ToUpper(testTenantID), "com.test.w9", "notes/a.json")
	if err != nil {
		t.Fatalf("ExtensionKey uppercase tenant: %v", err)
	}
	if upperKey != want {
		t.Fatalf("ExtensionKey uppercase tenant = %q, want %q", upperKey, want)
	}
}

func TestExtensionKeyRejectsUnsafeSegments(t *testing.T) {
	cases := []struct {
		name     string
		tenantID string
		pluginID string
		objName  string
	}{
		{"empty tenant", "", "com.test.w9", "a.txt"},
		{"non uuid tenant", "not-a-uuid", "com.test.w9", "a.txt"},
		{"traversal tenant", "../x", "com.test.w9", "a.txt"},
		{"empty plugin", testTenantID, "", "a.txt"},
		{"uppercase plugin", testTenantID, "Com.Test.W9", "a.txt"},
		{"double dot plugin", testTenantID, "com..test", "a.txt"},
		{"slash plugin", testTenantID, "com/test", "a.txt"},
		{"space plugin", testTenantID, "com.test w9", "a.txt"},
		{"leading dot plugin", testTenantID, ".com.test", "a.txt"},
		{"too long plugin", testTenantID, strings.Repeat("a", 129), "a.txt"},
		{"empty name", testTenantID, "com.test.w9", ""},
		{"traversal name", testTenantID, "com.test.w9", "../x"},
		{"absolute name", testTenantID, "com.test.w9", "/x"},
		{"double slash name", testTenantID, "com.test.w9", "a//b"},
		{"backslash name", testTenantID, "com.test.w9", `a\b`},
		{"percent name", testTenantID, "com.test.w9", "%2e%2e/x"},
		{"dot segment name", testTenantID, "com.test.w9", "a/./b"},
		{"trailing slash name", testTenantID, "com.test.w9", "a/b/"},
		{"too long name", testTenantID, "com.test.w9", strings.Repeat("a", MaxKeyLength)},
	}
	for _, tc := range cases {
		key, err := ExtensionKey(tc.tenantID, tc.pluginID, tc.objName)
		if !errors.Is(err, ErrInvalidKey) {
			t.Errorf("%s: ExtensionKey(%q, %q, %q) = (%q, %v), want ErrInvalidKey", tc.name, tc.tenantID, tc.pluginID, tc.objName, key, err)
		}
	}
}
