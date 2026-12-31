-- owner: platform
-- spec: REQ-NICESHOPLY-052, REQ-NICESHOPLY-053, ADR-012, ADR-013

-- +goose Up
-- 扩展 Webhook 订阅来源：既有商户订阅默认 source='merchant'；
-- 扩展订阅 source='extension' 并绑定 installation_id / plugin_id，由扩展启停（Kill Switch）同步激活/停用。
ALTER TABLE platform.webhook_subscriptions
    ADD COLUMN installation_id UUID NULL,
    ADD COLUMN plugin_id TEXT NULL,
    ADD COLUMN source TEXT NOT NULL DEFAULT 'merchant';

ALTER TABLE platform.webhook_subscriptions
    ADD CONSTRAINT webhook_subscriptions_source_check CHECK (source IN ('merchant', 'extension'));

CREATE INDEX webhook_subscriptions_tenant_installation_idx
    ON platform.webhook_subscriptions (tenant_id, installation_id);

-- +goose Down
DROP INDEX IF EXISTS platform.webhook_subscriptions_tenant_installation_idx;
ALTER TABLE platform.webhook_subscriptions DROP CONSTRAINT IF EXISTS webhook_subscriptions_source_check;
ALTER TABLE platform.webhook_subscriptions
    DROP COLUMN IF EXISTS source,
    DROP COLUMN IF EXISTS plugin_id,
    DROP COLUMN IF EXISTS installation_id;
