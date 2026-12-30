package secure

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// JWT 错误。
var (
	ErrTokenInvalid = errors.New("token invalid")
	ErrTokenExpired = errors.New("token expired")
)

// Signer 使用 Ed25519 签发/校验 JWT（alg=EdDSA，OIDC 兼容，公钥可发布为 JWKS）。
type Signer struct {
	Private ed25519.PrivateKey
	Public  ed25519.PublicKey
	KID     string
}

// NewSigner 由私钥种子构造 Signer。
func NewSigner(priv ed25519.PrivateKey, kid string) *Signer {
	pub := priv.Public().(ed25519.PublicKey)
	return &Signer{Private: priv, Public: pub, KID: kid}
}

// GenerateSigner 生成新的 Ed25519 密钥对。
func GenerateSigner() (*Signer, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	kidSum := sha256.Sum256(pub)
	return &Signer{Private: priv, Public: pub, KID: hex.EncodeToString(kidSum[:8])}, nil
}

// SignerFromSeed 由 32 字节种子构造 Signer。
func SignerFromSeed(seed []byte) (*Signer, error) {
	if len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("invalid ed25519 seed length %d", len(seed))
	}
	priv := ed25519.NewKeyFromSeed(seed)
	kidSum := sha256.Sum256(priv.Public().(ed25519.PublicKey))
	return &Signer{Private: priv, Public: priv.Public().(ed25519.PublicKey), KID: hex.EncodeToString(kidSum[:8])}, nil
}

// Seed 返回私钥种子（32 字节），用于持久化。
func (s *Signer) Seed() []byte { return s.Private.Seed() }

// JWK 返回公钥 JWK（RFC 8037 OKP/Ed25519）。
func (s *Signer) JWK() map[string]any {
	return map[string]any{
		"kty": "OKP",
		"crv": "Ed25519",
		"x":   base64.RawURLEncoding.EncodeToString(s.Public),
		"kid": s.KID,
		"use": "sig",
		"alg": "EdDSA",
	}
}

var b64 = base64.RawURLEncoding

// Sign 签发 JWT。
func (s *Signer) Sign(claims map[string]any) (string, error) {
	header := map[string]any{"alg": "EdDSA", "typ": "JWT", "kid": s.KID}
	hb, err := json.Marshal(header)
	if err != nil {
		return "", err
	}
	cb, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signingInput := b64.EncodeToString(hb) + "." + b64.EncodeToString(cb)
	sig := ed25519.Sign(s.Private, []byte(signingInput))
	return signingInput + "." + b64.EncodeToString(sig), nil
}

// Verify 校验 JWT 签名与 exp，返回 claims。
func (s *Signer) Verify(token string, now time.Time) (map[string]any, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, ErrTokenInvalid
	}
	hb, err := b64.DecodeString(parts[0])
	if err != nil {
		return nil, ErrTokenInvalid
	}
	var header struct {
		Alg string `json:"alg"`
		KID string `json:"kid"`
	}
	if err := json.Unmarshal(hb, &header); err != nil || header.Alg != "EdDSA" || header.KID != s.KID {
		return nil, ErrTokenInvalid
	}
	sig, err := b64.DecodeString(parts[2])
	if err != nil || len(sig) != ed25519.SignatureSize {
		return nil, ErrTokenInvalid
	}
	if !ed25519.Verify(s.Public, []byte(parts[0]+"."+parts[1]), sig) {
		return nil, ErrTokenInvalid
	}
	cb, err := b64.DecodeString(parts[1])
	if err != nil {
		return nil, ErrTokenInvalid
	}
	var claims map[string]any
	if err := json.Unmarshal(cb, &claims); err != nil {
		return nil, ErrTokenInvalid
	}
	if exp, ok := claims["exp"].(float64); ok {
		if now.Unix() >= int64(exp) {
			return nil, ErrTokenExpired
		}
	} else {
		return nil, ErrTokenInvalid
	}
	return claims, nil
}

// PKCEChallenge 计算 S256 challenge。
func PKCEChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return b64.EncodeToString(sum[:])
}

// VerifyPKCE 校验 PKCE（仅支持 S256）。
func VerifyPKCE(verifier, challenge, method string) bool {
	if method != "S256" || verifier == "" || challenge == "" || len(verifier) < 43 || len(verifier) > 128 {
		return false
	}
	return PKCEChallenge(verifier) == challenge
}
