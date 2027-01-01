package app

import (
	"context"
	"sort"
	"strings"

	"niceshoply/api/internal/catalog/domain"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/flags"
	"niceshoply/api/internal/platform/tenant"
)

// PublicProductQuery 公开商品列表/搜索的结构化查询（RFC-2027-001）。Attributes 为原始 `key:value` 文本，由应用层解析校验。
type PublicProductQuery struct {
	Locale     string
	Keyword    string // listProducts: query；searchProducts: q（必填）
	Collection string
	Handle     string // listProducts: handle 别名精确过滤（RFC-2027-011）
	MinPrice   *int64
	MaxPrice   *int64
	Attributes []string
	Sort       string // 空 = 默认 newest（search_v2 开启时搜索按本地化名称单页排序）
	Limit      int
	Cursor     string
}

// ListPublicProducts 公开商品列表（仅 published；支持关键字、分类 handle、游标）。保留旧签名，内部走 SearchPort。
func (s *Service) ListPublicProducts(ctx context.Context, locale, query, collectionHandle string, limit int, cursor string) ([]domain.Product, string, error) {
	return s.ListPublicProductsFiltered(ctx, PublicProductQuery{Locale: locale, Keyword: query, Collection: collectionHandle, Limit: limit, Cursor: cursor})
}

// ListPublicProductsFiltered 公开商品列表：关键字、分类、价格区间、属性/选项过滤与排序（relevance 仅搜索接口可用）。
func (s *Service) ListPublicProductsFiltered(ctx context.Context, in PublicProductQuery) ([]domain.Product, string, error) {
	sortMode, err := ParseSearchSort(in.Sort, false, SortNewest)
	if err != nil {
		return nil, "", err
	}
	return s.searchPublic(ctx, in, sortMode)
}

// SearchPublicProducts 商品搜索（保留旧签名）。catalog.search_v2 开启时按本地化名称排序（特性开关示范）。
func (s *Service) SearchPublicProducts(ctx context.Context, locale, q string, limit int, cursor string) ([]domain.Product, string, error) {
	return s.SearchPublicProductsFiltered(ctx, PublicProductQuery{Locale: locale, Keyword: q, Limit: limit, Cursor: cursor})
}

// SearchPublicProductsFiltered 商品搜索：q 必填；默认 newest，可按 relevance/价格/名称排序并分页；
// 当 catalog.search_v2 开启且未显式传 sort 时，按最新取一页后按本地化名称升序单页返回（next_cursor 为空）。
func (s *Service) SearchPublicProductsFiltered(ctx context.Context, in PublicProductQuery) ([]domain.Product, string, error) {
	if strings.TrimSpace(in.Keyword) == "" {
		return nil, "", apperr.Required("q")
	}
	sortMode, err := ParseSearchSort(in.Sort, true, SortNewest)
	if err != nil {
		return nil, "", err
	}
	namePage := strings.TrimSpace(in.Sort) == "" && s.searchV2Enabled(ctx)
	if namePage {
		sortMode = SortNamePage
	}
	products, next, err := s.searchPublic(ctx, in, sortMode)
	if err != nil {
		return nil, "", err
	}
	if namePage {
		sort.SliceStable(products, func(i, j int) bool {
			ni := domain.PickTranslation(products[i].Translations, in.Locale).Name
			nj := domain.PickTranslation(products[j].Translations, in.Locale).Name
			return strings.ToLower(ni) < strings.ToLower(nj)
		})
		next = ""
	}
	return products, next, nil
}

func (s *Service) searchV2Enabled(ctx context.Context) bool {
	return s.Flags != nil && s.Flags.Evaluate(ctx, tenant.FromContext(ctx), flags.CatalogSearchV2).Enabled
}

// searchPublic 解析过滤条件后经 SearchPort 检索 published 商品 ID，再逐个加载商品详情。
func (s *Service) searchPublic(ctx context.Context, in PublicProductQuery, sortMode SearchSort) ([]domain.Product, string, error) {
	limit := in.Limit
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	if err := ValidatePriceRange(in.MinPrice, in.MaxPrice); err != nil {
		return nil, "", err
	}
	locale := strings.TrimSpace(in.Locale)
	if locale == "" {
		locale = "en"
	}
	var filters []AttributeFilter
	if len(in.Attributes) > 0 {
		defs, err := s.ListAttributes(ctx)
		if err != nil {
			return nil, "", err
		}
		if filters, err = ParseAttributeFilters(in.Attributes, defs); err != nil {
			return nil, "", err
		}
	}
	if s.Search == nil {
		return nil, "", apperr.New(apperr.CodeInternal, "search port not configured")
	}
	page, err := s.Search.Search(ctx, SearchQuery{
		TenantID: tenant.FromContext(ctx), Locale: locale, Keyword: strings.TrimSpace(in.Keyword),
		Collection: strings.TrimSpace(in.Collection), Handle: strings.TrimSpace(in.Handle),
		MinPrice: in.MinPrice, MaxPrice: in.MaxPrice,
		Attributes: filters, Sort: sortMode, Limit: limit, Cursor: in.Cursor,
	})
	if err != nil {
		return nil, "", err
	}
	out := make([]domain.Product, 0, len(page.IDs))
	for _, id := range page.IDs {
		p, err := s.loadProduct(ctx, id)
		if err != nil {
			if apperr.As(err) != nil && apperr.As(err).Code == apperr.CodeNotFound {
				continue // 检索与加载之间被删除/下架的商品跳过
			}
			return nil, "", err
		}
		if p.Status != "published" {
			continue
		}
		out = append(out, *p)
	}
	return out, page.Next, nil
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
