-- owner: catalog
-- spec: REQ-010, REQ-011, REQ-012, REQ-013, ADR-012

-- +goose Up
CREATE SCHEMA IF NOT EXISTS catalog;

-- 分类 / 集合（public collections 与 admin categories 共用）
CREATE TABLE catalog.categories (
    tenant_id      UUID NOT NULL,
    id             UUID NOT NULL,
    handle         TEXT NOT NULL,
    name           TEXT NOT NULL,
    description    TEXT,
    parent_id      UUID,
    position       INTEGER NOT NULL DEFAULT 0,
    is_published   BOOLEAN NOT NULL DEFAULT FALSE,
    image_url      TEXT,
    seo_title      TEXT,
    seo_description TEXT,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT categories_tenant_handle_key UNIQUE (tenant_id, handle),
    CONSTRAINT categories_parent_fk FOREIGN KEY (tenant_id, parent_id)
        REFERENCES catalog.categories (tenant_id, id) ON DELETE SET NULL (parent_id)
);

-- 类型化属性定义（下拉选项/自由文本/数字/日期；is_long_text 支持长文本）
CREATE TABLE catalog.attribute_definitions (
    tenant_id      UUID NOT NULL,
    id             UUID NOT NULL,
    code           TEXT NOT NULL,
    name           TEXT NOT NULL,
    type           TEXT NOT NULL CHECK (type IN ('input', 'textarea', 'number', 'select', 'date')),
    filterable     BOOLEAN NOT NULL DEFAULT FALSE,
    is_long_text   BOOLEAN NOT NULL DEFAULT FALSE,
    unit           TEXT,
    options        JSONB NOT NULL DEFAULT '[]'::jsonb,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT attribute_definitions_tenant_code_key UNIQUE (tenant_id, code)
);

-- 商品（多语言在 product_translations）
CREATE TABLE catalog.products (
    tenant_id      UUID NOT NULL,
    id             UUID NOT NULL,
    handle         TEXT NOT NULL,
    brand          TEXT,
    status         TEXT NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'published', 'unpublished')),
    version        BIGINT NOT NULL DEFAULT 1,
    published_at   TIMESTAMPTZ,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT products_tenant_handle_key UNIQUE (tenant_id, handle)
);
CREATE INDEX products_tenant_status_idx ON catalog.products (tenant_id, status, created_at DESC);

CREATE TABLE catalog.product_translations (
    tenant_id      UUID NOT NULL,
    product_id     UUID NOT NULL,
    locale         TEXT NOT NULL,
    name           TEXT NOT NULL,
    description    TEXT NOT NULL DEFAULT '',
    seo_title      TEXT,
    seo_description TEXT,
    PRIMARY KEY (tenant_id, product_id, locale),
    CONSTRAINT product_translations_product_fk FOREIGN KEY (tenant_id, product_id)
        REFERENCES catalog.products (tenant_id, id) ON DELETE CASCADE
);

