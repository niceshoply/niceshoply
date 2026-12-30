// spec: UC-AUTH-001, UC-AUTH-004
package secure

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestEd25519TokenSignVerifyAndExpiry(t *testing.T) {
	signer, err := GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	tok, err := signer.Sign(map[string]any{"sub": "user-1", "exp": now.Add(time.Minute).Unix(), "iat": now.Unix()})
	if err != nil {
		t.Fatal(err)
	}
	claims, err := signer.Verify(tok, now)
	if err != nil || claims["sub"] != "user-1" {
		t.Fatalf("verify failed: %v %v", claims, err)
	}
	// 过期令牌必须返回 ErrTokenExpired，供上层映射 AUTH_TOKEN_EXPIRED
	if _, err := signer.Verify(tok, now.Add(2*time.Minute)); !errors.Is(err, ErrTokenExpired) {
		t.Fatalf("expected ErrTokenExpired, got %v", err)
	}
	// 篡改载荷（换 subject）必须拒绝
	parts := strings.Split(tok, ".")
	if _, err := signer.Verify(parts[0]+"."+parts[1]+"x."+parts[2], now); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("tampered token not rejected: %v", err)
	}
	// 其他密钥签发的令牌必须拒绝
	other, _ := GenerateSigner()
	if _, err := other.Verify(tok, now); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("foreign signer accepted: %v", err)
	}
	// 种子可复现同一密钥
	restored, err := SignerFromSeed(signer.Seed())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restored.Verify(tok, now); err != nil {
		t.Fatalf("restored signer cannot verify: %v", err)
	}
}

func TestPKCEVerifyS256(t *testing.T) {
	verifier := strings.Repeat("a", 64)
	challenge := PKCEChallenge(verifier)
	if len(challenge) != 43 {
		t.Fatalf("unexpected challenge length %d", len(challenge))
	}
	if !VerifyPKCE(verifier, challenge, "S256") {
		t.Fatal("valid PKCE verifier rejected")
	}
	if VerifyPKCE(verifier+"x", challenge, "S256") {
		t.Fatal("wrong verifier accepted")
	}
	if VerifyPKCE(verifier, challenge, "plain") {
		t.Fatal("plain method must not be accepted")
	}
	if VerifyPKCE("short", PKCEChallenge("short"), "S256") {
		t.Fatal("too-short verifier accepted")
	}
}
