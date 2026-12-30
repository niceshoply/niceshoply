// Package app 实现库存应用服务：原子预占、提交、释放、回补、调整与流水（所有查询带 tenant_id）。
package app

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/audit"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
)

// DefaultWarehouse 默认仓库。
const DefaultWarehouse = "default"

// Service 库存应用服务。
type Service struct {
	D   *db.DB
	Now func() time.Time
	// SKUExists 校验 SKU 属于当前租户（由组合根注入 catalog 模块能力，避免跨模块直接查表）。
	SKUExists func(ctx context.Context, skuID string) (bool, error)
}

// New 创建库存服务。
func New(d *db.DB) *Service { return &Service{D: d, Now: time.Now} }

// Line 预占行。
type Line struct {
	SkuID    string
	Quantity int64
}

// InitLevel 初始化 SKU 库存余额（幂等：已存在则忽略）。
func (s *Service) InitLevel(ctx context.Context, skuID string, onHand int64) error {
	if onHand < 0 {
		return apperr.New(apperr.CodeOutOfRange, "initial_on_hand must be >= 0")
	}
	tenantID := tenant.FromContext(ctx)
	_, err := s.D.Q(ctx).Exec(ctx, `
		INSERT INTO inventory.levels (tenant_id, sku_id, warehouse_id, on_hand, reserved)
		VALUES ($1::uuid, $2::uuid, $3, $4, 0)
		ON CONFLICT (tenant_id, sku_id, warehouse_id) DO NOTHING`,
		tenantID, skuID, DefaultWarehouse, onHand)
	if err == nil && onHand > 0 {
		_ = s.writeLedger(ctx, skuID, onHand, 0, "init", "sku:"+skuID+":init:"+ids.New(), nil)
	}
	return err
}

func (s *Service) writeLedger(ctx context.Context, skuID string, deltaOnHand, deltaReserved int64, reason, businessKey string, orderID *string) error {
	tenantID := tenant.FromContext(ctx)
	var oid any
	if orderID != nil {
		oid = *orderID
	}
	_, err := s.D.Q(ctx).Exec(ctx, `
		INSERT INTO inventory.ledger (tenant_id, id, sku_id, warehouse_id, delta_on_hand, delta_reserved, reason, business_key, order_id)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6, $7, $8, $9::uuid)
		ON CONFLICT (tenant_id, business_key) DO NOTHING`,
		tenantID, ids.New(), skuID, DefaultWarehouse, deltaOnHand, deltaReserved, reason, businessKey, oid)
	return err
}

