-- owner: catalog
-- spec: REQ-NICESHOPLY-016, DEBT-M1-008, ADR-012

-- +goose Up
-- 商品全文检索向量（RFC-2027-001）：
-- 按各语言分别建在 product_translations 上（名称 A / 描述 B / SEO 标题 C），由数据库自动维护，无需触发器。
-- P-008 中文分词方案未拍板：使用 simple 配置（连续 CJK 字符按单 token 处理），
-- 服务端同时保留名称 ILIKE 子串回退，保证中文/子串关键词仍可命中。
ALTER TABLE catalog.product_translations
    ADD COLUMN IF NOT EXISTS search_vector tsvector
    GENERATED ALWAYS AS (
        setweight(to_tsvector('simple'::regconfig, coalesce(name, '')), 'A') ||
        setweight(to_tsvector('simple'::regconfig, coalesce(description, '')), 'B') ||
        setweight(to_tsvector('simple'::regconfig, coalesce(seo_title, '')), 'C')
    ) STORED;
CREATE INDEX IF NOT EXISTS product_translations_search_idx
    ON catalog.product_translations USING GIN (search_vector);

-- 价格筛选（任一 SKU price_minor 落在区间）与价格排序（商品最低 SKU 价）
CREATE INDEX IF NOT EXISTS skus_tenant_product_price_idx
    ON catalog.skus (tenant_id, product_id, price_minor);

-- +goose Down
DROP INDEX IF EXISTS catalog.skus_tenant_product_price_idx;
DROP INDEX IF EXISTS catalog.product_translations_search_idx;
ALTER TABLE catalog.product_translations DROP COLUMN IF EXISTS search_vector;
