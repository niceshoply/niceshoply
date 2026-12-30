-- owner: inventory
-- spec: REQ-030, REQ-031, ADR-012

-- +goose Up
CREATE SCHEMA IF NOT EXISTS inventory;

-- 库存余额：可售 = on_hand - reserved；CHECK 约束保证不超卖（并发由原子条件更新保证）
CREATE TABLE inventory.levels (
    tenant_id      UUID NOT NULL,
    sku_id         UUID NOT NULL,
    warehouse_id   TEXT NOT NULL DEFAULT 'default',
    on_hand        BIGINT NOT NULL DEFAULT 0 CHECK (on_hand >= 0),
    reserved       BIGINT NOT NULL DEFAULT 0 CHECK (reserved >= 0 AND reserved <= on_hand),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, sku_id, warehouse_id)
);

-- 预占记录：reserved → committed | released
CREATE TABLE inventory.reservations (
    tenant_id      UUID NOT NULL,
    id             UUID NOT NULL,
    sku_id         UUID NOT NULL,
    warehouse_id   TEXT NOT NULL DEFAULT 'default',
    order_id       UUID NOT NULL,
    quantity       BIGINT NOT NULL CHECK (quantity > 0),
    status         TEXT NOT NULL DEFAULT 'reserved' CHECK (status IN ('reserved', 'committed', 'released')),
    expires_at     TIMESTAMPTZ,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT reservations_order_sku_key UNIQUE (tenant_id, order_id, sku_id, warehouse_id)
);
CREATE INDEX reservations_status_idx ON inventory.reservations (tenant_id, status, expires_at);

-- 库存流水（幂等键 business_key）
CREATE TABLE inventory.ledger (
    tenant_id        UUID NOT NULL,
    id               UUID NOT NULL,
    sku_id           UUID NOT NULL,
    warehouse_id     TEXT NOT NULL DEFAULT 'default',
    delta_on_hand    BIGINT NOT NULL DEFAULT 0,
    delta_reserved   BIGINT NOT NULL DEFAULT 0,
    reason           TEXT NOT NULL,
    business_key     TEXT NOT NULL,
    order_id         UUID,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT ledger_business_key UNIQUE (tenant_id, business_key)
);

-- +goose Down
DROP TABLE IF EXISTS inventory.ledger;
DROP TABLE IF EXISTS inventory.reservations;
DROP TABLE IF EXISTS inventory.levels;
DROP SCHEMA IF EXISTS inventory;
