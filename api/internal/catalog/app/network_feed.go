package app

import (
	"context"
	"strings"
	"time"

	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
)

// NetworkFeedProduct 是 catalog 提供给 networkconnector 模块的只读投影，
// 用于构建 Connector v1 FeedItem / product.changed 事件载荷（不暴露 catalog 表结构）。
type NetworkFeedProduct struct {
	ID          string
	Status      string
	Handle      string
	Title       string
	Description string
	Category    string
	HasPrice    bool
	PriceMinor  int64
	Currency    string
	InStock     bool
	UpdatedAt   time.Time
	Version     int64
}

const networkFeedSelect = `
	SELECT p.id::text, p.status, p.handle, p.version, p.updated_at,
	       COALESCE(t.name, p.handle) AS title,
	       COALESCE(t.description, '') AS description,
	       COALESCE(cat.handle, '') AS category,
	       sk.price_minor, sk.currency
	FROM catalog.products p
	LEFT JOIN LATERAL (
		SELECT tr.name, tr.description
		FROM catalog.product_translations tr
		WHERE tr.tenant_id = p.tenant_id AND tr.product_id = p.id
		ORDER BY CASE WHEN tr.locale = 'en' THEN 0 WHEN tr.locale LIKE 'en-%' THEN 1 ELSE 2 END, tr.locale
		LIMIT 1
	) t ON TRUE
	LEFT JOIN LATERAL (
		SELECT c.handle
		FROM catalog.product_categories pc
		JOIN catalog.categories c ON c.tenant_id = pc.tenant_id AND c.id = pc.category_id
		WHERE pc.tenant_id = p.tenant_id AND pc.product_id = p.id
		ORDER BY c.position ASC, c.handle ASC
		LIMIT 1
	) cat ON TRUE
	LEFT JOIN LATERAL (
		SELECT s.price_minor, s.currency
		FROM catalog.skus s
		WHERE s.tenant_id = p.tenant_id AND s.product_id = p.id
		ORDER BY s.price_minor ASC, s.id ASC
		LIMIT 1
	) sk ON TRUE`

// ListNetworkFeedProducts 按商品 ID 升序分页返回已上架（published）商品，供 Connector 全量同步生成 Feed 批次。
// afterCursor 为空表示第一页；返回的 nextCursor 为空表示无后续页。limit 上限 500。
func (s *Service) ListNetworkFeedProducts(ctx context.Context, tenantID, afterCursor string, limit int) ([]NetworkFeedProduct, string, error) {
	if limit <= 0 || limit > 500 {
		limit = 500
	}
	var cursor any
	if c := ids.Normalize(afterCursor); c != "" {
		cursor = c
	}
	rows, err := s.D.Q(ctx).Query(ctx, networkFeedSelect+`
		WHERE p.tenant_id = $1::uuid AND p.status = 'published'
		  AND ($2::uuid IS NULL OR p.id > $2::uuid)
		ORDER BY p.id ASC
		LIMIT $3`, tenantID, cursor, limit+1)
	if err != nil {
		return nil, "", err
	}
	items := make([]NetworkFeedProduct, 0, limit+1)
	for rows.Next() {
		var p NetworkFeedProduct
		var priceMinor *int64
		var currency *string
		if err := rows.Scan(&p.ID, &p.Status, &p.Handle, &p.Version, &p.UpdatedAt,
			&p.Title, &p.Description, &p.Category, &priceMinor, &currency); err != nil {
			rows.Close()
			return nil, "", err
		}
		if priceMinor != nil && currency != nil {
			p.HasPrice = true
			p.PriceMinor = *priceMinor
			p.Currency = *currency
		}
		items = append(items, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(items) > limit {
		items = items[:limit]
		next = items[len(items)-1].ID
	}
	if err := s.hydrateNetworkFeedStock(ctx, tenantID, items); err != nil {
		return nil, "", err
	}
	return items, next, nil
}

// GetNetworkFeedProduct 读取单个商品（任意状态）的 Feed 只读投影；商品不存在返回 (nil, nil)。
func (s *Service) GetNetworkFeedProduct(ctx context.Context, tenantID, productID string) (*NetworkFeedProduct, error) {
	id := ids.Normalize(productID)
	if id == "" {
		return nil, nil
	}
	var p NetworkFeedProduct
	var priceMinor *int64
	var currency *string
	err := s.D.Q(ctx).QueryRow(ctx, networkFeedSelect+`
		WHERE p.tenant_id = $1::uuid AND p.id = $2::uuid`, tenantID, id).Scan(
		&p.ID, &p.Status, &p.Handle, &p.Version, &p.UpdatedAt,
		&p.Title, &p.Description, &p.Category, &priceMinor, &currency)
	if err != nil {
		if db.IsNoRows(err) {
			return nil, nil
		}
		return nil, err
	}
	if priceMinor != nil && currency != nil {
		p.HasPrice = true
		p.PriceMinor = *priceMinor
		p.Currency = *currency
	}
	items := []NetworkFeedProduct{p}
	if err := s.hydrateNetworkFeedStock(ctx, tenantID, items); err != nil {
		return nil, err
	}
	return &items[0], nil
}

// hydrateNetworkFeedStock 通过库存模块只读接口汇总每个商品是否有可售库存（不在 catalog SQL 中直接查询 inventory 表）。
func (s *Service) hydrateNetworkFeedStock(ctx context.Context, tenantID string, items []NetworkFeedProduct) error {
	if len(items) == 0 || s.Stock == nil {
		return nil
	}
	productIDs := make([]string, 0, len(items))
	for _, it := range items {
		productIDs = append(productIDs, it.ID)
	}
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT product_id::text, id::text
		FROM catalog.skus
		WHERE tenant_id = $1::uuid AND product_id = ANY(string_to_array($2, ',')::uuid[])
		ORDER BY product_id, position, id`, tenantID, strings.Join(productIDs, ","))
	if err != nil {
		return err
	}
	skuToProduct := map[string]string{}
	skuIDs := make([]string, 0)
	for rows.Next() {
		var pid, skuID string
		if err := rows.Scan(&pid, &skuID); err != nil {
			rows.Close()
			return err
		}
		skuToProduct[skuID] = pid
		skuIDs = append(skuIDs, skuID)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(skuIDs) == 0 {
		return nil
	}
	// 库存模块按 ctx 中的租户读取库存；显式传入 tenantID 的调用方（如 worker）可能使用不同上下文。
	stockCtx := tenant.WithTenant(ctx, tenantID)
	avail, err := s.Stock.AvailableMap(stockCtx, skuIDs)
	if err != nil {
		return err
	}
	total := map[string]int64{}
	for skuID, pid := range skuToProduct {
		total[pid] += avail[skuID]
	}
	for i := range items {
		items[i].InStock = total[items[i].ID] > 0
	}
	return nil
}
