// spec: UC-EXT-002, UC-EXT-003, UC-EXT-004, UC-EXT-005, UC-EXT-006
package domain

import (
	"strings"
	"testing"
	"time"
)

func TestCanTransition(t *testing.T) {
	allowed := [][2]string{
		{StatusInstalled, StatusEnabled},
		{StatusInstalled, StatusUninstalled},
		{StatusEnabled, StatusDisabled},
		{StatusEnabled, StatusUninstalled},
		{StatusDisabled, StatusEnabled},
		{StatusDisabled, StatusUninstalled},
	}
	for _, p := range allowed {
		if !CanTransition(p[0], p[1]) {
			t.Errorf("expected transition %s -> %s allowed", p[0], p[1])
		}
	}
	rejected := [][2]string{
		{StatusInstalled, StatusDisabled},
		{StatusEnabled, StatusEnabled},
		{StatusDisabled, StatusDisabled},
		{StatusUninstalled, StatusEnabled},
		{StatusUninstalled, StatusDisabled},
		{StatusUninstalled, StatusUninstalled},
		{StatusDiscovered, StatusEnabled},
		{StatusEnabled, StatusInstalled},
		{StatusUpgrading, StatusEnabled},
		{"unknown", StatusEnabled},
	}
	for _, p := range rejected {
		if CanTransition(p[0], p[1]) {
			t.Errorf("expected transition %s -> %s rejected", p[0], p[1])
		}
	}
	if !IsActiveStatus(StatusEnabled) {
		t.Errorf("enabled must be active status")
	}
	for _, s := range []string{StatusInstalled, StatusDisabled, StatusUninstalled, StatusDiscovered} {
		if IsActiveStatus(s) {
			t.Errorf("status %s must not be active", s)
		}
	}
}

func TestValidStatus(t *testing.T) {
	for _, s := range []string{"discovered", "installed", "enabled", "disabled", "upgrading", "uninstalled"} {
		if !ValidStatus(s) {
			t.Errorf("expected valid status %q", s)
		}
	}
	for _, s := range []string{"", "active", "ENABLED", "deleted"} {
		if ValidStatus(s) {
			t.Errorf("expected invalid status %q", s)
		}
	}
}

func TestParseScopesJoinAndSubset(t *testing.T) {
	scopes := ParseScopes("  storage:kv   orders:read storage:kv ")
	if len(scopes) != 2 || scopes[0] != "storage:kv" || scopes[1] != "orders:read" {
		t.Fatalf("unexpected parsed scopes: %#v", scopes)
	}
	if got := JoinScopes(scopes); got != "storage:kv orders:read" {
		t.Fatalf("unexpected joined scopes: %q", got)
	}
	if len(ParseScopes("   ")) != 0 {
		t.Fatalf("expected empty scopes for blank string")
	}
	if !HasScope(scopes, "storage:kv") || HasScope(scopes, "storage:records") {
		t.Fatalf("HasScope mismatch")
	}
	if missing, ok := ScopesSubset([]string{"storage:kv"}, scopes); !ok || missing != "" {
		t.Fatalf("expected subset, got missing=%q ok=%v", missing, ok)
	}
	if missing, ok := ScopesSubset([]string{"storage:kv", "storage:records"}, scopes); ok || missing != "storage:records" {
		t.Fatalf("expected missing storage:records, got missing=%q ok=%v", missing, ok)
	}
}

func TestPKCES256(t *testing.T) {
	// RFC 7636 Appendix B 测试向量。
	verifier := "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	challenge := "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
	if !VerifyPKCES256(verifier, challenge) {
		t.Fatalf("expected RFC 7636 vector to verify")
	}
	if VerifyPKCES256(verifier, challenge+"x") {
		t.Fatalf("expected tampered challenge to fail")
	}
	if VerifyPKCES256("short", challenge) {
		t.Fatalf("expected short verifier to fail")
	}
	if VerifyPKCES256(verifier, "") {
		t.Fatalf("expected empty challenge to fail")
	}
	if VerifyPKCES256("", challenge) {
		t.Fatalf("expected empty verifier to fail")
	}
	// 非法字符（空格/斜杠）应被拒绝。
	if VerifyPKCES256(strings.Repeat("a", 42)+" ", challenge) {
		t.Fatalf("expected verifier with invalid character to fail")
	}
}

func TestValidateCodeChallengeOnlyS256(t *testing.T) {
	validChallenge := "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
	if err := ValidateCodeChallenge("S256", validChallenge); err != nil {
		t.Fatalf("expected S256 challenge accepted: %v", err)
	}
	if err := ValidateCodeChallenge("plain", validChallenge); err == nil {
		t.Fatalf("expected plain method rejected")
	}
	if err := ValidateCodeChallenge("", validChallenge); err == nil {
		t.Fatalf("expected empty method rejected")
	}
	if err := ValidateCodeChallenge("S256", "too-short"); err == nil {
		t.Fatalf("expected short challenge rejected")
	}
	if err := ValidateCodeChallenge("S256", strings.Repeat("a", 43)+"!"); err == nil {
		t.Fatalf("expected invalid character in challenge rejected")
	}
}

