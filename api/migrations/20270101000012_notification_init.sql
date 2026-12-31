-- owner: notification
-- spec: REQ-NICESHOPLY-051, ADR-012, ADR-021

-- +goose Up
CREATE SCHEMA IF NOT EXISTS notification;

-- 通知记录（邮件）：消费 Outbox 业务事件后渲染模板并发送，dedupe_key 保证同一事件不重复发送。
-- 只属于 notification schema；不修改/删除 platform.outbox（由 webhook.Dispatcher 管理）。
CREATE TABLE notification.notifications (
    tenant_id           UUID NOT NULL,
    id                  UUID NOT NULL,
    channel             TEXT NOT NULL DEFAULT 'email' CHECK (channel = 'email'),
    template_key        TEXT NOT NULL,
    recipient           TEXT NOT NULL,
    subject             TEXT NOT NULL,
    body_text           TEXT NOT NULL,
    status              TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'sent', 'failed', 'skipped')),
    attempts            INTEGER NOT NULL DEFAULT 0,
    last_error          TEXT,
    provider_message_id TEXT,
    source_event_id     UUID NOT NULL,
    source_event_type   TEXT NOT NULL,
    dedupe_key          TEXT NOT NULL,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    sent_at             TIMESTAMPTZ,
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT notifications_tenant_dedupe_key UNIQUE (tenant_id, dedupe_key)
);
CREATE INDEX notifications_tenant_status_idx ON notification.notifications (tenant_id, status);
CREATE INDEX notifications_tenant_source_event_idx ON notification.notifications (tenant_id, source_event_id);

-- +goose Down
DROP TABLE IF EXISTS notification.notifications;
DROP SCHEMA IF EXISTS notification;
