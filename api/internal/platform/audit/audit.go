// Package audit 实现审计日志写入（platform.audit_logs）。
package audit

import (
	"context"
	"encoding/json"

	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/ids"
)

// Actor 类型常量。
const (
	ActorAdmin    = "admin"
	ActorCustomer = "customer"
	ActorPlugin   = "plugin"
	ActorSystem   = "system"
)

// Entry 审计条目。
type Entry struct {
	TenantID     string
	ActorType    string
	ActorID      string
	Action       string
	ResourceType string
	ResourceID   string
	Before       any
	After        any
	RequestID    string
	IP           string
}

// Write 写入审计日志（使用上下文中的事务，与业务写同事务提交）。
func Write(ctx context.Context, d *db.DB, e Entry) error {
	if e.ActorType == "" {
		e.ActorType = ActorSystem
	}
	toJSON := func(v any) (any, error) {
		if v == nil {
			return nil, nil
		}
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		return string(b), nil
	}
	before, err := toJSON(e.Before)
	if err != nil {
		return err
	}
	after, err := toJSON(e.After)
	if err != nil {
		return err
	}
	var actorID, resourceID, requestID, ip any
	if e.ActorID != "" {
		actorID = e.ActorID
	}
	if e.ResourceID != "" {
		resourceID = e.ResourceID
	}
	if e.RequestID != "" {
		requestID = e.RequestID
	}
	if e.IP != "" {
		ip = e.IP
	}
	_, err = d.Q(ctx).Exec(ctx, `
		INSERT INTO platform.audit_logs (id, tenant_id, actor_type, actor_id, action, resource_type, resource_id, before_summary, after_summary, request_id, ip)
		VALUES ($1::uuid, $2::uuid, $3, $4::uuid, $5, $6, $7, $8::jsonb, $9::jsonb, $10, $11)`,
		ids.New(), e.TenantID, e.ActorType, actorID, e.Action, e.ResourceType, resourceID, before, after, requestID, ip)
	return err
}