// AvailableMap 返回多个 SKU 的可售量（缺失为 0）。
func (s *Service) AvailableMap(ctx context.Context, skuIDs []string) (map[string]int64, error) {
	out := map[string]int64{}
	if len(skuIDs) == 0 {
		return out, nil
	}
	tenantID := tenant.FromContext(ctx)
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT sku_id::text, GREATEST(on_hand - reserved, 0)
		FROM inventory.levels
		WHERE tenant_id = $1::uuid AND warehouse_id = $2 AND sku_id = ANY(string_to_array($3, ',')::uuid[])`,
		tenantID, DefaultWarehouse, strings.Join(skuIDs, ","))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var avail int64
		if err := rows.Scan(&id, &avail); err != nil {
			return nil, err
		}
		out[id] = avail
	}
	return out, rows.Err()
}

// GetLevel 读取单个 SKU 库存。
func (s *Service) GetLevel(ctx context.Context, skuID string) (onHand, reserved int64, err error) {
	tenantID := tenant.FromContext(ctx)
	err = s.D.Q(ctx).QueryRow(ctx, `
		SELECT on_hand, reserved FROM inventory.levels
		WHERE tenant_id = $1::uuid AND sku_id = $2::uuid AND warehouse_id = $3`,
		tenantID, skuID, DefaultWarehouse).Scan(&onHand, &reserved)
	if err != nil {
		if db.IsNoRows(err) {
			return 0, 0, nil
		}
		return 0, 0, err
	}
	return onHand, reserved, nil
}

// Reserve 原子预占：逐 SKU 条件更新（on_hand - reserved >= qty），全部成功才算成功；失败返回 STOCK_UNAVAILABLE 并回滚事务。
// 必须在事务中调用（InTx）；本函数不自行开启事务，错误由调用方回滚。
func (s *Service) Reserve(ctx context.Context, orderID string, lines []Line, expiresAt time.Time) error {
	tenantID := tenant.FromContext(ctx)
	sorted := append([]Line(nil), lines...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].SkuID < sorted[j].SkuID })
	for _, l := range sorted {
		if l.Quantity <= 0 {
			return apperr.Validation("items", "quantity must be positive")
		}
		// 原子条件更新：库存不足时 RowsAffected=0（由数据库行锁保证并发不超卖）
		tag, err := s.D.Q(ctx).Exec(ctx, `
			UPDATE inventory.levels
			SET reserved = reserved + $4, updated_at = now()
			WHERE tenant_id = $1::uuid AND sku_id = $2::uuid AND warehouse_id = $3
			  AND on_hand - reserved >= $4`,
			tenantID, l.SkuID, DefaultWarehouse, l.Quantity)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.New(apperr.CodeStockUnavailable, "insufficient stock for sku "+l.SkuID)
		}
		if _, err := s.D.Q(ctx).Exec(ctx, `
			INSERT INTO inventory.reservations (tenant_id, id, sku_id, warehouse_id, order_id, quantity, status, expires_at)
			VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5::uuid, $6, 'reserved', $7)
			ON CONFLICT (tenant_id, order_id, sku_id, warehouse_id) DO NOTHING`,
			tenantID, ids.New(), l.SkuID, DefaultWarehouse, orderID, l.Quantity, expiresAt); err != nil {
			return err
		}
		if err := s.writeLedger(ctx, l.SkuID, 0, l.Quantity, "reserve", "order:"+orderID+":reserve:"+l.SkuID, &orderID); err != nil {
			return err
		}
	}
	return nil
}

// Commit 支付成功后提交预占：on_hand -= qty，reserved -= qty，预占状态 → committed。幂等。
func (s *Service) Commit(ctx context.Context, orderID string) error {
	return s.settleReservations(ctx, orderID, "committed", "commit")
}

// Release 取消/超时释放预占：reserved -= qty，预占状态 → released。幂等。
func (s *Service) Release(ctx context.Context, orderID, reason string) error {
	return s.settleReservations(ctx, orderID, "released", "release")
}

func (s *Service) settleReservations(ctx context.Context, orderID, target, reason string) error {
	tenantID := tenant.FromContext(ctx)
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT id::text, sku_id::text, quantity FROM inventory.reservations
		WHERE tenant_id = $1::uuid AND order_id = $2::uuid AND status = 'reserved'
		ORDER BY sku_id FOR UPDATE`, tenantID, orderID)
	if err != nil {
		return err
	}
	type res struct {
		id, skuID string
		qty       int64
	}
	var list []res
	for rows.Next() {
		var r res
		if err := rows.Scan(&r.id, &r.skuID, &r.qty); err != nil {
			rows.Close()
			return err
		}
		list = append(list, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, r := range list {
		if target == "committed" {
			tag, err := s.D.Q(ctx).Exec(ctx, `
				UPDATE inventory.levels SET on_hand = on_hand - $4, reserved = reserved - $4, updated_at = now()
				WHERE tenant_id = $1::uuid AND sku_id = $2::uuid AND warehouse_id = $3 AND reserved >= $4 AND on_hand >= $4`,
				tenantID, r.skuID, DefaultWarehouse, r.qty)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return apperr.New(apperr.CodeConflictState, "inventory reservation inconsistent")
			}
			if err := s.writeLedger(ctx, r.skuID, -r.qty, -r.qty, reason, "order:"+orderID+":"+reason+":"+r.skuID, &orderID); err != nil {
				return err
			}
		} else {
			tag, err := s.D.Q(ctx).Exec(ctx, `
				UPDATE inventory.levels SET reserved = reserved - $4, updated_at = now()
				WHERE tenant_id = $1::uuid AND sku_id = $2::uuid AND warehouse_id = $3 AND reserved >= $4`,
				tenantID, r.skuID, DefaultWarehouse, r.qty)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return apperr.New(apperr.CodeConflictState, "inventory reservation inconsistent")
			}
			if err := s.writeLedger(ctx, r.skuID, 0, -r.qty, reason, "order:"+orderID+":"+reason+":"+r.skuID, &orderID); err != nil {
				return err
			}
		}
		if _, err := s.D.Q(ctx).Exec(ctx, `
			UPDATE inventory.reservations SET status = $3, updated_at = now()
			WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, r.id, target); err != nil {
			return err
		}
	}
	return nil
}

// RestockItem 退款回补库存（幂等键由调用方提供，如 refund:{refundID}:restock:{skuID}）。
func (s *Service) RestockItem(ctx context.Context, orderID, skuID string, qty int64, businessKey string) error {
	tenantID := tenant.FromContext(ctx)
	if qty <= 0 {
		return nil
	}
	var exists bool
	if err := s.D.Q(ctx).QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM inventory.ledger WHERE tenant_id = $1::uuid AND business_key = $2)`,
		tenantID, businessKey).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	_, err := s.D.Q(ctx).Exec(ctx, `
		INSERT INTO inventory.levels (tenant_id, sku_id, warehouse_id, on_hand, reserved)
		VALUES ($1::uuid, $2::uuid, $3, $4, 0)
		ON CONFLICT (tenant_id, sku_id, warehouse_id)
		DO UPDATE SET on_hand = inventory.levels.on_hand + EXCLUDED.on_hand, updated_at = now()`,
		tenantID, skuID, DefaultWarehouse, qty)
	if err != nil {
		return err
	}
	return s.writeLedger(ctx, skuID, qty, 0, "refund_restock", businessKey, &orderID)
}

// AdjustInput 库存调整入参。
type AdjustInput struct {
	DeltaOnHand int64
	Reason      string
	ActorID     string
	RequestID   string
	IP          string
}

