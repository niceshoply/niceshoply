// Package tenant 提供租户上下文。所有业务表/查询/缓存/事件必须携带 tenant_id（ADR-012）。
package tenant

import (
	"context"
	"fmt"
)

// DefaultTenantID 首期单租户默认常量（contracts/CONVENTIONS.md）。对外 API 不暴露 tenant_id。
const DefaultTenantID = "00000000-0000-7000-8000-000000000000"

type ctxKey struct{}

// WithTenant 将租户 ID 写入上下文。
func WithTenant(ctx context.Context, tenantID string) context.Context {
	return context.WithValue(ctx, ctxKey{}, tenantID)
}

// FromContext 读取租户 ID；不存在时返回 DefaultTenantID（首期单租户）。
func FromContext(ctx context.Context) string {
	if v, ok := ctx.Value(ctxKey{}).(string); ok && v != "" {
		return v
	}
	return DefaultTenantID
}

// ValidateID 校验租户 ID 为 UUID 文本（不校验版本）。
func ValidateID(id string) error {
	if len(id) != 36 {
		return fmt.Errorf("invalid tenant id")
	}
	return nil
}
