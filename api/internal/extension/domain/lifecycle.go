package domain

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"niceshoply/api/internal/platform/ids"
)

// 生命周期状态（与 niceshoply-extension-api-v1.yaml Installation.status 一致）。
const (
	StatusDiscovered  = "discovered"
	StatusInstalled   = "installed"
	StatusEnabled     = "enabled"
	StatusDisabled    = "disabled"
	StatusUpgrading   = "upgrading"
	StatusUninstalled = "uninstalled"
)

// 管理端权限点（identity/domain 同步追加同名常量）。
const (
	PermExtensionInstall = "extensions:install"
	PermExtensionManage  = "extensions:manage"
)

// 数据 API scope。
const (
	ScopeStorageKV      = "storage:kv"
	ScopeStorageRecords = "storage:records"
)

// 扩展专属错误码（ErrorResponse.code）。
const (
	CodeQuotaExceeded     = "EXT_QUOTA_EXCEEDED"
	CodePluginDisabled    = "EXT_PLUGIN_DISABLED"
	CodeCollectionUnknown = "EXT_COLLECTION_UNKNOWN"
)

// 配额与 TTL 常量。
const (
	KVMaxKeyLen                 = 200
	KVMaxValueBytes             = 64 * 1024
	KVMaxEntriesPerInstallation = 1000
	RecordMaxDataBytes          = 64 * 1024
	RecordsMaxPerCollection     = 1000

	AccessTokenTTL  = 15 * time.Minute
	RefreshTokenTTL = 30 * 24 * time.Hour
	AuthCodeTTL     = 5 * time.Minute

	CurrentCoreVersion = "1.0.0"
)

// 不透明令牌前缀（用于区分扩展令牌与管理员 JWT，并便于日志脱敏）。
const (
	PrefixAuthCode     = "nsec_"
	PrefixAccessToken  = "nsat_"
	PrefixRefreshToken = "nsrt_"
)

