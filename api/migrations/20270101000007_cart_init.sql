-- owner: cart
-- spec: REQ-020, ADR-012

-- +goose Up
CREATE SCHEMA IF NOT EXISTS cart;

CREATE TABLE cart.carts (
    tenant_id         UUID NOT NULL,
    id                UUID NOT NULL,
    customer_id       UUID,
    guest_token_hash  TEXT,
    status            TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'merged', 'converted')),
    currency          TEXT NOT NULL DEFAULT 'USD',
    pricing_version   TEXT NOT NULL DEFAULT '',
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id)
);
CREATE UNIQUE INDEX carts_tenant_guest_key ON cart.carts (tenant_id, guest_token_hash) WHERE guest_token_hash IS NOT NULL;
CREATE UNIQUE INDEX carts_tenant_customer_active_key ON cart.carts (tenant_id, customer_id) WHERE customer_id IS NOT NULL AND status = 'active';

-- 购物车行：options_key 为选项选择（含自由文本）的规范化哈希，用于合并同款行
CREATE TABLE cart.items (
    tenant_id                   UUID NOT NULL,
    id                          UUID NOT NULL,
    cart_id                     UUID NOT NULL,
    sku_id                      UUID NOT NULL,
    product_id                  UUID NOT NULL,
    quantity                    INTEGER NOT NULL CHECK (quantity > 0 AND quantity <= 999),
    unit_price_snapshot_minor   BIGINT NOT NULL CHECK (unit_price_snapshot_minor >= 0),
    currency                    TEXT NOT NULL,
    options                     JSONB NOT NULL DEFAULT '[]'::jsonb,
    options_key                 TEXT NOT NULL DEFAULT '',
    created_at                  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at                  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT cart_items_line_key UNIQUE (tenant_id, cart_id, sku_id, options_key),
    CONSTRAINT cart_items_cart_fk FOREIGN KEY (tenant_id, cart_id)
        REFERENCES cart.carts (tenant_id, id) ON DELETE CASCADE
);

-- +goose Down
DROP TABLE IF EXISTS cart.items;
DROP TABLE IF EXISTS cart.carts;
DROP SCHEMA IF EXISTS cart;
