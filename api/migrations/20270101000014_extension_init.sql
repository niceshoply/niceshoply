-- owner: extension
-- spec: REQ-NICESHOPLY-053, REQ-NICESHOPLY-060, ADR-012, ADR-013

-- +goose Up
CREATE SCHEMA IF NOT EXISTS extension;

-- 扩展安装记录：每个租户内 plugin_id 唯一；manifest 原文保存用于数据声明（records schema）与审计追溯。
-- 状态机：installed → enabled → disabled → uninstalled；卸载后可重新安装（复用同一行并清空旧数据）。
CREATE TABLE extension.installations (
    tenant_id            UUID NOT NULL,
    id                   UUID NOT NULL,
    plugin_id            TEXT NOT NULL,
    name                 TEXT NOT NULL,
    version              TEXT NOT NULL,
    runtime_type         TEXT NOT NULL CHECK (runtime_type IN ('remote', 'sidecar', 'wasm')),
    status               TEXT NOT NULL CHECK (status IN ('discovered', 'installed', 'enabled', 'disabled', 'upgrading', 'uninstalled')),
    manifest             JSONB NOT NULL,
    capabilities         JSONB NOT NULL DEFAULT '[]'::jsonb,
    granted_capabilities JSONB NOT NULL DEFAULT '[]'::jsonb,
    data_disposition     TEXT NOT NULL DEFAULT 'retain' CHECK (data_disposition IN ('retain', 'delete')),
    source               TEXT NOT NULL DEFAULT 'local',
    installed_by         UUID,
    installed_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
    enabled_at           TIMESTAMPTZ,
    disabled_at          TIMESTAMPTZ,
    uninstalled_at       TIMESTAMPTZ,
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT installations_tenant_plugin_id_key UNIQUE (tenant_id, plugin_id)
);
CREATE INDEX installations_tenant_status_idx ON extension.installations (tenant_id, status, installed_at DESC, id DESC);

-- OAuth 授权码：一次性、短 TTL（5 分钟），仅保存 SHA-256 hash。
CREATE TABLE extension.oauth_codes (
    tenant_id             UUID NOT NULL,
    id                    UUID NOT NULL,
    installation_id       UUID NOT NULL,
    code_hash             TEXT NOT NULL,
    redirect_uri          TEXT NOT NULL,
    state                 TEXT NOT NULL,
    code_challenge        TEXT NOT NULL,
    code_challenge_method TEXT NOT NULL CHECK (code_challenge_method = 'S256'),
    scopes                JSONB NOT NULL DEFAULT '[]'::jsonb,
    expires_at            TIMESTAMPTZ NOT NULL,
    used_at               TIMESTAMPTZ,
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT oauth_codes_tenant_code_hash_key UNIQUE (tenant_id, code_hash)
);
CREATE INDEX oauth_codes_tenant_installation_idx ON extension.oauth_codes (tenant_id, installation_id, created_at DESC);

-- 扩展令牌（access 15 分钟 / refresh 30 天轮换）：opaque 随机串，仅保存 SHA-256 hash。
CREATE TABLE extension.tokens (
    tenant_id       UUID NOT NULL,
    id              UUID NOT NULL,
    installation_id UUID NOT NULL,
    kind            TEXT NOT NULL CHECK (kind IN ('access', 'refresh')),
    token_hash      TEXT NOT NULL,
    scopes          JSONB NOT NULL DEFAULT '[]'::jsonb,
    expires_at      TIMESTAMPTZ NOT NULL,
    revoked_at      TIMESTAMPTZ,
    rotated_from    UUID,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT tokens_tenant_token_hash_key UNIQUE (tenant_id, token_hash)
);
CREATE INDEX tokens_tenant_installation_idx ON extension.tokens (tenant_id, installation_id, kind);

-- 扩展 KV：按 tenant_id + installation_id + plugin_id 命名空间隔离；expires_at 为惰性过期时间。
CREATE TABLE extension.kv_entries (
    tenant_id       UUID NOT NULL,
    id              UUID NOT NULL,
    installation_id UUID NOT NULL,
    plugin_id       TEXT NOT NULL,
    key             TEXT NOT NULL,
    value           JSONB,
    expires_at      TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT kv_entries_tenant_installation_key_key UNIQUE (tenant_id, installation_id, key)
);
CREATE INDEX kv_entries_tenant_installation_plugin_idx ON extension.kv_entries (tenant_id, installation_id, plugin_id, key);

-- 扩展 Records：collection 必须在 Manifest data.records 中声明；data 为 JSON 对象，按声明 schema 校验。
CREATE TABLE extension.records (
    tenant_id       UUID NOT NULL,
    id              UUID NOT NULL,
    installation_id UUID NOT NULL,
    plugin_id       TEXT NOT NULL,
    collection      TEXT NOT NULL,
    data            JSONB NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id)
);
CREATE INDEX records_tenant_installation_collection_idx ON extension.records (tenant_id, installation_id, plugin_id, collection, created_at DESC, id DESC);

-- +goose Down
DROP TABLE IF EXISTS extension.records;
DROP TABLE IF EXISTS extension.kv_entries;
DROP TABLE IF EXISTS extension.tokens;
DROP TABLE IF EXISTS extension.oauth_codes;
DROP TABLE IF EXISTS extension.installations;
DROP SCHEMA IF EXISTS extension;
