// Package app 实现购物车应用服务：游客车/会员车、加购、改量、删除、登录合并（按 SKU+选项 合并数量）。
package app

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"

	cartdomain "niceshoply/api/internal/cart/domain"
	catalogapp "niceshoply/api/internal/catalog/app"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/secure"
	"niceshoply/api/internal/platform/tenant"
	pricingapp "niceshoply/api/internal/pricing/app"
)

// Catalog 目录能力接口（由 catalog/app 实现）。
type Catalog interface {
	ResolveSKU(ctx context.Context, skuID string, inputs []catalogapp.OptionSelectionInput, locale string) (*catalogapp.ResolvedSKU, error)
}

// StockReader 库存可售量（由 inventory/app 实现）。
type StockReader interface {
	AvailableMap(ctx context.Context, skuIDs []string) (map[string]int64, error)
}

// Service 购物车服务。
type Service struct {
	D       *db.DB
	Catalog Catalog
	Pricing *pricingapp.Service
	Stock   StockReader
	Now     func() time.Time
}

// New 创建购物车服务。
func New(d *db.DB, cat Catalog, pr *pricingapp.Service, stock StockReader) *Service {
	return &Service{D: d, Catalog: cat, Pricing: pr, Stock: stock, Now: time.Now}
}

// ItemView 购物车行视图。
type ItemView struct {
	ID                string
	SkuID             string
	ProductID         string
	ProductName       string
	SkuCode           string
	ImageURL          *string
	Options           []catalogapp.Selection
	Quantity          int
	UnitPriceMinor    int64
	Currency          string
	LineTotalMinor    int64
	Available         bool
	PriceChanged      bool
	UnitPriceSnapshot int64
	OptionsKey        string
}

// View 购物车视图。
type View struct {
	ID                 string
	CartToken          string
	Currency           string
	Items              []ItemView
	SubtotalMinor      int64
	DiscountTotalMinor int64
	TaxTotalMinor      int64
	ShippingTotalMinor int64
	GrandTotalMinor    int64
	PricingVersion     string
	UpdatedAt          time.Time
}

type cartRow struct {
	ID             string
	CustomerID     *string
	Currency       string
	PricingVersion string
	UpdatedAt      time.Time
	CreatedAt      time.Time
}

const cartCols = `id::text, customer_id::text, currency, pricing_version, updated_at, created_at`

func scanCart(row pgx.Row) (*cartRow, error) {
	var c cartRow
	if err := row.Scan(&c.ID, &c.CustomerID, &c.Currency, &c.PricingVersion, &c.UpdatedAt, &c.CreatedAt); err != nil {
		return nil, err
	}
	return &c, nil
}

// findOrCreateCart 查找或创建当前上下文对应的购物车（会员车或游客车）。
// 返回购物车行与游客令牌（新创建时返回新令牌；会员车为空串）。
func (s *Service) findOrCreateCart(ctx context.Context, customerID, guestToken string) (*cartRow, string, error) {
	tenantID := tenant.FromContext(ctx)
	q := s.D.Q(ctx)
	if customerID != "" {
		c, err := scanCart(q.QueryRow(ctx, `
			SELECT `+cartCols+` FROM cart.carts
			WHERE tenant_id = $1::uuid AND customer_id = $2::uuid AND status = 'active'
			ORDER BY created_at DESC LIMIT 1`, tenantID, customerID))
		if err == nil {
			return c, "", nil
		}
		if !db.IsNoRows(err) {
			return nil, "", err
		}
		id := ids.New()
		now := s.Now().UTC()
		if _, err := q.Exec(ctx, `
			INSERT INTO cart.carts (tenant_id, id, customer_id, status, currency, created_at, updated_at)
			VALUES ($1::uuid, $2::uuid, $3::uuid, 'active', 'USD', $4, $4)`, tenantID, id, customerID, now); err != nil {
			return nil, "", err
		}
		return &cartRow{ID: id, CustomerID: &customerID, Currency: "USD", UpdatedAt: now, CreatedAt: now}, "", nil
	}
	if guestToken != "" {
		c, err := scanCart(q.QueryRow(ctx, `
			SELECT `+cartCols+` FROM cart.carts
			WHERE tenant_id = $1::uuid AND guest_token_hash = $2 AND status = 'active'
			ORDER BY created_at DESC LIMIT 1`, tenantID, secure.HashToken(guestToken)))
		if err == nil {
			return c, guestToken, nil
		}
		if !db.IsNoRows(err) {
			return nil, "", err
		}
	}
	raw := "ct_" + ids.RandomToken(24)
	id := ids.New()
	now := s.Now().UTC()
	if _, err := q.Exec(ctx, `
		INSERT INTO cart.carts (tenant_id, id, guest_token_hash, status, currency, created_at, updated_at)
		VALUES ($1::uuid, $2::uuid, $3, 'active', 'USD', $4, $4)`, tenantID, id, secure.HashToken(raw), now); err != nil {
		return nil, "", err
	}
	return &cartRow{ID: id, Currency: "USD", UpdatedAt: now, CreatedAt: now}, raw, nil
}

