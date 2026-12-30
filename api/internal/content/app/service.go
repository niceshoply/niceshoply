// Package app 实现内容模块公开读取（页面/博客，按语言回退，输出净化后的 HTML）。
package app

import (
	"context"
	"encoding/base64"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	contentdomain "niceshoply/api/internal/content/domain"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
)

// Service 内容服务。
type Service struct {
	D *db.DB
}

// New 创建内容服务。
func New(d *db.DB) *Service { return &Service{D: d} }

// Page 页面。
type Page struct {
	ID             string
	Slug           string
	Locale         string
	Title          string
	BodyHTML       string
	SeoTitle       *string
	SeoDescription *string
	PublishedAt    time.Time
}

// BlogPost 博客文章。
type BlogPost struct {
	ID             string
	Slug           string
	Locale         string
	Title          string
	Excerpt        string
	BodyHTML       string
	Author         string
	Tags           []string
	SeoTitle       *string
	SeoDescription *string
	PublishedAt    time.Time
}

func normLocale(l string) string {
	l = strings.TrimSpace(l)
	if l == "" {
		return "en"
	}
	return l
}

// GetPage 读取已发布页面（语言回退：精确 → 主语言 → en）。
func (s *Service) GetPage(ctx context.Context, slug, locale string) (*Page, error) {
	tenantID := tenant.FromContext(ctx)
	locale = normLocale(locale)
	base := strings.ToLower(strings.Split(locale, "-")[0])
	var p Page
	err := s.D.Q(ctx).QueryRow(ctx, `
		SELECT id::text, slug, locale, title, body_html, seo_title, seo_description, COALESCE(published_at, updated_at)
		FROM content.pages
		WHERE tenant_id = $1::uuid AND slug = $2 AND status = 'published'
		ORDER BY (locale = $3) DESC, (lower(locale) = $4) DESC, (lower(locale) = 'en') DESC, locale
		LIMIT 1`, tenantID, slug, locale, base).
		Scan(&p.ID, &p.Slug, &p.Locale, &p.Title, &p.BodyHTML, &p.SeoTitle, &p.SeoDescription, &p.PublishedAt)
	if err != nil {
		if db.IsNoRows(err) {
			return nil, apperr.NotFound("page not found")
		}
		return nil, err
	}
	p.BodyHTML = contentdomain.Sanitize(p.BodyHTML)
	return &p, nil
}

func scanPost(row pgx.Row) (*BlogPost, error) {
	var b BlogPost
	err := row.Scan(&b.ID, &b.Slug, &b.Locale, &b.Title, &b.Excerpt, &b.BodyHTML, &b.Author, &b.Tags, &b.SeoTitle, &b.SeoDescription, &b.PublishedAt)
	if err != nil {
		return nil, err
	}
	if b.Tags == nil {
		b.Tags = []string{}
	}
	b.BodyHTML = contentdomain.Sanitize(b.BodyHTML)
	return &b, nil
}

// GetBlogPost 读取已发布文章。
func (s *Service) GetBlogPost(ctx context.Context, slug, locale string) (*BlogPost, error) {
	tenantID := tenant.FromContext(ctx)
	locale = normLocale(locale)
	base := strings.ToLower(strings.Split(locale, "-")[0])
	b, err := scanPost(s.D.Q(ctx).QueryRow(ctx, `
		SELECT id::text, slug, locale, title, excerpt, body_html, author, tags, seo_title, seo_description, COALESCE(published_at, updated_at)
		FROM content.blog_posts
		WHERE tenant_id = $1::uuid AND slug = $2 AND status = 'published'
		ORDER BY (locale = $3) DESC, (lower(locale) = $4) DESC, (lower(locale) = 'en') DESC, locale
		LIMIT 1`, tenantID, slug, locale, base))
	if err != nil {
		if db.IsNoRows(err) {
			return nil, apperr.NotFound("blog post not found")
		}
		return nil, err
	}
	return b, nil
}

// ListBlogPosts 已发布文章列表（游标）。
func (s *Service) ListBlogPosts(ctx context.Context, locale string, limit int, cursor string) ([]BlogPost, string, error) {
	tenantID := tenant.FromContext(ctx)
	locale = normLocale(locale)
	if limit <= 0 || limit > 50 {
		limit = 10
	}
	var curTime time.Time
	curID := "00000000-0000-0000-0000-000000000000"
	if cursor != "" {
		b, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil {
			return nil, "", apperr.InvalidFormat("cursor", "invalid cursor")
		}
		parts := strings.SplitN(string(b), "|", 2)
		if len(parts) != 2 || !ids.Valid(parts[1]) {
			return nil, "", apperr.InvalidFormat("cursor", "invalid cursor")
		}
		t, err := time.Parse(time.RFC3339Nano, parts[0])
		if err != nil {
			return nil, "", apperr.InvalidFormat("cursor", "invalid cursor")
		}
		curTime, curID = t, parts[1]
	}
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT id::text, slug, locale, title, excerpt, body_html, author, tags, seo_title, seo_description, COALESCE(published_at, updated_at), created_at
		FROM content.blog_posts
		WHERE tenant_id = $1::uuid AND status = 'published'
		  AND ($2 = '' OR (created_at, id) < ($3, $4::uuid))
		ORDER BY created_at DESC, id DESC LIMIT $5`, tenantID, cursor, curTime, curID, limit+1)
	if err != nil {
		return nil, "", err
	}
	type item struct {
		post      BlogPost
		createdAt time.Time
	}
	var list []item
	for rows.Next() {
		var b BlogPost
		var created time.Time
		var body string
		if err := rows.Scan(&b.ID, &b.Slug, &b.Locale, &b.Title, &b.Excerpt, &body, &b.Author, &b.Tags, &b.SeoTitle, &b.SeoDescription, &b.PublishedAt, &created); err != nil {
			rows.Close()
			return nil, "", err
		}
		b.BodyHTML = contentdomain.Sanitize(body)
		if b.Tags == nil {
			b.Tags = []string{}
		}
		list = append(list, item{post: b, createdAt: created})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(list) > limit {
		list = list[:limit]
		last := list[len(list)-1]
		next = base64.RawURLEncoding.EncodeToString([]byte(last.createdAt.UTC().Format(time.RFC3339Nano) + "|" + last.post.ID))
	}
	out := make([]BlogPost, 0, len(list))
	for _, it := range list {
		out = append(out, it.post)
	}
	return out, next, nil
}