// Adjust 调整 on_hand（乐观条件更新：调整后 on_hand >= reserved 且 >= 0），写流水与审计。
func (s *Service) Adjust(ctx context.Context, skuID string, in AdjustInput) (onHand, reserved int64, err error) {
	tenantID := tenant.FromContext(ctx)
	if in.DeltaOnHand == 0 {
		return 0, 0, apperr.Validation("delta_on_hand", "must not be zero")
	}
	if in.Reason == "" {
		return 0, 0, apperr.Required("reason")
	}
	if s.SKUExists != nil {
		ok, err := s.SKUExists(ctx, skuID)
		if err != nil {
			return 0, 0, err
		}
		if !ok {
			return 0, 0, apperr.NotFound("sku not found")
		}
	}
	err = s.D.InTx(ctx, func(ctx context.Context) error {
		var beforeOnHand, beforeReserved int64
		err := s.D.Q(ctx).QueryRow(ctx, `
			SELECT on_hand, reserved FROM inventory.levels
			WHERE tenant_id = $1::uuid AND sku_id = $2::uuid AND warehouse_id = $3 FOR UPDATE`,
			tenantID, skuID, DefaultWarehouse).Scan(&beforeOnHand, &beforeReserved)
		if err != nil {
			if db.IsNoRows(err) {
				// 未初始化库存的 SKU：允许正数调整时创建
				if in.DeltaOnHand < 0 {
					return apperr.New(apperr.CodeOutOfRange, "adjustment would make stock negative")
				}
				if _, err := s.D.Q(ctx).Exec(ctx, `
					INSERT INTO inventory.levels (tenant_id, sku_id, warehouse_id, on_hand, reserved)
					VALUES ($1::uuid, $2::uuid, $3, 0, 0) ON CONFLICT (tenant_id, sku_id, warehouse_id) DO NOTHING`,
					tenantID, skuID, DefaultWarehouse); err != nil {
					return err
				}
				beforeOnHand, beforeReserved = 0, 0
			} else {
				return err
			}
		}
		if beforeOnHand+in.DeltaOnHand < beforeReserved || beforeOnHand+in.DeltaOnHand < 0 {
			return apperr.New(apperr.CodeOutOfRange, "adjustment would make on_hand less than reserved or zero")
		}
		tag, err := s.D.Q(ctx).Exec(ctx, `
			UPDATE inventory.levels SET on_hand = on_hand + $4, updated_at = now()
			WHERE tenant_id = $1::uuid AND sku_id = $2::uuid AND warehouse_id = $3 AND on_hand + $4 >= reserved AND on_hand + $4 >= 0`,
			tenantID, skuID, DefaultWarehouse, in.DeltaOnHand)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.New(apperr.CodeOutOfRange, "adjustment would make on_hand less than reserved or zero")
		}
		onHand = beforeOnHand + in.DeltaOnHand
		reserved = beforeReserved
		bk := "adjust:" + ids.New()
		if err := s.writeLedger(ctx, skuID, in.DeltaOnHand, 0, "adjust:"+in.Reason, bk, nil); err != nil {
			return err
		}
		return audit.Write(ctx, s.D, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorAdmin, ActorID: in.ActorID,
			Action: "inventory.adjusted", ResourceType: "inventory", ResourceID: skuID,
			Before:    map[string]any{"on_hand": beforeOnHand, "reserved": beforeReserved},
			After:     map[string]any{"on_hand": onHand, "reserved": reserved, "reason": in.Reason},
			RequestID: in.RequestID, IP: in.IP,
		})
	})
	if err != nil {
		return 0, 0, err
	}
	return onHand, reserved, nil
}

// LevelRow 管理端库存列表行。
type LevelRow struct {
	SkuID       string
	SkuCode     string
	WarehouseID string
	OnHand      int64
	Reserved    int64
	UpdatedAt   time.Time
}

// List 管理端库存列表（按 sku_id 游标）。
func (s *Service) List(ctx context.Context, limit int, afterSkuID string) ([]LevelRow, string, error) {
	tenantID := tenant.FromContext(ctx)
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT l.sku_id::text, COALESCE(s.sku_code, ''), l.warehouse_id, l.on_hand, l.reserved, l.updated_at
		FROM inventory.levels l
		LEFT JOIN catalog.skus s ON s.tenant_id = l.tenant_id AND s.id = l.sku_id
		WHERE l.tenant_id = $1::uuid AND ($2 = '' OR l.sku_id > $2::uuid)
		ORDER BY l.sku_id LIMIT $3`, tenantID, afterSkuID, limit+1)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := []LevelRow{}
	for rows.Next() {
		var r LevelRow
		if err := rows.Scan(&r.SkuID, &r.SkuCode, &r.WarehouseID, &r.OnHand, &r.Reserved, &r.UpdatedAt); err != nil {
			return nil, "", err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		next = out[len(out)-1].SkuID
	}
	return out, next, nil
}

// ReserveInternals 供测试使用的 JSON 序列化辅助（无业务含义）。
func MarshalSelections(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
