-- owner: orders
-- spec: REQ-030, REQ-031, REQ-032, REQ-040, ADR-012

-- +goose Up
CREATE SCHEMA IF NOT EXISTS orders;

-- 订单聚合（状态机 6 值；支付/履约/退款为独立状态维度）
CREATE TABLE orders.orders (
    tenant_id            UUID NOT NULL,
    id                   UUID NOT NULL,
    order_number         TEXT NOT NULL,
    customer_id          UUID,
    email                TEXT NOT NULL,
    status               TEXT NOT NULL DEFAULT 'pending_payment'
                         CHECK (status IN ('pending_payment', 'paid', 'processing', 'fulfilled', 'completed', 'cancelled')),
    payment_status       TEXT NOT NULL DEFAULT 'unpaid'
                         CHECK (payment_status IN ('unpaid', 'pending', 'succeeded', 'failed', 'expired', 'partially_refunded', 'refunded')),
    fulfillment_status   TEXT NOT NULL DEFAULT 'unfulfilled'
                         CHECK (fulfillment_status IN ('unfulfilled', 'partially_fulfilled', 'fulfilled')),
    refund_status        TEXT NOT NULL DEFAULT 'none'
                         CHECK (refund_status IN ('none', 'requested', 'processing', 'partially_refunded', 'refunded', 'failed')),
    currency             TEXT NOT NULL,
    subtotal_minor       BIGINT NOT NULL DEFAULT 0 CHECK (subtotal_minor >= 0),
    discount_total_minor BIGINT NOT NULL DEFAULT 0 CHECK (discount_total_minor >= 0),
    tax_total_minor      BIGINT NOT NULL DEFAULT 0 CHECK (tax_total_minor >= 0),
    shipping_total_minor BIGINT NOT NULL DEFAULT 0 CHECK (shipping_total_minor >= 0),
    grand_total_minor    BIGINT NOT NULL DEFAULT 0 CHECK (grand_total_minor >= 0),
    shipping_address     JSONB NOT NULL,
    billing_address      JSONB,
    shipping_method_id   TEXT NOT NULL,
    note                 TEXT,
    pricing_version      TEXT NOT NULL,
    idempotency_key      TEXT NOT NULL,
    version              BIGINT NOT NULL DEFAULT 1,
    paid_at              TIMESTAMPTZ,
    fulfilled_at         TIMESTAMPTZ,
    completed_at         TIMESTAMPTZ,
    cancelled_at         TIMESTAMPTZ,
    created_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT orders_tenant_number_key UNIQUE (tenant_id, order_number),
    CONSTRAINT orders_tenant_idem_key UNIQUE (tenant_id, idempotency_key)
);
CREATE INDEX orders_tenant_created_idx ON orders.orders (tenant_id, created_at DESC);
CREATE INDEX orders_tenant_customer_idx ON orders.orders (tenant_id, customer_id, created_at DESC);
CREATE INDEX orders_tenant_email_idx ON orders.orders (tenant_id, email);

-- 订单行（商品/SKU/属性快照；金额使用下单时价格）
CREATE TABLE orders.order_items (
    tenant_id           UUID NOT NULL,
    id                  UUID NOT NULL,
    order_id            UUID NOT NULL,
    sku_id              UUID NOT NULL,
    product_id          UUID NOT NULL,
    product_name        TEXT NOT NULL,
    sku_code            TEXT NOT NULL,
    quantity            INTEGER NOT NULL CHECK (quantity > 0),
    unit_price_minor    BIGINT NOT NULL CHECK (unit_price_minor >= 0),
    line_subtotal_minor BIGINT NOT NULL CHECK (line_subtotal_minor >= 0),
    discount_minor      BIGINT NOT NULL DEFAULT 0 CHECK (discount_minor >= 0),
    tax_minor           BIGINT NOT NULL DEFAULT 0 CHECK (tax_minor >= 0),
    line_total_minor    BIGINT NOT NULL CHECK (line_total_minor >= 0),
    currency            TEXT NOT NULL,
    options             JSONB NOT NULL DEFAULT '[]'::jsonb,
    attributes          JSONB NOT NULL DEFAULT '[]'::jsonb,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT order_items_order_fk FOREIGN KEY (tenant_id, order_id)
        REFERENCES orders.orders (tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX order_items_order_idx ON orders.order_items (tenant_id, order_id);

-- 状态历史（追加写）
CREATE TABLE orders.status_history (
    tenant_id     UUID NOT NULL,
    id            UUID NOT NULL,
    order_id      UUID NOT NULL,
    field         TEXT NOT NULL CHECK (field IN ('order_status', 'payment_status', 'fulfillment_status', 'refund_status')),
    from_value    TEXT NOT NULL,
    to_value      TEXT NOT NULL,
    reason        TEXT,
    changed_by    TEXT NOT NULL DEFAULT 'system',
    changed_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT status_history_order_fk FOREIGN KEY (tenant_id, order_id)
        REFERENCES orders.orders (tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX status_history_order_idx ON orders.status_history (tenant_id, order_id, changed_at);

-- 发货单（order_item_ids 为 NULL 表示整单发货）
CREATE TABLE orders.shipments (
    tenant_id       UUID NOT NULL,
    id              UUID NOT NULL,
    order_id        UUID NOT NULL,
    carrier         TEXT NOT NULL,
    tracking_number TEXT NOT NULL,
    order_item_ids  JSONB,
    shipped_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_by      TEXT NOT NULL DEFAULT 'system',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT shipments_order_fk FOREIGN KEY (tenant_id, order_id)
        REFERENCES orders.orders (tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX shipments_order_idx ON orders.shipments (tenant_id, order_id);

-- 订单号计数器（按天递增；tenant 内唯一）
CREATE TABLE orders.order_counters (
    tenant_id   UUID NOT NULL,
    day         DATE NOT NULL,
    last_seq    BIGINT NOT NULL DEFAULT 0,
    PRIMARY KEY (tenant_id, day)
);

-- +goose Down
DROP TABLE IF EXISTS orders.order_counters;
DROP TABLE IF EXISTS orders.shipments;
DROP TABLE IF EXISTS orders.status_history;
DROP TABLE IF EXISTS orders.order_items;
DROP TABLE IF EXISTS orders.orders;
DROP SCHEMA IF EXISTS orders;
