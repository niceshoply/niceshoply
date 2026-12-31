-- owner: extension
-- spec: REQ-NICESHOPLY-053, ADR-012, ADR-013

-- +goose Up
-- Admin Slot 短期 session：单租户、单 installation、单 slot、单 resource；数据库只存 token 的 SHA-256 十六进制摘要。
CREATE TABLE extension.slot_sessions (
    tenant_id       UUID NOT NULL,
    id              UUID NOT NULL,
    installation_id UUID NOT NULL,
    plugin_id       TEXT NOT NULL,
    slot            TEXT NOT NULL CHECK (slot IN ('order.details.card', 'product.details.card', 'orders.index.bulk', 'settings.page')),
    resource_id     TEXT NOT NULL,
    token_hash      TEXT NOT NULL,
    scope           TEXT NOT NULL DEFAULT 'admin:slot' CHECK (scope = 'admin:slot'),
    expires_at      TIMESTAMPTZ NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    revoked_at      TIMESTAMPTZ,
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT slot_sessions_tenant_token_hash_key UNIQUE (tenant_id, token_hash)
);

CREATE INDEX slot_sessions_tenant_installation_idx
    ON extension.slot_sessions (tenant_id, installation_id, expires_at DESC);

CREATE INDEX slot_sessions_tenant_expires_idx
    ON extension.slot_sessions (tenant_id, expires_at);

-- +goose Down
DROP TABLE IF EXISTS extension.slot_sessions;
