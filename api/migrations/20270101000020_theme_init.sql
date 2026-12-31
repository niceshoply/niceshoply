-- owner: theme
-- spec: DEBT-M2-001, REQ-NICESHOPLY-054, ADR-012, ADR-014

-- +goose Up
-- 主题管理（DEBT-M2-001 / RFC-2027-006）：多租户持久化主题、版本与 active/previous/preview 指针。
-- 版本不可变：同 (tenant_id, theme_id, version) 唯一；checksum 为 theme-kit 同构的规范化包校验和。
CREATE SCHEMA IF NOT EXISTS theme;

CREATE TABLE theme.themes (
    tenant_id  UUID NOT NULL,
    id         UUID NOT NULL,
    theme_key  TEXT NOT NULL,
    name       TEXT NOT NULL,
    vendor     TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT themes_tenant_key_key UNIQUE (tenant_id, theme_key)
);

-- manifest 存 {"manifest": <规范化 theme.json 对象>, "files": [{path,size,sha256}]}（用于对象存储完整性复算）。
CREATE TABLE theme.theme_versions (
    tenant_id   UUID NOT NULL,
    id          UUID NOT NULL,
    theme_id    UUID NOT NULL,
    version     TEXT NOT NULL,
    checksum    TEXT NOT NULL,
    manifest    JSONB NOT NULL,
    file_count  INT NOT NULL,
    size_bytes  BIGINT NOT NULL,
    source      TEXT NOT NULL CHECK (source IN ('artifact_zip', 'theme_zip')),
    created_by  UUID,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT theme_versions_tenant_theme_version_key UNIQUE (tenant_id, theme_id, version),
    CONSTRAINT theme_versions_theme_fk FOREIGN KEY (tenant_id, theme_id)
        REFERENCES theme.themes (tenant_id, id)
);

CREATE INDEX theme_versions_tenant_theme_created_idx
    ON theme.theme_versions (tenant_id, theme_id, created_at DESC);

-- 三槽位指针（active / previous / preview）；主题变更事务以租户级事务锁串行化。
CREATE TABLE theme.theme_pointers (
    tenant_id     UUID NOT NULL,
    slot          TEXT NOT NULL CHECK (slot IN ('active', 'preview', 'previous')),
    theme_id      UUID NOT NULL,
    version_id    UUID NOT NULL,
    theme_key     TEXT NOT NULL,
    version       TEXT NOT NULL,
    checksum      TEXT NOT NULL,
    settings_data JSONB NOT NULL DEFAULT '{}'::jsonb,
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_by    UUID,
    PRIMARY KEY (tenant_id, slot),
    CONSTRAINT theme_pointers_theme_fk FOREIGN KEY (tenant_id, theme_id)
        REFERENCES theme.themes (tenant_id, id),
    CONSTRAINT theme_pointers_version_fk FOREIGN KEY (tenant_id, version_id)
        REFERENCES theme.theme_versions (tenant_id, id)
);

-- +goose Down
DROP TABLE IF EXISTS theme.theme_pointers;
DROP TABLE IF EXISTS theme.theme_versions;
DROP TABLE IF EXISTS theme.themes;
DROP SCHEMA IF EXISTS theme;
