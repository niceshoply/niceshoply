package app

import (
	"context"
	"sort"
	"strings"
	"time"

	"niceshoply/api/internal/catalog/domain"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/flags"
	"niceshoply/api/internal/platform/tenant"
)

// ListPublicProducts 公开商品列表（仅 published；支持关键字、分类 handle、游标）。
func (s *Service) ListPublicProducts(ctx context.Context, locale, query, collectionHandle string, limit int, cursor string) ([]domain.Product, string, error) {
	tenantID := tenant.FromContext(ctx)
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	var curTime time.Time
	curID := "00000000-0000-0000-0000-000000000000"
	if cursor != "" {
		t, id, err := decodeCursor(cursor)
		if err != nil {
			return nil, "", err
		}
		curTime, curID = t, id
	}
	q := strings.TrimSpace(query)
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT p.id::text, p.created_at FROM catalog.products p
		WHERE p.tenant_id = $1::uuid AND p.status = 'published'
		  AND ($2 = '' OR EXISTS (
		        SELECT 1 FROM catalog.product_translations t
		        WHERE t.tenant_id = p.tenant_id AND t.product_id = p.id AND t.name ILIKE '%' || $2 || '%'))
		  AND ($3 = '' OR EXISTS (
		        SELECT 1 FROM catalog.product_categories pc
		        JOIN catalog.categories c ON c.tenant_id = pc.tenant_id AND c.id = pc.category_id
		        WHERE pc.tenant_id = p.tenant_id AND pc.product_id = p.id AND c.handle = $3 AND c.is_published = TRUE))
		  AND ($4 = '' OR (p.created_at, p.id) < ($5, $6::uuid))
		ORDER BY p.created_at DESC, p.id DESC
		LIMIT $7`, tenantID, q, collectionHandle, cursor, curTime, curID, limit+1)
	if err != nil {
		return nil, "", err
	}
	type item struct {
		id        string
		createdAt time.Time
	}
	var items []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.id, &it.createdAt); err != nil {
			rows.Close()
			return nil, "", err
		}
		items = append(items, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(items) > limit {
		items = items[:limit]
		last := items[len(items)-1]
		next = encodeCursor(last.createdAt, last.id)
	}
	out := make([]domain.Product, 0, len(items))
	for _, it := range items {
		p, err := s.loadProduct(ctx, it.id)
		if err != nil {
			return nil, "", err
		}
		out = append(out, *p)
	}
	return out, next, nil
}

// SearchPublicProducts 商品搜索；catalog.search_v2 开启时按本地化名称排序（特性开关示范）。
func (s *Service) SearchPublicProducts(ctx context.Context, locale, q string, limit int, cursor string) ([]domain.Product, string, error) {
	if strings.TrimSpace(q) == "" {
		return nil, "", apperr.Required("q")
	}
	products, next, err := s.ListPublicProducts(ctx, locale, q, "", limit, cursor)
	if err != nil {
		return nil, "", err
	}
	if s.Flags != nil && s.Flags.Evaluate(ctx, tenant.FromContext(ctx), flags.CatalogSearchV2).Enabled {
		sort.SliceStable(products, func(i, j int) bool {
			ni := domain.PickTranslation(products[i].Translations, locale).Name
			nj := domain.PickTranslation(products[j].Translations, locale).Name
			return strings.ToLower(ni) < strings.ToLower(nj)
		})
		next = ""
	}
	return products, next, nil
}

// GetPublicProduct 公开商品详情（仅 published；未发布/不存在统一 404）。
func (s *Service) GetPublicProduct(ctx context.Context, id, locale string) (*domain.Product, error) {
	p, err := s.loadProduct(ctx, id)
	if err != nil {
		return nil, err
	}
	if p.Status != "published" {
		return nil, apperr.NotFound("product not found")
	}
	return p, nil
}

// Recommendations 相关推荐：同分类其他已发布商品，不足时以最新商品补齐。
func (s *Service) Recommendations(ctx context.Context, productID, locale string, limit int) ([]domain.Product, error) {
	tenantID := tenant.FromContext(ctx)
	if limit <= 0 || limit > 12 {
		limit = 4
	}
	p, err := s.loadProduct(ctx, productID)
	if err != nil {
		return nil, err
	}
	if p.Status != "published" {
		return nil, apperr.NotFound("product not found")
	}
	seen := map[string]bool{productID: true}
	out := []domain.Product{}
	addIDs := func(ids []string) error {
		for _, id := range ids {
			if len(out) >= limit || seen[id] {
				continue
			}
			seen[id] = true
			q, err := s.loadProduct(ctx, id)
			if err != nil {
				return err
			}
			if q.Status == "published" {
				out = append(out, *q)
			}
		}
		return nil
	}
	if len(p.CategoryIDs) > 0 {
		rows, err := s.D.Q(ctx).Query(ctx, `
			SELECT p.id::text FROM catalog.products p
			JOIN catalog.product_categories pc ON pc.tenant_id = p.tenant_id AND pc.product_id = p.id
			WHERE p.tenant_id = $1::uuid AND p.status = 'published' AND pc.category_id = $2::uuid AND p.id <> $3::uuid
			ORDER BY p.created_at DESC LIMIT $4`, tenantID, p.CategoryIDs[0], productID, limit)
		if err != nil {
			return nil, err
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			ids = append(ids, id)
		}
		rows.Close()
		if err := addIDs(ids); err != nil {
			return nil, err
		}
	}
	if len(out) < limit {
		rows, err := s.D.Q(ctx).Query(ctx, `
			SELECT id::text FROM catalog.products
			WHERE tenant_id = $1::uuid AND status = 'published' AND id <> $2::uuid
			ORDER BY created_at DESC LIMIT $3`, tenantID, productID, limit*2)
		if err != nil {
			return nil, err
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			ids = append(ids, id)
		}
		rows.Close()
		if err := addIDs(ids); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ListPublicCollections 公开分类列表（仅 is_published）。
func (s *Service) ListPublicCollections(ctx context.Context) ([]domain.Category, error) {
	tenantID := tenant.FromContext(ctx)
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT `+categoryCols+` FROM catalog.categories
		WHERE tenant_id = $1::uuid AND is_published = TRUE ORDER BY position, handle`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.Category{}
	for rows.Next() {
		c, err := scanCategory(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// GetPublicCollection 按 handle 获取已发布分类。
func (s *Service) GetPublicCollection(ctx context.Context, handle string) (*domain.Category, error) {
	tenantID := tenant.FromContext(ctx)
	c, err := scanCategory(s.D.Q(ctx).QueryRow(ctx, `
		SELECT `+categoryCols+` FROM catalog.categories
		WHERE tenant_id = $1::uuid AND handle = $2 AND is_published = TRUE`, tenantID, handle))
	if err != nil {
		if db.IsNoRows(err) {
			return nil, apperr.NotFound("collection not found")
		}
		return nil, err
	}
	return c, nil
}

// RedirectResult 重定向解析结果。
type RedirectResult struct {
	Found      bool
	To         string
	Status     int
	EntityType string
}

// ResolveRedirect 解析旧路径重定向：先查 slug_redirects（单跳），再判断当前有效路径。
func (s *Service) ResolveRedirect(ctx context.Context, path, locale string) (*RedirectResult, error) {
	tenantID := tenant.FromContext(ctx)
	if locale == "" {
		locale = "en"
	}
	path = strings.TrimSpace(path)
	var to, entityType string
	var status int
	err := s.D.Q(ctx).QueryRow(ctx, `
		SELECT to_path, status_code, entity_type FROM catalog.slug_redirects
		WHERE tenant_id = $1::uuid AND from_path = $2
		ORDER BY (locale = $3) DESC, created_at DESC LIMIT 1`, tenantID, path, locale).Scan(&to, &status, &entityType)
	if err == nil {
		return &RedirectResult{Found: true, To: to, Status: status, EntityType: entityType}, nil
	}
	if !db.IsNoRows(err) {
		return nil, err
	}
	// 当前有效路径
	if strings.HasPrefix(path, "/products/") {
		handle := strings.TrimPrefix(path, "/products/")
		var exists bool
		if err := s.D.Q(ctx).QueryRow(ctx, `
			SELECT EXISTS(SELECT 1 FROM catalog.products WHERE tenant_id = $1::uuid AND handle = $2 AND status = 'published')`,
			tenantID, handle).Scan(&exists); err != nil {
			return nil, err
		}
		if exists {
			return &RedirectResult{Found: true, To: path, Status: 200, EntityType: "product"}, nil
		}
	}
	if strings.HasPrefix(path, "/collections/") {
		handle := strings.TrimPrefix(path, "/collections/")
		var exists bool
		if err := s.D.Q(ctx).QueryRow(ctx, `
			SELECT EXISTS(SELECT 1 FROM catalog.categories WHERE tenant_id = $1::uuid AND handle = $2 AND is_published = TRUE)`,
			tenantID, handle).Scan(&exists); err != nil {
			return nil, err
		}
		if exists {
			return &RedirectResult{Found: true, To: path, Status: 200, EntityType: "collection"}, nil
		}
	}
	return &RedirectResult{Found: false}, nil
}