CREATE TABLE catalog.product_images (
    tenant_id      UUID NOT NULL,
    id             UUID NOT NULL,
    product_id     UUID NOT NULL,
    url            TEXT NOT NULL,
    alt            TEXT,
    position       INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT product_images_product_fk FOREIGN KEY (tenant_id, product_id)
        REFERENCES catalog.products (tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX product_images_product_idx ON catalog.product_images (tenant_id, product_id, position);

-- 商品选项（select 固定值 / input 自由文本 / textarea 长文本）
CREATE TABLE catalog.product_options (
    tenant_id      UUID NOT NULL,
    id             UUID NOT NULL,
    product_id     UUID NOT NULL,
    name           TEXT NOT NULL,
    type           TEXT NOT NULL CHECK (type IN ('select', 'input', 'textarea')),
    position       INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT product_options_name_key UNIQUE (tenant_id, product_id, name),
    CONSTRAINT product_options_product_fk FOREIGN KEY (tenant_id, product_id)
        REFERENCES catalog.products (tenant_id, id) ON DELETE CASCADE
);

CREATE TABLE catalog.product_option_values (
    tenant_id      UUID NOT NULL,
    id             UUID NOT NULL,
    option_id      UUID NOT NULL,
    value          TEXT NOT NULL,
    position       INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT product_option_values_value_key UNIQUE (tenant_id, option_id, value),
    CONSTRAINT product_option_values_option_fk FOREIGN KEY (tenant_id, option_id)
        REFERENCES catalog.product_options (tenant_id, id) ON DELETE CASCADE
);

-- 商品属性值（快照 value；select 存 value，display_value 存 label）
CREATE TABLE catalog.product_attributes (
    tenant_id      UUID NOT NULL,
    product_id     UUID NOT NULL,
    definition_id  UUID NOT NULL,
    value          TEXT NOT NULL,
    display_value  TEXT,
    position       INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (tenant_id, product_id, definition_id),
    CONSTRAINT product_attributes_product_fk FOREIGN KEY (tenant_id, product_id)
        REFERENCES catalog.products (tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT product_attributes_definition_fk FOREIGN KEY (tenant_id, definition_id)
        REFERENCES catalog.attribute_definitions (tenant_id, id)
);

CREATE TABLE catalog.product_categories (
    tenant_id      UUID NOT NULL,
    product_id     UUID NOT NULL,
    category_id    UUID NOT NULL,
    PRIMARY KEY (tenant_id, product_id, category_id),
    CONSTRAINT product_categories_product_fk FOREIGN KEY (tenant_id, product_id)
        REFERENCES catalog.products (tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT product_categories_category_fk FOREIGN KEY (tenant_id, category_id)
        REFERENCES catalog.categories (tenant_id, id) ON DELETE CASCADE
);

-- SKU（option_values 为该 SKU 的选项选择快照，含自由文本选项）
CREATE TABLE catalog.skus (
    tenant_id               UUID NOT NULL,
    id                      UUID NOT NULL,
    product_id              UUID NOT NULL,
    sku_code                TEXT NOT NULL,
    name                    TEXT,
    price_minor             BIGINT NOT NULL CHECK (price_minor >= 0),
    compare_at_price_minor  BIGINT CHECK (compare_at_price_minor IS NULL OR compare_at_price_minor >= 0),
    currency                TEXT NOT NULL,
    option_values           JSONB NOT NULL DEFAULT '[]'::jsonb,
    image_url               TEXT,
    position                INTEGER NOT NULL DEFAULT 0,
    version                 BIGINT NOT NULL DEFAULT 1,
    created_at              TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at              TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT skus_tenant_code_key UNIQUE (tenant_id, sku_code),
    CONSTRAINT skus_product_fk FOREIGN KEY (tenant_id, product_id)
        REFERENCES catalog.products (tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX skus_product_idx ON catalog.skus (tenant_id, product_id, position);

-- slug 变更后的 301 重定向
CREATE TABLE catalog.slug_redirects (
    tenant_id      UUID NOT NULL,
    id             UUID NOT NULL,
    entity_type    TEXT NOT NULL CHECK (entity_type IN ('product', 'collection', 'page', 'article')),
    entity_id      UUID,
    locale         TEXT NOT NULL DEFAULT 'en',
    from_path      TEXT NOT NULL,
    to_path        TEXT NOT NULL,
    status_code    INTEGER NOT NULL DEFAULT 301 CHECK (status_code IN (301, 302, 308)),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT slug_redirects_from_key UNIQUE (tenant_id, from_path, locale)
);

-- +goose Down
DROP TABLE IF EXISTS catalog.slug_redirects;
DROP TABLE IF EXISTS catalog.skus;
DROP TABLE IF EXISTS catalog.product_categories;
DROP TABLE IF EXISTS catalog.product_attributes;
DROP TABLE IF EXISTS catalog.product_option_values;
DROP TABLE IF EXISTS catalog.product_options;
DROP TABLE IF EXISTS catalog.product_images;
DROP TABLE IF EXISTS catalog.product_translations;
DROP TABLE IF EXISTS catalog.products;
DROP TABLE IF EXISTS catalog.attribute_definitions;
DROP TABLE IF EXISTS catalog.categories;
DROP SCHEMA IF EXISTS catalog;