// GetOrCreate 获取（或创建）当前购物车视图。
func (s *Service) GetOrCreate(ctx context.Context, customerID, guestToken, locale string) (*View, error) {
	c, raw, err := s.findOrCreateCart(ctx, customerID, guestToken)
	if err != nil {
		return nil, err
	}
	return s.buildView(ctx, c, raw, locale)
}

type itemRow struct {
	id, skuID, productID, skuCode, productName string
	qty                                        int
	snapshotMinor                              int64
	snapshotCurrency                           string
	optionsRaw                                 []byte
	optionsKey                                 string
	currentPrice                               *int64
	currentCurrency                            *string
	imageURL                                   *string
	skuLive                                    bool
}

// BuildViewFromCartID 按购物车 ID 构建视图（供订单/结算复用）。
func (s *Service) buildView(ctx context.Context, c *cartRow, rawToken, locale string) (*View, error) {
	tenantID := tenant.FromContext(ctx)
	if locale == "" {
		locale = "en"
	}
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT i.id::text, i.sku_id::text, i.product_id::text, i.quantity, i.unit_price_snapshot_minor, i.currency,
		       i.options, i.options_key, COALESCE(s.sku_code, ''), s.price_minor, s.currency, s.image_url,
		       COALESCE(pt.name, 'Unavailable item'), (s.id IS NOT NULL AND p.status = 'published')
		FROM cart.items i
		LEFT JOIN catalog.skus s ON s.tenant_id = i.tenant_id AND s.id = i.sku_id
		LEFT JOIN catalog.products p ON p.tenant_id = i.tenant_id AND p.id = i.product_id
		LEFT JOIN LATERAL (
			SELECT t.name FROM catalog.product_translations t
			WHERE t.tenant_id = i.tenant_id AND t.product_id = i.product_id
			ORDER BY (t.locale = $3) DESC, (t.locale = 'en') DESC, t.locale
			LIMIT 1
		) pt ON TRUE
		WHERE i.tenant_id = $1::uuid AND i.cart_id = $2::uuid
		ORDER BY i.created_at, i.id`, tenantID, c.ID, locale)
	if err != nil {
		return nil, err
	}
	var list []itemRow
	for rows.Next() {
		var r itemRow
		if err := rows.Scan(&r.id, &r.skuID, &r.productID, &r.qty, &r.snapshotMinor, &r.snapshotCurrency, &r.optionsRaw, &r.optionsKey,
			&r.skuCode, &r.currentPrice, &r.currentCurrency, &r.imageURL, &r.productName, &r.skuLive); err != nil {
			rows.Close()
			return nil, err
		}
		list = append(list, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	skuIDs := make([]string, 0, len(list))
	liveFlags := make([]bool, len(list))
	for i, r := range list {
		if r.skuLive && r.currentPrice != nil {
			skuIDs = append(skuIDs, r.skuID)
			liveFlags[i] = true
		}
	}
	avail := map[string]int64{}
	if s.Stock != nil && len(skuIDs) > 0 {
		if avail, err = s.Stock.AvailableMap(ctx, skuIDs); err != nil {
			return nil, err
		}
	}
	view := &View{ID: c.ID, CartToken: rawToken, Currency: c.Currency, Items: make([]ItemView, 0, len(list)), PricingVersion: c.PricingVersion, UpdatedAt: c.UpdatedAt}
	calcLines := make([]pricingapp.LineInput, 0, len(list))
	for i, r := range list {
		price := r.snapshotMinor
		cur := r.snapshotCurrency
		priceChanged := false
		available := false
		if liveFlags[i] {
			price = *r.currentPrice
			if r.currentCurrency != nil {
				cur = *r.currentCurrency
			}
			priceChanged = price != r.snapshotMinor
			available = avail[r.skuID] > 0
		}
		opts := []catalogapp.Selection{}
		if len(r.optionsRaw) > 0 {
			_ = json.Unmarshal(r.optionsRaw, &opts)
		}
		view.Items = append(view.Items, ItemView{
			ID: r.id, SkuID: r.skuID, ProductID: r.productID, ProductName: r.productName, SkuCode: r.skuCode,
			ImageURL: r.imageURL, Options: opts, Quantity: r.qty, UnitPriceMinor: price, Currency: cur,
			LineTotalMinor: price * int64(r.qty), Available: available, PriceChanged: priceChanged, UnitPriceSnapshot: r.snapshotMinor, OptionsKey: r.optionsKey,
		})
		if cur != c.Currency {
			// 历史脏数据：不混币种计算
			continue
		}
		calcLines = append(calcLines, pricingapp.LineInput{
			SkuID: r.skuID, SkuCode: r.skuCode, ProductName: r.productName, Quantity: r.qty,
			UnitPriceMinor: price, Currency: cur, OptionsKey: r.optionsKey,
		})
	}
	if len(calcLines) > 0 {
		res, err := pricingapp.Calculate(pricingapp.CalcInput{Lines: calcLines, Currency: c.Currency})
		if err != nil {
			return nil, err
		}
		view.SubtotalMinor = res.SubtotalMinor
		view.DiscountTotalMinor = res.DiscountTotalMinor
		view.TaxTotalMinor = res.TaxTotalMinor
		view.ShippingTotalMinor = res.ShippingTotalMinor
		view.GrandTotalMinor = res.GrandTotalMinor
		view.PricingVersion = res.PricingVersion
	}
	return view, nil
}

// GetByID 重新读取购物车并构建视图。
func (s *Service) GetByID(ctx context.Context, cartID, rawToken, locale string) (*View, error) {
	tenantID := tenant.FromContext(ctx)
	c, err := scanCart(s.D.Q(ctx).QueryRow(ctx, `
		SELECT `+cartCols+` FROM cart.carts WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, cartID))
	if err != nil {
		if db.IsNoRows(err) {
			return nil, apperr.NotFound("cart not found")
		}
		return nil, err
	}
	return s.buildView(ctx, c, rawToken, locale)
}

