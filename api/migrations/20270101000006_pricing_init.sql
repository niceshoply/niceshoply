-- owner: pricing
-- spec: REQ-020, REQ-021, ADR-012

-- +goose Up
CREATE SCHEMA IF NOT EXISTS pricing;

-- 税率（按国家；未命中为 0）
CREATE TABLE pricing.tax_rules (
    tenant_id      UUID NOT NULL,
    country_code   TEXT NOT NULL,
    rate_bps       INTEGER NOT NULL CHECK (rate_bps >= 0 AND rate_bps <= 10000),
    is_active      BOOLEAN NOT NULL DEFAULT TRUE,
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, country_code)
);

-- 配送方式与费率
CREATE TABLE pricing.shipping_methods (
    tenant_id      UUID NOT NULL,
    id             TEXT NOT NULL,
    label          TEXT NOT NULL,
    amount_minor   BIGINT NOT NULL CHECK (amount_minor >= 0),
    currency       TEXT NOT NULL,
    is_active      BOOLEAN NOT NULL DEFAULT TRUE,
    position       INTEGER NOT NULL DEFAULT 0,
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id)
);

-- 结算报价快照（下单时按 pricing_version 校验）
CREATE TABLE pricing.quotes (
    tenant_id             UUID NOT NULL,
    id                    UUID NOT NULL,
    cart_id               UUID NOT NULL,
    customer_id           UUID,
    pricing_version       TEXT NOT NULL,
    currency              TEXT NOT NULL,
    lines                 JSONB NOT NULL DEFAULT '[]'::jsonb,
    shipping_options      JSONB NOT NULL DEFAULT '[]'::jsonb,
    shipping_method_id    TEXT,
    subtotal_minor        BIGINT NOT NULL DEFAULT 0,
    discount_total_minor  BIGINT NOT NULL DEFAULT 0,
    tax_total_minor       BIGINT NOT NULL DEFAULT 0,
    shipping_total_minor  BIGINT NOT NULL DEFAULT 0,
    grand_total_minor     BIGINT NOT NULL DEFAULT 0,
    email                 TEXT,
    address               JSONB,
    tax_country_code      TEXT,
    expires_at            TIMESTAMPTZ NOT NULL,
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id)
);

-- --backfill: 默认配送方式（local/dev 基线数据）
INSERT INTO pricing.shipping_methods (tenant_id, id, label, amount_minor, currency, position)
VALUES
    ('00000000-0000-7000-8000-000000000000', 'standard', 'Standard Shipping', 500, 'USD', 10),
    ('00000000-0000-7000-8000-000000000000', 'express', 'Express Shipping', 1500, 'USD', 20)
ON CONFLICT (tenant_id, id) DO NOTHING;

-- +goose Down
DROP TABLE IF EXISTS pricing.quotes;
DROP TABLE IF EXISTS pricing.shipping_methods;
DROP TABLE IF EXISTS pricing.tax_rules;
DROP SCHEMA IF EXISTS pricing;
