-- owner: platform
-- spec: ADR-012, ADR-016, REQ-X-009, REQ-X-010

-- +goose Up
CREATE SCHEMA IF NOT EXISTS platform;

-- 平台全局开关表：ADR-012 白名单内，故意不含 tenant_id
CREATE TABLE platform.feature_flags (
    key            TEXT PRIMARY KEY,
    description    TEXT NOT NULL,
    enabled        BOOLEAN NOT NULL DEFAULT FALSE,
    variant        JSONB,
    client_visible BOOLEAN NOT NULL DEFAULT FALSE,
    owner          TEXT NOT NULL,
    expires_at     TIMESTAMPTZ,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_by     UUID
);

CREATE TABLE platform.feature_flag_tenant_overrides (
    tenant_id  UUID NOT NULL,
    key        TEXT NOT NULL REFERENCES platform.feature_flags(key) ON DELETE CASCADE,
    enabled    BOOLEAN NOT NULL,
    variant    JSONB,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_by UUID,
    PRIMARY KEY (tenant_id, key)
);

CREATE TABLE platform.outbox (
    id             UUID NOT NULL,
    tenant_id      UUID NOT NULL,
    aggregate_type TEXT NOT NULL,
    aggregate_id   UUID NOT NULL,
    event_type     TEXT NOT NULL,
    event_version  INT NOT NULL DEFAULT 1,
    payload        JSONB NOT NULL,
    headers        JSONB NOT NULL DEFAULT '{}'::jsonb,
    status         TEXT NOT NULL DEFAULT 'pending'
                   CHECK (status IN ('pending', 'processing', 'published', 'dead')),
    attempts       INT NOT NULL DEFAULT 0,
    last_error     TEXT,
    available_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    published_at   TIMESTAMPTZ,
    PRIMARY KEY (tenant_id, id)
);
CREATE INDEX outbox_pending_idx ON platform.outbox (status, available_at)
    WHERE status IN ('pending', 'processing');

CREATE TABLE platform.idempotency_keys (
    tenant_id       UUID NOT NULL,
    scope           TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    request_hash    TEXT NOT NULL,
    response_status INT,
    response_body   JSONB,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at      TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (tenant_id, scope, idempotency_key)
);

CREATE TABLE platform.audit_logs (
    id             UUID NOT NULL,
    tenant_id      UUID NOT NULL,
    actor_type     TEXT NOT NULL,
    actor_id       UUID,
    action         TEXT NOT NULL,
    resource_type  TEXT NOT NULL,
    resource_id    TEXT,
    before_summary JSONB,
    after_summary  JSONB,
    request_id     TEXT,
    ip             TEXT,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id)
);
CREATE INDEX audit_logs_tenant_time_idx ON platform.audit_logs (tenant_id, created_at DESC);

-- +goose Down
DROP TABLE IF EXISTS platform.audit_logs;
DROP TABLE IF EXISTS platform.idempotency_keys;
DROP TABLE IF EXISTS platform.outbox;
DROP TABLE IF EXISTS platform.feature_flag_tenant_overrides;
DROP TABLE IF EXISTS platform.feature_flags;
DROP SCHEMA IF EXISTS platform;
