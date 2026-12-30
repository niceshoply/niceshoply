-- owner: customer
-- spec: REQ-001, ADR-012

-- +goose Up
CREATE SCHEMA IF NOT EXISTS customer;

-- 会员收货地址（customer_id 逻辑关联 identity.customers，禁止跨 schema 外键）
CREATE TABLE customer.addresses (
    tenant_id       UUID NOT NULL,
    id              UUID NOT NULL,
    customer_id     UUID NOT NULL,
    recipient_name  TEXT NOT NULL,
    phone           TEXT,
    line1           TEXT NOT NULL,
    line2           TEXT,
    city            TEXT NOT NULL,
    province        TEXT,
    postal_code     TEXT,
    country_code    TEXT NOT NULL,
    is_default      BOOLEAN NOT NULL DEFAULT FALSE,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id)
);
CREATE INDEX addresses_tenant_customer_idx ON customer.addresses (tenant_id, customer_id);

-- +goose Down
DROP TABLE IF EXISTS customer.addresses;
DROP SCHEMA IF EXISTS customer;
