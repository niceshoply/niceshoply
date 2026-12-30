-- owner: payment
-- spec: REQ-040, REQ-041, REQ-042, REQ-043, ADR-012

-- +goose Up
CREATE SCHEMA IF NOT EXISTS payment;

-- 支付单（created → pending → succeeded | failed | expired）
CREATE TABLE payment.payments (
    tenant_id        UUID NOT NULL,
    id               UUID NOT NULL,
    order_id         UUID NOT NULL,
    provider         TEXT NOT NULL,
    status           TEXT NOT NULL DEFAULT 'created' CHECK (status IN ('created', 'pending', 'succeeded', 'failed', 'expired')),
    amount_minor     BIGINT NOT NULL CHECK (amount_minor > 0),
    currency         TEXT NOT NULL,
    redirect_url     TEXT,
    client_params    JSONB,
    external_txn_id  TEXT,
    failure_reason   TEXT,
    idempotency_key  TEXT NOT NULL,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    succeeded_at     TIMESTAMPTZ,
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT payments_order_idem_key UNIQUE (tenant_id, order_id, idempotency_key)
);
CREATE INDEX payments_order_idx ON payment.payments (tenant_id, order_id, created_at);
CREATE UNIQUE INDEX payments_provider_txn_key ON payment.payments (tenant_id, provider, external_txn_id) WHERE external_txn_id IS NOT NULL;

-- 支付回调事件去重表（(tenant_id, provider, event_id) 唯一）
CREATE TABLE payment.callback_events (
    tenant_id      UUID NOT NULL,
    id             UUID NOT NULL,
    provider       TEXT NOT NULL,
    event_id       UUID NOT NULL,
    payment_id     UUID,
    order_id       UUID,
    payload        JSONB NOT NULL DEFAULT '{}'::jsonb,
    outcome        TEXT NOT NULL DEFAULT 'received',
    processed      BOOLEAN NOT NULL DEFAULT FALSE,
    received_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT callback_events_unique UNIQUE (tenant_id, provider, event_id)
);

-- 退款单（requested → processing → succeeded | failed；requested → rejected）
CREATE TABLE payment.refunds (
    tenant_id         UUID NOT NULL,
    id                UUID NOT NULL,
    refund_number     TEXT NOT NULL,
    order_id          UUID NOT NULL,
    payment_id        UUID NOT NULL,
    status            TEXT NOT NULL DEFAULT 'requested' CHECK (status IN ('requested', 'processing', 'succeeded', 'failed', 'rejected')),
    amount_minor      BIGINT NOT NULL CHECK (amount_minor > 0),
    currency          TEXT NOT NULL,
    reason            TEXT NOT NULL DEFAULT '',
    restock           BOOLEAN NOT NULL DEFAULT FALSE,
    allocations       JSONB NOT NULL DEFAULT '[]'::jsonb,
    failure_reason    TEXT,
    idempotency_key   TEXT NOT NULL,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    succeeded_at      TIMESTAMPTZ,
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT refunds_tenant_number_key UNIQUE (tenant_id, refund_number),
    CONSTRAINT refunds_order_idem_key UNIQUE (tenant_id, order_id, idempotency_key)
);
CREATE INDEX refunds_order_idx ON payment.refunds (tenant_id, order_id, created_at);

-- +goose Down
DROP TABLE IF EXISTS payment.refunds;
DROP TABLE IF EXISTS payment.callback_events;
DROP TABLE IF EXISTS payment.payments;
DROP SCHEMA IF EXISTS payment;
