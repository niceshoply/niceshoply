// Package authctx 在请求上下文中携带已认证主体（会员/管理员）。
package authctx

import "context"

// 主体类型。
const (
	KindCustomer = "customer"
	KindAdmin    = "admin"
)

// Principal 已认证主体。
type Principal struct {
	Kind        string
	ID          string
	Email       string
	Name        string
	Scopes      []string
	Roles       []string
	Permissions []string
	ClientID    string
}

// HasPermission 判断管理员是否具备权限（super_admin 拥有全部权限）。
func (p Principal) HasPermission(perm string) bool {
	for _, r := range p.Roles {
		if r == "super_admin" {
			return true
		}
	}
	for _, x := range p.Permissions {
		if x == perm || x == "*" {
			return true
		}
	}
	return false
}

// HasScope 判断令牌是否包含指定 scope。
func (p Principal) HasScope(scope string) bool {
	for _, s := range p.Scopes {
		if s == scope || s == "*" {
			return true
		}
	}
	return false
}

type ctxKey struct{}

func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, ctxKey{}, p)
}

func FromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(ctxKey{}).(Principal)
	return p, ok
}
