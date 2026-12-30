package app

import (
	"context"
	"time"

	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/tenant"
)

// GetLevelRow 读取单个 SKU 的库存行（含 sku_code）。
func (s *Service) GetLevelRow(ctx context.Context, skuID string) (*LevelRow, error) {
	tenantID := tenant.FromContext(ctx)
	var r LevelRow
	err := s.D.Q(ctx).QueryRow(ctx, `
		SELECT l.sku_id::text, COALESCE(s.sku_code, ''), l.warehouse_id, l.on_hand, l.reserved, l.updated_at
		FROM inventory.levels l
		LEFT JOIN catalog.skus s ON s.tenant_id = l.tenant_id AND s.id = l.sku_id
		WHERE l.tenant_id = $1::uuid AND l.sku_id = $2::uuid AND l.warehouse_id = $3`, tenantID, skuID, DefaultWarehouse).
		Scan(&r.SkuID, &r.SkuCode, &r.WarehouseID, &r.OnHand, &r.Reserved, &r.UpdatedAt)
	if err != nil {
		if db.IsNoRows(err) {
			return nil, nil
		}
		return nil, err
	}
	return &r, nil
}

var _ = time.Now
