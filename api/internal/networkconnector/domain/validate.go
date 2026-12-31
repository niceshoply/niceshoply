package domain

import (
	"errors"
	"net/url"
	"strings"
	"unicode/utf8"

	"niceshoply/api/internal/platform/apperr"
)

// 错误哨兵：由 app 层映射为对外错误码/HTTP 状态码。
var (
	ErrDisabled           = errors.New("network connector disabled")
	ErrConflictState      = errors.New("network connector conflict state")
	ErrNetworkUnavailable = errors.New("network unavailable")
	ErrSecretKeyMissing   = errors.New("network connector secret key not configured")
	ErrNodeRevoked        = errors.New("node revoked by network")
)

// ConnectInput 为管理端 connect 请求输入。
type ConnectInput struct {
	NetworkBaseURL string
	BindingCode    string
	NodeName       string
	OfficialDomain string
}

// ValidateConnectInput 校验并规范化 connect 输入；错误按契约映射为 400 VALIDATION_FAILED（details 标明字段）。
// 规则：network_base_url 仅允许 https；binding_code 1..128；node_name 1..120；
// official_domain 省略时从 STOREFRONT_PUBLIC_URL 的主机名推导（要求可推导出合法域名，否则需显式提供）。
func ValidateConnectInput(in ConnectInput, storefrontPublicURL string) (ConnectInput, error) {
	out := ConnectInput{
		NetworkBaseURL: strings.TrimSpace(in.NetworkBaseURL),
		BindingCode:    strings.TrimSpace(in.BindingCode),
		NodeName:       strings.TrimSpace(in.NodeName),
		OfficialDomain: strings.ToLower(strings.TrimSpace(in.OfficialDomain)),
	}
	if out.NetworkBaseURL == "" {
		return out, apperr.Validation("network_base_url", "required")
	}
	u, err := url.Parse(out.NetworkBaseURL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return out, apperr.Validation("network_base_url", "must be an https URL without userinfo/query/fragment")
	}
	if u.Path != "" && u.Path != "/" {
		return out, apperr.Validation("network_base_url", "must not contain a path")
	}
	if len(out.NetworkBaseURL) > 2048 {
		return out, apperr.Validation("network_base_url", "too long")
	}
	out.NetworkBaseURL = strings.TrimRight(out.NetworkBaseURL, "/")

	if out.BindingCode == "" {
		return out, apperr.Validation("binding_code", "required")
	}
	if utf8.RuneCountInString(out.BindingCode) > 128 {
		return out, apperr.Validation("binding_code", "too long")
	}
	if out.NodeName == "" {
		return out, apperr.Validation("node_name", "required")
	}
	if utf8.RuneCountInString(out.NodeName) > 120 {
		return out, apperr.Validation("node_name", "too long")
	}
	if out.OfficialDomain == "" {
		derived, err := DeriveOfficialDomain(storefrontPublicURL)
		if err != nil {
			return out, apperr.Validation("official_domain", "required (cannot derive from STOREFRONT_PUBLIC_URL: set an https STOREFRONT_PUBLIC_URL with a public hostname or pass official_domain)")
		}
		out.OfficialDomain = derived
	}
	if len(out.OfficialDomain) > 253 || !OfficialDomainPattern.MatchString(out.OfficialDomain) {
		return out, apperr.Validation("official_domain", "must be a lowercase hostname (no scheme or path)")
	}
	return out, nil
}

// DeriveOfficialDomain 从站点公开地址推导 official_domain（主机名小写）；要求带协议且主机名可命中官方域名规则。
func DeriveOfficialDomain(storefrontPublicURL string) (string, error) {
	raw := strings.TrimSpace(storefrontPublicURL)
	if raw == "" {
		return "", errors.New("empty storefront public url")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Hostname() == "" {
		return "", errors.New("invalid storefront public url")
	}
	host := strings.ToLower(u.Hostname())
	if !OfficialDomainPattern.MatchString(host) {
		return "", errors.New("storefront host is not a public domain")
	}
	return host, nil
}

// ValidateNodeURL 返回可用于 NodeRegisterRequest.node_url 的站点公开地址（仅 https，否则返回空串省略）。
func ValidateNodeURL(storefrontPublicURL string) string {
	raw := strings.TrimRight(strings.TrimSpace(storefrontPublicURL), "/")
	if len(raw) == 0 || len(raw) > 2048 {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return ""
	}
	return raw
}
