// Package domain 定义身份域的纯规则：RBAC 角色权限、实体、令牌声明。
package domain

import (
	"sort"
	"time"
)

// 权限码（RBAC）。
const (
	PermFlagsWrite     = "platform:flags.write"
	PermCatalogWrite   = "catalog:product.write"
	PermCategoryWrite  = "catalog:category.write"
	PermAttributeWrite = "catalog:attribute.write"
	PermInventoryWrite = "inventory:write"
	PermOrderRead      = "order:read"
	PermOrderWrite     = "order:write"
	PermOrderRefund    = "order:refund"
	PermAuditRead      = "audit:read"
	PermWebhookReplay  = "webhook:replay"

	// 扩展宿主权限点（由 extension 模块使用；super_admin 默认拥有全部权限）。
	PermExtensionInstall = "extensions:install"
	PermExtensionManage  = "extensions:manage"

	// 主题管理权限点（由 theme 模块使用；super_admin 默认拥有全部权限）。
	PermThemeManage = "themes:manage"

	// Network Connector 管理权限点（由 networkconnector 模块使用；super_admin 默认拥有全部权限）。
	PermNetworkConnectorManage = "network-connector:manage"
)

// SystemRoles 系统内置角色 → 权限。super_admin 拥有全部权限（"*"）。
var SystemRoles = map[string][]string{
	"super_admin":     {"*"},
	"catalog_manager": {PermCatalogWrite, PermCategoryWrite, PermAttributeWrite, PermInventoryWrite},
	"order_manager":   {PermOrderRead, PermOrderWrite, PermOrderRefund, PermWebhookReplay},
	"support":         {PermOrderRead, PermOrderRefund},
	"auditor":         {PermAuditRead, PermOrderRead},
	"flag_admin":      {PermFlagsWrite, PermAuditRead},
}

// PermissionsForRoles 汇总角色权限（去重排序）。
func PermissionsForRoles(roles []string, rolePerms map[string][]string) []string {
	set := map[string]bool{}
	for _, r := range roles {
		perms, ok := rolePerms[r]
		if !ok {
			perms = SystemRoles[r]
		}
		for _, p := range perms {
			set[p] = true
		}
	}
	out := make([]string, 0, len(set))
	for p := range set {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// HasPermission 判断权限集合是否满足要求（super_admin 角色直接通过）。
func HasPermission(roles, perms []string, required string) bool {
	for _, r := range roles {
		if r == "super_admin" {
			return true
		}
	}
	for _, p := range perms {
		if p == required || p == "*" {
			return true
		}
	}
	return false
}

// Customer 会员实体。
type Customer struct {
	ID            string
	Email         string
	PasswordHash  string
	Name          string
	Phone         *string
	Locale        string
	Currency      string
	Status        string
	EmailVerified bool
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// IsActive 是否可登录。
func (c Customer) IsActive() bool { return c.Status == "active" }

// AdminUser 管理员实体（含角色与权限）。
type AdminUser struct {
	ID           string
	Email        string
	PasswordHash string
	Name         string
	IsActive     bool
	Roles        []string
	Permissions  []string
}

// OAuthClient OIDC 客户端。
type OAuthClient struct {
	ClientID     string
	Name         string
	RedirectURIs []string
	Scopes       []string
	IsPublic     bool
}

// HasRedirectURI 精确匹配回调地址。
func (c OAuthClient) HasRedirectURI(uri string) bool {
	for _, u := range c.RedirectURIs {
		if u == uri {
			return true
		}
	}
	return false
}

// AllowsScopes 请求 scope 是否为客户端允许 scope 的子集。
func (c OAuthClient) AllowsScopes(req []string) bool {
	for _, s := range req {
		ok := false
		for _, a := range c.Scopes {
			if a == s {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

// TokenPair 令牌对。
type TokenPair struct {
	AccessToken  string
	IDToken      string
	RefreshToken string
	Scope        string
	ExpiresIn    int
	TokenType    string
}

// AdminProfile 管理员资料。
type AdminProfile struct {
	ID          string
	Email       string
	Name        string
	Roles       []string
	Permissions []string
}

// DefaultScopes 会员令牌默认 scope。
var DefaultScopes = []string{"openid", "profile", "email"}

// ValidGrantScopes 允许签发的 scope 白名单。
var ValidGrantScopes = map[string]bool{"openid": true, "profile": true, "email": true, "offline_access": true}

// NormalizeScopes 过滤未知 scope。
func NormalizeScopes(scopes []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range scopes {
		if ValidGrantScopes[s] && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// JoinScopes 用空格拼接 scope。
func JoinScopes(scopes []string) string {
	out := ""
	for i, s := range scopes {
		if i > 0 {
			out += " "
		}
		out += s
	}
	return out
}
