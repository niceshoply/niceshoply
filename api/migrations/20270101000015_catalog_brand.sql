-- owner: catalog
-- spec: REQ-NICESHOPLY-011, UC-BRAND-001, UC-BRAND-002, UC-BRAND-003, UC-BRAND-004, ADR-012

-- +goose Up
-- 品牌实体：租户内 handle 唯一；status 控制公开可见性（active 可见，hidden 仅管理端可见）。
CREATE TABLE catalog.brands (
    tenant_id       UUID NOT NULL,
    id              UUID NOT NULL,
    handle          TEXT NOT NULL,
    name            TEXT NOT NULL,
    description     TEXT,
    logo_url        TEXT,
    status          TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'hidden')),
    seo_title       TEXT,
    seo_description TEXT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT brands_tenant_handle_key UNIQUE (tenant_id, handle)
);
CREATE INDEX brands_tenant_created_idx ON catalog.brands (tenant_id, created_at DESC, id DESC);
CREATE INDEX brands_tenant_status_idx ON catalog.brands (tenant_id, status, created_at DESC, id DESC);

-- 商品关联品牌（可空）：保留既有 brand 文本列以兼容旧读写；brand_id 设置时同步 brand 文本为品牌名。
ALTER TABLE catalog.products ADD COLUMN brand_id UUID;
ALTER TABLE catalog.products ADD CONSTRAINT products_brand_fk FOREIGN KEY (tenant_id, brand_id) REFERENCES catalog.brands (tenant_id, id);
CREATE INDEX products_tenant_brand_idx ON catalog.products (tenant_id, brand_id);

-- +goose Down
DROP INDEX IF EXISTS catalog.products_tenant_brand_idx;
ALTER TABLE catalog.products DROP CONSTRAINT IF EXISTS products_brand_fk;
ALTER TABLE catalog.products DROP COLUMN IF EXISTS brand_id;
DROP INDEX IF EXISTS catalog.brands_tenant_status_idx;
DROP INDEX IF EXISTS catalog.brands_tenant_created_idx;
DROP TABLE IF EXISTS catalog.brands;
