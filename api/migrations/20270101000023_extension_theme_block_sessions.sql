-- owner: extension
-- spec: REQ-NICESHOPLY-053, REQ-NICESHOPLY-061, ADR-012, ADR-013

-- +goose Up
-- Theme App Extension 区块短期 session：单租户、单 installation、单 block、单页面模板上下文；
-- 数据库只存 token 的 SHA-256 十六进制摘要，明文只在签发响应中返回一次。
CREATE TABLE extension.theme_block_sessions (
    tenant_id       UUID NOT NULL,
    id              UUID NOT NULL,
    installation_id UUID NOT NULL,
    plugin_id       TEXT NOT NULL,
    block_id        TEXT NOT NULL,
    template        TEXT NOT NULL CHECK (template IN ('index', 'product', 'collection', 'search', 'cart', 'page', 'blog', 'article', '404', 'order-lookup', 'order-status')),
    resource_id     TEXT NOT NULL,
    token_hash      TEXT NOT NULL,
    scope           TEXT NOT NULL DEFAULT 'theme_ext' CHECK (scope = 'theme_ext'),
    expires_at      TIMESTAMPTZ NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    revoked_at      TIMESTAMPTZ,
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT theme_block_sessions_tenant_token_hash_key UNIQUE (tenant_id, token_hash)
);

CREATE INDEX theme_block_sessions_tenant_installation_idx
    ON extension.theme_block_sessions (tenant_id, installation_id, expires_at DESC);

CREATE INDEX theme_block_sessions_tenant_expires_idx
    ON extension.theme_block_sessions (tenant_id, expires_at);

-- +goose Down
DROP TABLE IF EXISTS extension.theme_block_sessions;