// AddItem 加购：解析选项（含自由文本），按 SKU+选项键合并数量；币种不一致拒绝。
func (s *Service) AddItem(ctx context.Context, customerID, guestToken, skuID string, qty int, inputs []catalogapp.OptionSelectionInput, locale string) (*View, error) {
	tenantID := tenant.FromContext(ctx)
	if !cartdomain.ValidQuantity(qty) {
		return nil, apperr.New(apperr.CodeOutOfRange, "quantity must be between 1 and 999")
	}
	resolved, err := s.Catalog.ResolveSKU(ctx, skuID, inputs, locale)
	if err != nil {
		return nil, err
	}
	var view *View
	err = s.D.InTx(ctx, func(ctx context.Context) error {
		c, raw, err := s.findOrCreateCart(ctx, customerID, guestToken)
		if err != nil {
			return err
		}
		// 币种一致性：购物车已有其他币种商品时拒绝加购（不混币种）
		var otherCurrency int
		if err := s.D.Q(ctx).QueryRow(ctx, `
			SELECT count(*) FROM cart.items WHERE tenant_id = $1::uuid AND cart_id = $2::uuid AND currency <> $3`,
			tenantID, c.ID, resolved.SKU.Currency).Scan(&otherCurrency); err != nil {
			return err
		}
		if otherCurrency > 0 {
			return apperr.New(apperr.CodeUnsupportedValue, "cart currency mismatch: cart already contains items in another currency")
		}
		sel := resolved.SKU.OptionValues
		if sel == nil {
			sel = []catalogapp.Selection{}
		}
		optJSON, _ := json.Marshal(sel)
		optKey := catalogapp.SelectionsKey(sel)
		var existingID string
		var existingQty int
		err = s.D.Q(ctx).QueryRow(ctx, `
			SELECT id::text, quantity FROM cart.items
			WHERE tenant_id = $1::uuid AND cart_id = $2::uuid AND sku_id = $3::uuid AND options_key = $4
			FOR UPDATE`, tenantID, c.ID, skuID, optKey).Scan(&existingID, &existingQty)
		if err == nil {
			newQty := cartdomain.MergeQuantity(existingQty, qty)
			if _, err := s.D.Q(ctx).Exec(ctx, `
				UPDATE cart.items SET quantity = $4, updated_at = now()
				WHERE tenant_id = $1::uuid AND cart_id = $2::uuid AND id = $3::uuid`, tenantID, c.ID, existingID, newQty); err != nil {
				return err
			}
		} else if db.IsNoRows(err) {
			if _, err := s.D.Q(ctx).Exec(ctx, `
				INSERT INTO cart.items (tenant_id, id, cart_id, sku_id, product_id, quantity, unit_price_snapshot_minor, currency, options, options_key)
				VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, $5::uuid, $6, $7, $8, $9::jsonb, $10)`,
				tenantID, ids.New(), c.ID, skuID, resolved.ProductID, qty, resolved.SKU.PriceMinor, resolved.SKU.Currency, string(optJSON), optKey); err != nil {
				return err
			}
		} else {
			return err
		}
		if _, err := s.D.Q(ctx).Exec(ctx, `
			UPDATE cart.carts SET currency = $3, updated_at = now() WHERE tenant_id = $1::uuid AND id = $2::uuid`,
			tenantID, c.ID, resolved.SKU.Currency); err != nil {
			return err
		}
		c.Currency = resolved.SKU.Currency
		c.UpdatedAt = s.Now().UTC()
		view, err = s.buildView(ctx, c, raw, locale)
		return err
	})
	if err != nil {
		return nil, err
	}
	return view, nil
}

