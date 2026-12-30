// Package outbox 实现本地事务 Outbox 写入（platform.outbox）。
package outbox

import (
	"context"
	"encoding/json"

	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/ids"
)

// Event 领域事件信封（字段与 contracts/events/envelope.schema.json 对齐）。
type Event struct {
	ID             string         `json:"id"`
	Type           string         `json:"type"`
	Version        int            `json:"version"`
	TenantID       string         `json:"tenant_id"`
	OccurredAt     string         `json:"occurred_at"`
	AggregateType  string         `json:"aggregate_type"`
	AggregateID    string         `json:"aggregate_id"`
	IdempotencyKey string         `json:"idempotency_key"`
	Data           map[string]any `json:"data"`
}

// EnqueueInput 写入 Outbox 的入参。
type EnqueueInput struct {
	TenantID      string
	AggregateType string
	AggregateID   string
	EventType     string
	EventVersion  int
	Payload       map[string]any
	Headers       map[string]string
}

// Enqueue 在当前事务（或连接池）中写入 Outbox 记录，返回事件 ID。
func Enqueue(ctx context.Context, d *db.DB, in EnqueueInput) (string, error) {
	id := ids.New()
	if in.EventVersion == 0 {
		in.EventVersion = 1
	}
	payload := in.Payload
	if payload == nil {
		payload = map[string]any{}
	}
	pb, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	headers := in.Headers
	if headers == nil {
		headers = map[string]string{}
	}
	hb, err := json.Marshal(headers)
	if err != nil {
		return "", err
	}
	_, err = d.Q(ctx).Exec(ctx, `
		INSERT INTO platform.outbox (id, tenant_id, aggregate_type, aggregate_id, event_type, event_version, payload, headers)
		VALUES ($1::uuid, $2::uuid, $3, $4::uuid, $5, $6, $7::jsonb, $8::jsonb)`,
		id, in.TenantID, in.AggregateType, in.AggregateID, in.EventType, in.EventVersion, string(pb), string(hb))
	if err != nil {
		return "", err
	}
	return id, nil
}
