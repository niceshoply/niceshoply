-- owner: media
-- spec: REQ-NICESHOPLY-017, UC-MEDIA-001, UC-MEDIA-002, UC-MEDIA-003, ADR-012

-- +goose Up
CREATE SCHEMA IF NOT EXISTS media;

-- 媒体资产：上传后不可变（URL 含资产 ID 与内容哈希指纹）；文件落盘于 MediaRoot 下租户前缀 storage_key。
CREATE TABLE media.assets (
    tenant_id    UUID NOT NULL,
    id           UUID NOT NULL,
    filename     TEXT NOT NULL,
    content_type TEXT NOT NULL CHECK (content_type IN ('image/jpeg', 'image/png', 'image/webp', 'image/gif')),
    size_bytes   BIGINT NOT NULL CHECK (size_bytes > 0),
    sha256       TEXT NOT NULL,
    width        INTEGER,
    height       INTEGER,
    storage_key  TEXT NOT NULL,
    url          TEXT NOT NULL,
    status       TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active')),
    uploaded_by  UUID,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id)
);
CREATE INDEX assets_tenant_created_idx ON media.assets (tenant_id, created_at DESC, id DESC);
CREATE INDEX assets_tenant_sha256_idx ON media.assets (tenant_id, sha256);

-- +goose Down
DROP INDEX IF EXISTS media.assets_tenant_sha256_idx;
DROP INDEX IF EXISTS media.assets_tenant_created_idx;
DROP TABLE IF EXISTS media.assets;
DROP SCHEMA IF EXISTS media;