// UpdateItem 修改购物车行数量（0 表示删除）；只能操作当前会话自己的购物车行。
func (s *Service) UpdateItem(ctx context.Context, customerID, guestToken, itemID string, qty int, locale string) (*View, error) {
	tenantID := tenant.FromContext(ctx)
	if qty < 0 || qty > cartdomain.MaxQuantity {
		return nil, apperr.New(apperr.CodeOutOfRange, "quantity must be between 0 and 999")
	}
	var view *View
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		c, raw, err := s.findOrCreateCart(ctx, customerID, guestToken)
		if err != nil {
			return err
		}
		var owned bool
		if err := s.D.Q(ctx).QueryRow(ctx, `
			SELECT EXISTS(SELECT 1 FROM cart.items WHERE tenant_id = $1::uuid AND cart_id = $2::uuid AND id = $3::uuid)`,
			tenantID, c.ID, itemID).Scan(&owned); err != nil {
			return err
		}
		if !owned {
			return apperr.NotFound("cart item not found")
		}
		if qty == 0 {
			if _, err := s.D.Q(ctx).Exec(ctx, `DELETE FROM cart.items WHERE tenant_id = $1::uuid AND cart_id = $2::uuid AND id = $3::uuid`, tenantID, c.ID, itemID); err != nil {
				return err
			}
		} else {
			if _, err := s.D.Q(ctx).Exec(ctx, `
				UPDATE cart.items SET quantity = $4, updated_at = now()
				WHERE tenant_id = $1::uuid AND cart_id = $2::uuid AND id = $3::uuid`, tenantID, c.ID, itemID, qty); err != nil {
				return err
			}
		}
		if _, err := s.D.Q(ctx).Exec(ctx, `UPDATE cart.carts SET updated_at = now() WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, c.ID); err != nil {
			return err
		}
		view, err = s.buildView(ctx, c, raw, locale)
		return err
	})
	if err != nil {
		return nil, err
	}
	return view, nil
}

// RemoveItem 删除购物车行（IDOR 防护：仅允许当前购物车内的行）。
func (s *Service) RemoveItem(ctx context.Context, customerID, guestToken, itemID string) error {
	tenantID := tenant.FromContext(ctx)
	return s.D.InTx(ctx, func(ctx context.Context) error {
		c, _, err := s.findOrCreateCart(ctx, customerID, guestToken)
		if err != nil {
			return err
		}
		tag, err := s.D.Q(ctx).Exec(ctx, `
			DELETE FROM cart.items WHERE tenant_id = $1::uuid AND cart_id = $2::uuid AND id = $3::uuid`, tenantID, c.ID, itemID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.NotFound("cart item not found")
		}
		_, err = s.D.Q(ctx).Exec(ctx, `UPDATE cart.carts SET updated_at = now() WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, c.ID)
		return err
	})
}