func TestTokenGenerationAndHash(t *testing.T) {
	code := GenerateAuthCode()
	access := GenerateAccessToken()
	refresh := GenerateRefreshToken()

	if !strings.HasPrefix(code, PrefixAuthCode) || len(code) != len(PrefixAuthCode)+64 {
		t.Fatalf("unexpected auth code shape: %q", code)
	}
	if !strings.HasPrefix(access, PrefixAccessToken) || len(access) != len(PrefixAccessToken)+64 {
		t.Fatalf("unexpected access token shape: %q", access)
	}
	if !strings.HasPrefix(refresh, PrefixRefreshToken) || len(refresh) != len(PrefixRefreshToken)+64 {
		t.Fatalf("unexpected refresh token shape: %q", refresh)
	}
	if code == GenerateAuthCode() || access == GenerateAccessToken() || refresh == GenerateRefreshToken() {
		t.Fatalf("tokens must be unique")
	}
	for _, s := range []string{code, access, refresh} {
		for _, c := range s[5:] {
			if !strings.ContainsRune("0123456789abcdef", c) {
				t.Fatalf("token contains non-hex char: %q", s)
			}
		}
	}
	// SHA-256("abc") 已知向量。
	if got := HashToken("abc"); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("unexpected sha256 hash: %s", got)
	}
	if HashToken(access) != HashToken(access) || HashToken(access) == HashToken(refresh) {
		t.Fatalf("hash must be deterministic and distinct")
	}
	if len(HashToken(access)) != 64 {
		t.Fatalf("hash must be 64 hex chars")
	}
}

func TestKVKeyValidation(t *testing.T) {
	valid := []string{"a", "session:123", "user_1.profile", "a-b:c_d.e", strings.Repeat("k", 200)}
	for _, k := range valid {
		if err := ValidateKVKey(k); err != nil {
			t.Errorf("expected valid key %q: %v", k, err)
		}
	}
	invalid := []string{"", strings.Repeat("k", 201), "has space", "slash/key", "key?x", "中文", "tab\tkey", "sem;colon"}
	for _, k := range invalid {
		if err := ValidateKVKey(k); err == nil {
			t.Errorf("expected invalid key %q", k)
		}
	}
}

func TestCollectionValidation(t *testing.T) {
	valid := []string{"notes", "order_items", "a", "a1234567890"}
	for _, c := range valid {
		if err := ValidateCollection(c); err != nil {
			t.Errorf("expected valid collection %q: %v", c, err)
		}
	}
	invalid := []string{"", "Notes", "1notes", "_notes", "notes-dash", strings.Repeat("a", 65), "notes/store"}
	for _, c := range invalid {
		if err := ValidateCollection(c); err == nil {
			t.Errorf("expected invalid collection %q", c)
		}
	}
}

func TestRedirectURIStateValidation(t *testing.T) {
	validURIs := []string{
		"https://app.example.com/oauth/callback",
		"https://app.example.com/cb?x=1",
		"http://localhost:3000/callback",
		"http://127.0.0.1:8080/callback",
	}
	for _, u := range validURIs {
		if err := ValidateRedirectURI(u); err != nil {
			t.Errorf("expected valid redirect uri %q: %v", u, err)
		}
	}
	invalidURIs := []string{
		"",
		"/relative/path",
		"http://app.example.com/callback",
		"javascript:alert(1)",
		"https://",
		"ftp://example.com/cb",
	}
	for _, u := range invalidURIs {
		if err := ValidateRedirectURI(u); err == nil {
			t.Errorf("expected invalid redirect uri %q", u)
		}
	}

	if err := ValidateState("abcdefgh"); err != nil {
		t.Errorf("expected 8-char state accepted: %v", err)
	}
	if err := ValidateState("short"); err == nil {
		t.Errorf("expected short state rejected")
	}
	if err := ValidateState(strings.Repeat("s", 201)); err == nil {
		t.Errorf("expected long state rejected")
	}
}

func TestCapabilityWhitelistAndQuotas(t *testing.T) {
	if len(AllowedCapabilities) != 15 {
		t.Fatalf("expected 15 allowed capabilities, got %d", len(AllowedCapabilities))
	}
	for _, c := range []string{"storage:kv", "storage:records", "orders:read"} {
		if !AllowedCapabilities[c] {
			t.Errorf("expected capability %q allowed", c)
		}
	}
	if !WasmCapabilities["checkout:fee"] || WasmCapabilities["storage:kv"] {
		t.Fatalf("unexpected wasm capability whitelist")
	}
	if KVMaxEntriesPerInstallation != 1000 || RecordsMaxPerCollection != 1000 {
		t.Fatalf("unexpected quota constants")
	}
	if KVMaxValueBytes != 64*1024 || RecordMaxDataBytes != 64*1024 {
		t.Fatalf("unexpected value size limits")
	}
	if AccessTokenTTL != 15*time.Minute || RefreshTokenTTL != 30*24*time.Hour || AuthCodeTTL != 5*time.Minute {
		t.Fatalf("unexpected token TTL constants")
	}
}
