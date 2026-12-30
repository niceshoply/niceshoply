-- owner: content
-- spec: REQ-050, ADR-012

-- +goose Up
CREATE SCHEMA IF NOT EXISTS content;

-- 静态页面（body_html 由服务端净化后存储）
CREATE TABLE content.pages (
    tenant_id       UUID NOT NULL,
    id              UUID NOT NULL,
    slug            TEXT NOT NULL,
    locale          TEXT NOT NULL DEFAULT 'en',
    title           TEXT NOT NULL,
    body_html       TEXT NOT NULL DEFAULT '',
    seo_title       TEXT,
    seo_description TEXT,
    status          TEXT NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'published')),
    published_at    TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT pages_tenant_slug_locale_key UNIQUE (tenant_id, slug, locale)
);

-- 博客文章
CREATE TABLE content.blog_posts (
    tenant_id       UUID NOT NULL,
    id              UUID NOT NULL,
    slug            TEXT NOT NULL,
    locale          TEXT NOT NULL DEFAULT 'en',
    title           TEXT NOT NULL,
    excerpt         TEXT NOT NULL DEFAULT '',
    body_html       TEXT NOT NULL DEFAULT '',
    author          TEXT NOT NULL DEFAULT '',
    tags            TEXT[] NOT NULL DEFAULT '{}',
    seo_title       TEXT,
    seo_description TEXT,
    status          TEXT NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'published')),
    published_at    TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT blog_posts_tenant_slug_locale_key UNIQUE (tenant_id, slug, locale)
);

-- +goose Down
DROP TABLE IF EXISTS content.blog_posts;
DROP TABLE IF EXISTS content.pages;
DROP SCHEMA IF EXISTS content;