// Merge 登录后合并游客车到会员车：同 SKU+选项 行数量相加（不重复行、不丢数量），游客车标记 merged（幂等）。
func (s *Service) Merge(ctx context.Context, customerID, guestToken, locale string) (*View, error) {
	tenantID := tenant.FromContext(ctx)
	if customerID == "" {
		return nil, apperr.New(apperr.CodeUnauthenticated, "login required to merge cart")
	}
	var view *View
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		custCart, _, err := s.findOrCreateCart(ctx, customerID, "")
		if err != nil {
			return err
		}
		if guestToken == "" {
			view, err = s.buildView(ctx, custCart, "", locale)
			return err
		}
		guestCart, err := scanCart(s.D.Q(ctx).QueryRow(ctx, `
			SELECT `+cartCols+` FROM cart.carts
			WHERE tenant_id = $1::uuid AND guest_token_hash = $2 AND status = 'active'
			ORDER BY created_at DESC LIMIT 1 FOR UPDATE`, tenantID, secure.HashToken(guestToken)))
		if err != nil {
			if db.IsNoRows(err) {
				view, err = s.buildView(ctx, custCart, "", locale)
				return err
			}
			return err
		}
		if guestCart.ID == custCart.ID {
			view, err = s.buildView(ctx, custCart, "", locale)
			return err
		}
		// 币种检查
		var custCur, guestCur []string
		rows, err := s.D.Q(ctx).Query(ctx, `SELECT DISTINCT currency FROM cart.items WHERE tenant_id = $1::uuid AND cart_id = $2::uuid`, tenantID, custCart.ID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var cur string
			if err := rows.Scan(&cur); err != nil {
				rows.Close()
				return err
			}
			custCur = append(custCur, cur)
		}
		rows.Close()
		rows, err = s.D.Q(ctx).Query(ctx, `SELECT DISTINCT currency FROM cart.items WHERE tenant_id = $1::uuid AND cart_id = $2::uuid`, tenantID, guestCart.ID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var cur string
			if err := rows.Scan(&cur); err != nil {
				rows.Close()
				return err
			}
			guestCur = append(guestCur, cur)
		}
		rows.Close()
		if len(custCur) > 0 && len(guestCur) > 0 && custCur[0] != guestCur[0] {
			return apperr.New(apperr.CodeConflictState, "cannot merge carts with different currencies")
		}
		// 逐行合并
		grows, err := s.D.Q(ctx).Query(ctx, `
			SELECT id::text, sku_id::text, options_key, quantity FROM cart.items
			WHERE tenant_id = $1::uuid AND cart_id = $2::uuid ORDER BY created_at FOR UPDATE`, tenantID, guestCart.ID)
		if err != nil {
			return err
		}
		type gline struct {
			id, skuID, optKey string
			qty               int
		}
		var glines []gline
		for grows.Next() {
			var g gline
			if err := grows.Scan(&g.id, &g.skuID, &g.optKey, &g.qty); err != nil {
				grows.Close()
				return err
			}
			glines = append(glines, g)
		}
		grows.Close()
		for _, g := range glines {
			var existingID string
			var existingQty int
			err := s.D.Q(ctx).QueryRow(ctx, `
				SELECT id::text, quantity FROM cart.items
				WHERE tenant_id = $1::uuid AND cart_id = $2::uuid AND sku_id = $3::uuid AND options_key = $4 FOR UPDATE`,
				tenantID, custCart.ID, g.skuID, g.optKey).Scan(&existingID, &existingQty)
			if err == nil {
				merged := cartdomain.MergeQuantity(existingQty, g.qty)
				if _, err := s.D.Q(ctx).Exec(ctx, `
					UPDATE cart.items SET quantity = $4, updated_at = now()
					WHERE tenant_id = $1::uuid AND cart_id = $2::uuid AND id = $3::uuid`, tenantID, custCart.ID, existingID, merged); err != nil {
					return err
				}
				if _, err := s.D.Q(ctx).Exec(ctx, `DELETE FROM cart.items WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, g.id); err != nil {
					return err
				}
			} else if db.IsNoRows(err) {
				if _, err := s.D.Q(ctx).Exec(ctx, `
					UPDATE cart.items SET cart_id = $3::uuid, updated_at = now()
					WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, g.id, custCart.ID); err != nil {
					return err
				}
			} else {
				return err
			}
		}
		if len(guestCur) > 0 && len(custCur) == 0 {
			custCart.Currency = guestCur[0]
			if _, err := s.D.Q(ctx).Exec(ctx, `UPDATE cart.carts SET currency = $3, updated_at = now() WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, custCart.ID, custCart.Currency); err != nil {
				return err
			}
		}
		if _, err := s.D.Q(ctx).Exec(ctx, `
			UPDATE cart.carts SET status = 'merged', updated_at = now() WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, guestCart.ID); err != nil {
			return err
		}
		_, err = s.D.Q(ctx).Exec(ctx, `UPDATE cart.carts SET updated_at = now() WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, custCart.ID)
		if err != nil {
			return err
		}
		view, err = s.buildView(ctx, custCart, "", locale)
		return err
	})
	if err != nil {
		return nil, err
	}
	return view, nil
}

// CartIDFor 返回当前会话的购物车 ID（不存在不创建：供结算/下单读取）。
func (s *Service) LookupCartID(ctx context.Context, customerID, guestToken string) (cartID string, rawToken string, found bool, err error) {
	tenantID := tenant.FromContext(ctx)
	q := s.D.Q(ctx)
	if customerID != "" {
		var id string
		err = q.QueryRow(ctx, `SELECT id::text FROM cart.carts WHERE tenant_id = $1::uuid AND customer_id = $2::uuid AND status = 'active' ORDER BY created_at DESC LIMIT 1`, tenantID, customerID).Scan(&id)
		if err != nil {
			if db.IsNoRows(err) {
				return "", "", false, nil
			}
			return "", "", false, err
		}
		return id, "", true, nil
	}
	if guestToken == "" {
		return "", "", false, nil
	}
	var id string
	err = q.QueryRow(ctx, `SELECT id::text FROM cart.carts WHERE tenant_id = $1::uuid AND guest_token_hash = $2 AND status = 'active' ORDER BY created_at DESC LIMIT 1`, tenantID, secure.HashToken(guestToken)).Scan(&id)
	if err != nil {
		if db.IsNoRows(err) {
			return "", "", false, nil
		}
		return "", "", false, err
	}
	return id, guestToken, true, nil
}
