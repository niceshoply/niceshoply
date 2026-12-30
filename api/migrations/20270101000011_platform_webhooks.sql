-- owner: platform
-- spec: REQ-X-009, REQ-X-010, ADR-016, ADR-018

-- +goose Up
-- Webhook 订阅（M1-08：签名/重试/DLQ）
CREATE TABLE platform.webhook_subscriptions (
    tenant_id      UUID NOT NULL,
    id             UUID NOT NULL,
    url            TEXT NOT NULL,
    secret         TEXT NOT NULL,
    event_types    TEXT[] NOT NULL DEFAULT '{}',
    active         BOOLEAN NOT NULL DEFAULT TRUE,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id)
);

-- Webhook 投递记录（同订阅同事件唯一，重试复用记录，重放产生新的投递 ID 不重复建行）
CREATE TABLE platform.webhook_deliveries (
    tenant_id             UUID NOT NULL,
    id                    UUID NOT NULL,
    subscription_id       UUID NOT NULL,
    event_id              UUID NOT NULL,
    event_type            TEXT NOT NULL,
    url                   TEXT NOT NULL,
    payload               JSONB NOT NULL,
    status                TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'retrying', 'delivered', 'dead')),
    attempts              INTEGER NOT NULL DEFAULT 0,
    last_status_code      INTEGER,
    last_error            TEXT,
    next_attempt_at       TIMESTAMPTZ,
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    delivered_at          TIMESTAMPTZ,
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT webhook_deliveries_sub_event_key UNIQUE (tenant_id, subscription_id, event_id)
);
CREATE INDEX webhook_deliveries_due_idx ON platform.webhook_deliveries (tenant_id, status, next_attempt_at);

-- --backfill: M1-11 特性开关登记（docs/spec/flags.md）
INSERT INTO platform.feature_flags (key, description, enabled, client_visible, owner)
VALUES
    ('niceshoply.storefront.new_nav', '店铺前台新版导航（默认关闭）', FALSE, TRUE, 'storefront'),
    ('niceshoply.catalog.search_v2', '商品搜索 v2 排序与同义词（默认关闭）', FALSE, TRUE, 'catalog'),
    ('niceshoply.checkout.express', '结算页快捷支付入口（默认关闭）', FALSE, TRUE, 'checkout')
ON CONFLICT (key) DO NOTHING;

-- +goose Down
DROP TABLE IF EXISTS platform.webhook_deliveries;
DROP TABLE IF EXISTS platform.webhook_subscriptions;