var (
	// PluginIDPattern 反向域名小写 ID。
	PluginIDPattern = regexp.MustCompile(`^[a-z0-9]+(\.[a-z0-9-]+)+$`)
	// KVKeyPattern KV key 允许的字符集。
	KVKeyPattern = regexp.MustCompile(`^[A-Za-z0-9_.:-]+$`)
	// CollectionPattern Records collection 命名规则。
	CollectionPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	// CodeChallengePattern PKCE S256 code_challenge（base64url 无填充，43..128）。
	CodeChallengePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{43,128}$`)
	// CodeVerifierPattern PKCE code_verifier（unreserved 字符，43..128）。
	CodeVerifierPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)
)

// AllowedCapabilities 允许的 capability/scope 白名单（与 plugin.schema.json 顶层 enum 一致）。
var AllowedCapabilities = map[string]bool{
	"catalog:read":         true,
	"orders:read":          true,
	"orders:notes.write":   true,
	"inventory:read":       true,
	"checkout:fee":         true,
	"payment:provider":     true,
	"shipping:provider":    true,
	"notification:channel": true,
	"admin:slot":           true,
	"network:connector":    true,
	"webhooks:subscribe":   true,
	"storage:kv":           true,
	"storage:records":      true,
	"storage:object":       true,
	"theme:extension":      true,
}

// WasmCapabilities wasm runtime 允许的 capabilities（plugin.schema.json allOf 与顶层 enum 的交集）。
var WasmCapabilities = map[string]bool{
	"checkout:fee":      true,
	"payment:provider":  true,
	"shipping:provider": true,
	"catalog:read":      true,
}

// HookNames 允许的同步 Hook 名。
var HookNames = map[string]bool{
	"checkout.fee":       true,
	"discount.calculate": true,
	"shipping.rate":      true,
	"cart.validate":      true,
	"payment.filter":     true,
}

// ValidStatus 判断状态是否属于契约枚举。
func ValidStatus(s string) bool {
	switch s {
	case StatusDiscovered, StatusInstalled, StatusEnabled, StatusDisabled, StatusUpgrading, StatusUninstalled:
		return true
	}
	return false
}

// CanTransition 判断状态迁移是否合法：
//
//	installed → enabled | uninstalled
//	enabled   → disabled | uninstalled
//	disabled  → enabled | uninstalled
//	uninstalled 为终态（重新安装复用记录由 Install 显式处理，不视为迁移）
func CanTransition(from, to string) bool {
	switch to {
	case StatusEnabled:
		return from == StatusInstalled || from == StatusDisabled
	case StatusDisabled:
		return from == StatusEnabled
	case StatusUninstalled:
		return from == StatusInstalled || from == StatusEnabled || from == StatusDisabled
	}
	return false
}

// IsActiveStatus 判断 installation 是否处于可调用扩展 API 的状态（仅 enabled）。
func IsActiveStatus(s string) bool { return s == StatusEnabled }

// ParseScopes 将空格分隔的 scope 串解析为去重后的有序列表（忽略空白）。
func ParseScopes(s string) []string {
	fields := strings.Fields(s)
	out := make([]string, 0, len(fields))
	seen := map[string]bool{}
	for _, f := range fields {
		if seen[f] {
			continue
		}
		seen[f] = true
		out = append(out, f)
	}
	return out
}

// JoinScopes 以单空格连接 scope 列表。
func JoinScopes(scopes []string) string { return strings.Join(scopes, " ") }

// HasScope 判断 scope 列表是否包含指定 scope。
func HasScope(scopes []string, scope string) bool {
	for _, s := range scopes {
		if s == scope {
			return true
		}
	}
	return false
}

// ScopesSubset 判断 sub 是否全部包含于 super；返回第一个缺失的 scope。
func ScopesSubset(sub, super []string) (string, bool) {
	for _, s := range sub {
		if !HasScope(super, s) {
			return s, false
		}
	}
	return "", true
}

// ValidateKVKey 校验 KV key（长度 1..200，字符集 [A-Za-z0-9_.:-]）。
func ValidateKVKey(key string) error {
	if len(key) < 1 || len(key) > KVMaxKeyLen {
		return fmt.Errorf("key length must be 1-%d", KVMaxKeyLen)
	}
	if !KVKeyPattern.MatchString(key) {
		return fmt.Errorf("key contains invalid characters")
	}
	return nil
}

// ValidateCollection 校验 Records collection 命名。
func ValidateCollection(collection string) error {
	if !CollectionPattern.MatchString(collection) {
		return fmt.Errorf("collection must match ^[a-z][a-z0-9_]{0,63}$")
	}
	return nil
}

// ValidateRedirectURI 校验 OAuth redirect_uri：必须为绝对 URI；非 localhost 必须 https。
func ValidateRedirectURI(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Host == "" {
		return fmt.Errorf("must be an absolute URI")
	}
	if u.Scheme == "https" {
		return nil
	}
	host := strings.ToLower(u.Hostname())
	if u.Scheme == "http" && (host == "localhost" || host == "127.0.0.1" || host == "::1") {
		return nil
	}
	return fmt.Errorf("must use https (http allowed only for localhost)")
}

// ValidateState 校验 OAuth state（8..200 字符）。
func ValidateState(state string) error {
	if len(state) < 8 || len(state) > 200 {
		return fmt.Errorf("state length must be 8-200")
	}
	return nil
}

// ValidateCodeChallenge 校验 PKCE 参数（仅支持 S256）。
func ValidateCodeChallenge(method, challenge string) error {
	if method != "S256" {
		return fmt.Errorf("unsupported code_challenge_method: only S256 is supported")
	}
	if !CodeChallengePattern.MatchString(challenge) {
		return fmt.Errorf("code_challenge must be 43-128 base64url characters")
	}
	return nil
}

// VerifyPKCES256 校验 PKCE：S256(verifier) == challenge。
func VerifyPKCES256(verifier, challenge string) bool {
	if !CodeVerifierPattern.MatchString(verifier) || challenge == "" {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:]) == challenge
}

// GenerateAuthCode 生成一次性授权码（32 字节随机，前缀 nsec_）。
func GenerateAuthCode() string { return PrefixAuthCode + ids.RandomToken(32) }

// GenerateAccessToken 生成 access token（32 字节随机，前缀 nsat_）。
func GenerateAccessToken() string { return PrefixAccessToken + ids.RandomToken(32) }

// GenerateRefreshToken 生成 refresh token（32 字节随机，前缀 nsrt_）。
func GenerateRefreshToken() string { return PrefixRefreshToken + ids.RandomToken(32) }

// HashToken 返回令牌/授权码的 SHA-256 十六进制摘要（数据库只存 hash）。
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
