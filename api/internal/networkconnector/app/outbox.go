package app

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"niceshoply/api/internal/networkconnector/domain"
	"niceshoply/api/internal/platform/ids"
)

// interestedOutboxEvents 本模块消费的商品目录/上下架相关 Outbox 事件类型。
var interestedOutboxEvents = []string{
	domain.EventTypeProductChanged,
	domain.EventTypeProductUnpublished,
	domain.EventTypeProductDeleted,
}

type outboxRow struct {
	ID          string
	AggregateID string
	EventType   string
	Payload     []byte
	CreatedAt   time.Time
}

type mappedEvent struct {
	Type       string
	Payload    []byte
	OccurredAt time.Time
}

// consumeOutbox 读取连接游标之后的新商品 Outbox 事件，映射为 Connector v1 事件写入 networkconnector.event_queue，
// 并推进连接游标（即使事件被跳过也推进，避免重复扫描饥饿）。event_id 直接使用 Outbox 事件 ID（UUIDv7）保证幂等。
func (s *Service) consumeOutbox(ctx context.Context, tenantID, connID string) (int, error) {
	var cursorAt time.Time
	var cursorID string
	err := s.D.Q(ctx).QueryRow(ctx, `
		SELECT outbox_cursor_at, outbox_cursor_id::text
		FROM networkconnector.connections
		WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, connID).Scan(&cursorAt, &cursorID)
	if err != nil {
		if isNoRowsErr(err) {
			return 0, nil
		}
		return 0, err
	}
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT o.id::text, o.aggregate_id::text, o.event_type, o.payload, o.created_at
		FROM platform.outbox o
		WHERE o.tenant_id = $1::uuid
		  AND o.event_type = ANY($2::text[])
		  AND (o.created_at, o.id) > ($3, $4::uuid)
		ORDER BY o.created_at, o.id
		LIMIT $5`, tenantID, interestedOutboxEvents, cursorAt, cursorID, 500)
	if err != nil {
		return 0, err
	}
	var events []outboxRow
	for rows.Next() {
		var e outboxRow
		if err := rows.Scan(&e.ID, &e.AggregateID, &e.EventType, &e.Payload, &e.CreatedAt); err != nil {
			rows.Close()
			return 0, err
		}
		events = append(events, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(events) == 0 {
		return 0, nil
	}

	type queuedEvent struct {
		eventID    string
		typ        string
		payload    []byte
		sequence   int64
		occurredAt time.Time
	}
	queued := make([]queuedEvent, 0, len(events))
	for _, e := range events {
		mapped, err := s.mapOutboxEvent(ctx, tenantID, e)
		if err != nil {
			return 0, err
		}
		if mapped == nil {
			continue
		}
		queued = append(queued, queuedEvent{
			eventID:    e.ID,
			typ:        mapped.Type,
			payload:    mapped.Payload,
			sequence:   domain.SequenceFor(mapped.OccurredAt),
			occurredAt: mapped.OccurredAt,
		})
	}
	last := events[len(events)-1]
	err = s.D.InTx(ctx, func(txctx context.Context) error {
		for _, q := range queued {
			if _, err := s.D.Q(txctx).Exec(txctx, `
				INSERT INTO networkconnector.event_queue
					(tenant_id, id, event_id, type, payload_json, sequence, occurred_at, status)
				VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5::jsonb, $6, $7, 'pending')
				ON CONFLICT (tenant_id, event_id) DO NOTHING`,
				tenantID, ids.New(), q.eventID, q.typ, string(q.payload), q.sequence, q.occurredAt); err != nil {
				return err
			}
		}
		_, err := s.D.Q(txctx).Exec(txctx, `
			UPDATE networkconnector.connections
			SET outbox_cursor_at = $3, outbox_cursor_id = $4::uuid
			WHERE tenant_id = $1::uuid AND id = $2::uuid`,
			tenantID, connID, last.CreatedAt, last.ID)
		return err
	})
	if err != nil {
		return 0, err
	}
	return len(queued), nil
}

// mapOutboxEvent 将单个商品 Outbox 事件映射为 Connector 事件；返回 nil 表示跳过（如草稿/未上架变更）。
func (s *Service) mapOutboxEvent(ctx context.Context, tenantID string, e outboxRow) (*mappedEvent, error) {
	var payload map[string]any
	if len(e.Payload) > 0 {
		_ = json.Unmarshal(e.Payload, &payload)
	}
	productID := ids.Normalize(strValue(payload["product_id"]))
	if productID == "" {
		productID = ids.Normalize(e.AggregateID)
	}
	if productID == "" {
		return nil, nil
	}
	switch e.EventType {
	case domain.EventTypeProductChanged:
		if s.Catalog == nil {
			return nil, nil
		}
		snap, err := s.Catalog.GetNetworkFeedProduct(ctx, tenantID, productID)
		if err != nil {
			return nil, err
		}
		if snap == nil {
			occurred := parseEventTime(strValue(payload["changed_at"]), e.CreatedAt)
			tomb := domain.BuildTombstonePayload(productID, domain.ReasonProductDeleted, occurred)
			raw, err := json.Marshal(tomb)
			if err != nil {
				return nil, err
			}
			return &mappedEvent{Type: domain.EventTypeProductDeleted, Payload: raw, OccurredAt: occurred}, nil
		}
		if snap.Status != "published" {
			// 草稿/未上架商品的 changed 事件不下发；上架/下架各自有对应事件。
			return nil, nil
		}
		item := domain.BuildFeedItem(snapshotFromCatalog(*snap), s.StorefrontPublicURL)
		occurred := parseEventTime(strValue(payload["changed_at"]), snap.UpdatedAt)
		if occurred.IsZero() {
			occurred = e.CreatedAt
		}
		changed := domain.BuildProductChangedPayload(item)
		raw, err := json.Marshal(changed)
		if err != nil {
			return nil, err
		}
		return &mappedEvent{Type: domain.EventTypeProductChanged, Payload: raw, OccurredAt: occurred}, nil

	case domain.EventTypeProductUnpublished:
		occurred := parseEventTime(strValue(payload["unpublished_at"]), e.CreatedAt)
		tomb := domain.BuildTombstonePayload(productID, domain.ReasonProductUnpublished, occurred)
		raw, err := json.Marshal(tomb)
		if err != nil {
			return nil, err
		}
		return &mappedEvent{Type: domain.EventTypeProductUnpublished, Payload: raw, OccurredAt: occurred}, nil

	case domain.EventTypeProductDeleted:
		occurred := parseEventTime(strValue(payload["deleted_at"]), e.CreatedAt)
		tomb := domain.BuildTombstonePayload(productID, domain.ReasonProductDeleted, occurred)
		raw, err := json.Marshal(tomb)
		if err != nil {
			return nil, err
		}
		return &mappedEvent{Type: domain.EventTypeProductDeleted, Payload: raw, OccurredAt: occurred}, nil
	}
	return nil, nil
}

func strValue(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func parseEventTime(raw string, fallback time.Time) time.Time {
	raw = strings.TrimSpace(raw)
	if raw != "" {
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if t, err := time.Parse(layout, raw); err == nil {
				return t.UTC()
			}
		}
	}
	return fallback.UTC()
}
