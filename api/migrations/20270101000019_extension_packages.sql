-- owner: extension
-- spec: REQ-NICESHOPLY-053, REQ-NICESHOPLY-055, ADR-012, ADR-013

-- +goose Up
-- 扩展包版本历史（本地目录/ZIP/Git/Registry/Manifest 安装来源）；每 installation 仅一个 active，
-- 至多一个 previous（应用层事务保证；唯一 active 由部分唯一索引兜底）。
CREATE TABLE extension.installation_versions (
    tenant_id        UUID NOT NULL,
    id               UUID NOT NULL,
    installation_id  UUID NOT NULL,
    plugin_id        TEXT NOT NULL,
    version          TEXT NOT NULL,
    manifest         JSONB NOT NULL,
    runtime_type     TEXT NOT NULL CHECK (runtime_type IN ('remote', 'sidecar', 'wasm')),
    checksum         TEXT,
    signature_status TEXT NOT NULL DEFAULT 'none' CHECK (signature_status IN ('verified', 'unsigned', 'not_required', 'none')),
    signature_key_id UUID,
    source_type      TEXT NOT NULL CHECK (source_type IN ('local_dir', 'zip_file', 'git', 'registry', 'manifest')),
    source_ref       TEXT,
    status           TEXT NOT NULL CHECK (status IN ('active', 'previous', 'archived')),
    created_by       UUID,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id)
);
CREATE INDEX installation_versions_tenant_installation_idx
    ON extension.installation_versions (tenant_id, installation_id, created_at DESC, id DESC);
CREATE UNIQUE INDEX installation_versions_one_active_idx
    ON extension.installation_versions (tenant_id, installation_id) WHERE status = 'active';

-- 发布者信任公钥（Ed25519 PKIX PEM，租户隔离）；撤销后保留记录但不再参与验签。
CREATE TABLE extension.publisher_keys (
    tenant_id      UUID NOT NULL,
    id             UUID NOT NULL,
    name           TEXT NOT NULL,
    algorithm      TEXT NOT NULL DEFAULT 'Ed25519' CHECK (algorithm = 'Ed25519'),
    public_key_pem TEXT NOT NULL,
    fingerprint    TEXT NOT NULL,
    status         TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'revoked')),
    created_by     UUID,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    revoked_at     TIMESTAMPTZ,
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT publisher_keys_tenant_name_key UNIQUE (tenant_id, name),
    CONSTRAINT publisher_keys_tenant_fingerprint_key UNIQUE (tenant_id, fingerprint)
);
CREATE INDEX publisher_keys_tenant_status_idx ON extension.publisher_keys (tenant_id, status, created_at DESC, id DESC);

-- +goose Down
DROP TABLE IF EXISTS extension.publisher_keys;
DROP TABLE IF EXISTS extension.installation_versions;
