package objstore

import (
	"fmt"
	"strings"

	"niceshoply/api/internal/platform/ids"
)

// TenantPrefix 返回租户对象前缀 t/{tenant_id}/（ADR-012）。不做校验，调用方需保证 tenantID 合法；
// 租户作用域方法内部会先用 ids.Normalize 校验租户 ID。
func TenantPrefix(tenantID string) string {
	return "t/" + tenantID + "/"
}

// ExtensionPrefix 返回扩展对象前缀 t/{tenant_id}/extensions/{plugin_id}/（ADR-013）。
func ExtensionPrefix(tenantID, pluginID string) string {
	return TenantPrefix(tenantID) + "extensions/" + pluginID + "/"
}

// ExtensionKey 生成扩展命名空间下的完整对象 key 并校验：
// 租户 ID 必须为 UUID（规范化为小写）、pluginID 必须为合法小写标识、name 经 ValidateKey 校验，
// 结果必须位于 t/{tenant_id}/extensions/{plugin_id}/ 之下。任何非法输入返回 ErrInvalidKey。
func ExtensionKey(tenantID, pluginID, name string) (string, error) {
	tid := ids.Normalize(tenantID)
	if tid == "" {
		return "", fmt.Errorf("%w: tenant id is not a valid uuid", ErrInvalidKey)
	}
	if err := validatePluginID(pluginID); err != nil {
		return "", err
	}
	if name == "" {
		return "", fmt.Errorf("%w: empty object name", ErrInvalidKey)
	}
	key := ExtensionPrefix(tid, pluginID) + name
	if err := ValidateKey(key); err != nil {
		return "", err
	}
	return key, nil
}

// ValidateKey 校验对象 key 的结构安全性（不含租户前缀归属判断，租户作用域由 Store 方法强制）：
//   - 非空、长度不超过 MaxKeyLength；
//   - 非绝对路径（不得以 / 开头）、不得以 / 结尾；
//   - 只允许字母、数字、'-'、'_'、'.' 与 '/'；明确拒绝反斜杠、百分号编码（如 %2e%2e）、控制字符与其他字符；
//   - 不得出现空段（重复斜杠 //）以及 "." / ".." 路径段。
//
// 任何不满足返回包裹 ErrInvalidKey 的错误。
func ValidateKey(key string) error {
	if key == "" {
		return fmt.Errorf("%w: empty key", ErrInvalidKey)
	}
	if len(key) > MaxKeyLength {
		return fmt.Errorf("%w: key exceeds %d bytes", ErrInvalidKey, MaxKeyLength)
	}
	if strings.HasPrefix(key, "/") {
		return fmt.Errorf("%w: absolute key not allowed", ErrInvalidKey)
	}
	if strings.HasSuffix(key, "/") {
		return fmt.Errorf("%w: trailing slash not allowed", ErrInvalidKey)
	}
	return validateSegments(key)
}

// validateSegments 校验以 "/" 分隔的路径段（允许不含首尾斜杠检查的 List 前缀基础部分）。
func validateSegments(s string) error {
	if s == "" {
		return fmt.Errorf("%w: empty key", ErrInvalidKey)
	}
	if strings.HasPrefix(s, "/") {
		return fmt.Errorf("%w: absolute key not allowed", ErrInvalidKey)
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '.', c == '/':
		case c == '\\':
			return fmt.Errorf("%w: backslash not allowed", ErrInvalidKey)
		case c == '%':
			return fmt.Errorf("%w: percent-encoding not allowed", ErrInvalidKey)
		case c < 0x20 || c == 0x7f:
			return fmt.Errorf("%w: control character not allowed", ErrInvalidKey)
		default:
			return fmt.Errorf("%w: unsupported character", ErrInvalidKey)
		}
	}
	for _, seg := range strings.Split(s, "/") {
		if seg == "" {
			return fmt.Errorf("%w: empty path segment", ErrInvalidKey)
		}
		if seg == "." || seg == ".." {
			return fmt.Errorf("%w: dot segment not allowed", ErrInvalidKey)
		}
	}
	return nil
}

// validatePluginID 校验插件 ID：反向域名小写标识（允许字母、数字、'.'、'-'、'_'），
// 以字母或数字开头，长度 1..128，不得包含 ".."。
func validatePluginID(pluginID string) error {
	if pluginID == "" || len(pluginID) > 128 {
		return fmt.Errorf("%w: invalid plugin id", ErrInvalidKey)
	}
	first := pluginID[0]
	if !(first >= 'a' && first <= 'z') && !(first >= '0' && first <= '9') {
		return fmt.Errorf("%w: invalid plugin id", ErrInvalidKey)
	}
	for i := 0; i < len(pluginID); i++ {
		c := pluginID[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' || c == '-' || c == '_' {
			continue
		}
		return fmt.Errorf("%w: invalid plugin id", ErrInvalidKey)
	}
	if strings.Contains(pluginID, "..") {
		return fmt.Errorf("%w: invalid plugin id", ErrInvalidKey)
	}
	return nil
}
