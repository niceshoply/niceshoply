-- owner: networkconnector
-- spec: REQ-NICESHOPLY-056

-- +goose Up
CREATE SCHEMA IF NOT EXISTS networkconnector;

-- 本地 Connector 连接（每租户至多一条 active/error 连接；断连后保留历史行用于审计/诊断，重连插入新行）。
CREATE TABLE networkconnector.connections (
    tenant_id                      UUID NOT NULL,
    id                             UUID NOT NULL,
    network_base_url               TEXT NOT NULL,
    node_id                        UUID NOT NULL,
    node_name                      TEXT NOT NULL,
    official_domain                TEXT NOT NULL,
    node_secret_encrypted          BYTEA,
    status                         TEXT NOT NULL CHECK (status IN ('active', 'disconnected', 'error')),
    heartbeat_interval_seconds     INTEGER NOT NULL DEFAULT 60,
    max_batch_items                INTEGER NOT NULL DEFAULT 500,
    max_event_items                INTEGER NOT NULL DEFAULT 500,
    config_version                 TEXT NOT NULL DEFAULT '',
    full_sync_generation           BIGINT NOT NULL DEFAULT 0,
    full_sync_id                   UUID,
    full_sync_generated_generation BIGINT NOT NULL DEFAULT 0,
    outbox_cursor_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
    outbox_cursor_id               UUID NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000',
    connected_at                   TIMESTAMPTZ,
    disconnected_at                TIMESTAMPTZ,
    last_heartbeat_at              TIMESTAMPTZ,
    last_sync_at                   TIMESTAMPTZ,
    last_error                     TEXT,
    created_at                     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at                     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT connections_tenant_node_key UNIQUE (tenant_id, node_id)
);

-- 每租户至多一条 active/error 连接（并发 connect 由该唯一索引兜底）。
CREATE UNIQUE INDEX connections_tenant_active_idx
    ON networkconnector.connections (tenant_id)
    WHERE status IN ('active', 'error');

-- 出站批次（feed 全量批次与 events 事件批次共用；payload_json 保存首次序列化的原始字节，重试保持字节一致以通过 Network 幂等校验）。
CREATE TABLE networkconnector.sync_batches (
    tenant_id       UUID NOT NULL,
    id              UUID NOT NULL,
    connection_id   UUID NOT NULL,
    kind            TEXT NOT NULL CHECK (kind IN ('feed', 'events')),
    batch_id        UUID NOT NULL,
    full_sync_id    UUID,
    generation      BIGINT,
    payload_sha256  TEXT NOT NULL,
    payload_json    BYTEA NOT NULL,
    item_count      INTEGER NOT NULL CHECK (item_count >= 0),
    status          TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'sent', 'failed', 'dead')),
    attempts        INTEGER NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMPTZ,
    last_error      TEXT,
    sent_at         TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT sync_batches_tenant_batch_key UNIQUE (tenant_id, batch_id),
    CONSTRAINT sync_batches_connection_fk FOREIGN KEY (tenant_id, connection_id)
        REFERENCES networkconnector.connections (tenant_id, id)
);

CREATE INDEX sync_batches_due_idx
    ON networkconnector.sync_batches (tenant_id, status, next_attempt_at);

-- 商品事件 Outbox 队列（由 platform.outbox 的 product.changed / product.unpublished / product.deleted 映射而来）。
CREATE TABLE networkconnector.event_queue (
    tenant_id    UUID NOT NULL,
    id           UUID NOT NULL,
    event_id     UUID NOT NULL,
    type         TEXT NOT NULL CHECK (type IN ('product.changed', 'product.unpublished', 'product.deleted')),
    payload_json JSONB NOT NULL,
    sequence     BIGINT NOT NULL DEFAULT 0,
    occurred_at  TIMESTAMPTZ NOT NULL,
    status       TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'batched', 'sent', 'dead')),
    batch_id     UUID,
    last_error   TEXT,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT event_queue_tenant_event_key UNIQUE (tenant_id, event_id)
);

CREATE INDEX event_queue_pending_idx
    ON networkconnector.event_queue (tenant_id, status, occurred_at, id);

-- +goose Down
DROP TABLE IF EXISTS networkconnector.event_queue;
DROP TABLE IF EXISTS networkconnector.sync_batches;
DROP TABLE IF EXISTS networkconnector.connections;
DROP SCHEMA IF EXISTS networkconnector;
