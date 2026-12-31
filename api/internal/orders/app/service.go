// Package app 实现订单应用服务：下单（幂等+快照+预占+Outbox 同事务）、状态机推进、取消、履约、确认收货与退款结果应用。
package app

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	cartapp "niceshoply/api/internal/cart/app"
	inventoryapp "niceshoply/api/internal/inventory/app"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/audit"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/httpx"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/outbox"
	"niceshoply/api/internal/platform/secure"
	"niceshoply/api/internal/platform/tenant"
	pricingapp "niceshoply/api/internal/pricing/app"
)

var emailRE = regexp.MustCompile(`^[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}$`)

// Address 地址快照（JSONB 存储）。
type Address struct {
	RecipientName string `json:"recipient_name"`
	Phone         string `json:"phone,omitempty"`
	Line1         string `json:"line1"`
	Line2         string `json:"line2,omitempty"`
	City          string `json:"city"`
	Province      string `json:"province,omitempty"`
	PostalCode    string `json:"postal_code,omitempty"`
	CountryCode   string `json:"country_code"`
}

// Validate 校验地址必填项。
func (a Address) Validate() error {
	if strings.TrimSpace(a.RecipientName) == "" {
		return apperr.Required("address.recipient_name")
	}
	if strings.TrimSpace(a.Line1) == "" {
		return apperr.Required("address.line1")
	}
	if strings.TrimSpace(a.City) == "" {
		return apperr.Required("address.city")
	}
	if len(a.CountryCode) != 2 {
		return apperr.InvalidFormat("address.country_code", "must be ISO 3166-1 alpha-2")
	}
	return nil
}

// ItemAttr 订单项属性快照。
type ItemAttr struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// OrderItem 订单项快照。
type OrderItem struct {
	ID                string
	OrderID           string
	SkuID             string
	ProductID         string
	ProductName       string
	SkuCode           string
	Quantity          int
	UnitPriceMinor    int64
	LineSubtotalMinor int64
	DiscountMinor     int64
	TaxMinor          int64
	LineTotalMinor    int64
	Currency          string
	OptionsJSON       []byte
	Attributes        []ItemAttr
}

// Shipment 发货单。
type Shipment struct {
	ID             string
	OrderID        string
	Carrier        string
	TrackingNumber string
	OrderItemIDs   []string
	ShippedAt      time.Time
}

// HistoryEntry 状态历史。
type HistoryEntry struct {
	Field     string
	From      string
	To        string
	Reason    string
	ChangedBy string
	ChangedAt time.Time
}

// PaymentSummary 支付单摘要（管理端读模型）。
type PaymentSummary struct {
	ID            string
	Provider      string
	Status        string
	AmountMinor   int64
	Currency      string
	ExternalTxnID *string
	SucceededAt   *time.Time
	CreatedAt     time.Time
}

// RefundAllocation 退款分摊。
type RefundAllocation struct {
	OrderItemID string `json:"order_item_id"`
	AmountMinor int64  `json:"amount_minor"`
}

// RefundSummary 退款单（管理端读模型）。
type RefundSummary struct {
	ID            string
	RefundNumber  string
	OrderID       string
	PaymentID     string
	Status        string
	AmountMinor   int64
	Currency      string
	Reason        string
	Restock       bool
	Allocations   []RefundAllocation
	FailureReason *string
	CreatedAt     time.Time
	UpdatedAt     time.Time
	SucceededAt   *time.Time
}

// Order 订单聚合读模型。
type Order struct {
	ID                 string
	OrderNumber        string
	CustomerID         *string
	Email              string
	Status             string
	PaymentStatus      string
	FulfillmentStatus  string
	RefundStatus       string
	Currency           string
	SubtotalMinor      int64
	DiscountTotalMinor int64
	TaxTotalMinor      int64
	ShippingTotalMinor int64
	GrandTotalMinor    int64
	ShippingAddress    Address
	BillingAddress     *Address
	ShippingMethodID   string
	Note               *string
	PricingVersion     string
	Version            int64
	PaidAt             *time.Time
	FulfilledAt        *time.Time
	CompletedAt        *time.Time
	CancelledAt        *time.Time
	CreatedAt          time.Time
	UpdatedAt          time.Time
	Items              []OrderItem
	Shipments          []Shipment
	History            []HistoryEntry
	Payments           []PaymentSummary
	Refunds            []RefundSummary
}

// Service 订单服务。
type Service struct {
	D         *db.DB
	Inventory *inventoryapp.Service
	Cart      *cartapp.Service
	Pricing   *pricingapp.Service
	Now       func() time.Time
	OrderTTL  time.Duration
}

// New 创建订单服务（支付超时默认 30 分钟）。
func New(d *db.DB, inv *inventoryapp.Service, cart *cartapp.Service, pr *pricingapp.Service) *Service {
	return &Service{D: d, Inventory: inv, Cart: cart, Pricing: pr, Now: time.Now, OrderTTL: 30 * time.Minute}
}

func (s *Service) now() time.Time { return s.Now().UTC() }

// TTL 返回未支付订单的超时时长（默认 30 分钟）。
func (s *Service) TTL() time.Duration {
	if s.OrderTTL <= 0 {
		return 30 * time.Minute
	}
	return s.OrderTTL
}

func joinScopes(parts ...string) string { return strings.Join(parts, " ") }

// CreateOrderInput 下单入参。
type CreateOrderInput struct {
	CustomerID       string
	GuestToken       string
	Email            string
	ShippingAddress  Address
	BillingAddress   *Address
	ShippingMethodID string
	Note             *string
	PricingVersion   string
	Locale           string
}

type cartLineSnapshot struct {
	itemID, skuID, productID, skuCode, productName, optionsKey, currency string
	qty                                                                  int
	priceMinor                                                           int64
	optionsJSON                                                          []byte
}

func (s *Service) loadProductName(ctx context.Context, productID, locale string) (string, error) {
	tenantID := tenant.FromContext(ctx)
	if locale == "" {
		locale = "en"
	}
	var name string
	err := s.D.Q(ctx).QueryRow(ctx, `
		SELECT name FROM catalog.product_translations
		WHERE tenant_id = $1::uuid AND product_id = $2::uuid
		ORDER BY (locale = $3) DESC, (locale = 'en') DESC, locale LIMIT 1`, tenantID, productID, locale).Scan(&name)
	if err != nil {
		if db.IsNoRows(err) {
			return "", nil
		}
		return "", err
	}
	return name, nil
}

func (s *Service) loadItemAttrs(ctx context.Context, productID string) ([]ItemAttr, error) {
	tenantID := tenant.FromContext(ctx)
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT d.name, COALESCE(NULLIF(pa.display_value, ''), pa.value)
		FROM catalog.product_attributes pa
		JOIN catalog.attribute_definitions d ON d.tenant_id = pa.tenant_id AND d.id = pa.definition_id
		WHERE pa.tenant_id = $1::uuid AND pa.product_id = $2::uuid
		ORDER BY pa.position, d.code`, tenantID, productID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ItemAttr{}
	for rows.Next() {
		var a ItemAttr
		if err := rows.Scan(&a.Name, &a.Value); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// CreateOrder 下单：单事务内完成计价校验、订单/明细快照、库存预占、状态历史、Outbox 与审计；幂等由 HTTP 层 Idempotency-Key 保证。
func (s *Service) CreateOrder(ctx context.Context, in CreateOrderInput) (*Order, error) {
	tenantID := tenant.FromContext(ctx)
	email := strings.ToLower(strings.TrimSpace(in.Email))
	if !emailRE.MatchString(email) {
		return nil, apperr.InvalidFormat("email", "must be a valid email address")
	}
	if err := in.ShippingAddress.Validate(); err != nil {
		return nil, err
	}
	if in.BillingAddress != nil {
		if err := in.BillingAddress.Validate(); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(in.ShippingMethodID) == "" {
		return nil, apperr.Required("shipping_method_id")
	}
	if strings.TrimSpace(in.PricingVersion) == "" {
		return nil, apperr.Required("pricing_version")
	}
	locale := in.Locale
	if locale == "" {
		locale = "en"
	}
	var orderID string
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		q := s.D.Q(ctx)
		// 1. 锁购物车
		var cartID, currency string
		var err error
		if in.CustomerID != "" {
			err = q.QueryRow(ctx, `
				SELECT id::text, currency FROM cart.carts
				WHERE tenant_id = $1::uuid AND customer_id = $2::uuid AND status = 'active'
				ORDER BY created_at DESC LIMIT 1 FOR UPDATE`, tenantID, in.CustomerID).Scan(&cartID, &currency)
		} else {
			if in.GuestToken == "" {
				return apperr.New(apperr.CodeConflictState, "cart is empty")
			}
			err = q.QueryRow(ctx, `
				SELECT id::text, currency FROM cart.carts
				WHERE tenant_id = $1::uuid AND guest_token_hash = $2 AND status = 'active'
				ORDER BY created_at DESC LIMIT 1 FOR UPDATE`, tenantID, secure.HashToken(in.GuestToken)).Scan(&cartID, &currency)
		}
		if err != nil {
			if db.IsNoRows(err) {
				return apperr.New(apperr.CodeConflictState, "cart is empty")
			}
			return err
		}
		// 2. 读取购物车行（锁行，SKU 当前价格与上架状态）
		rows, err := q.Query(ctx, `
			SELECT i.id::text, i.sku_id::text, i.product_id::text, i.quantity, i.options, i.options_key, i.currency,
			       s.sku_code, s.price_minor, s.currency, p.status
			FROM cart.items i
			JOIN catalog.skus s ON s.tenant_id = i.tenant_id AND s.id = i.sku_id
			JOIN catalog.products p ON p.tenant_id = i.tenant_id AND p.id = i.product_id
			WHERE i.tenant_id = $1::uuid AND i.cart_id = $2::uuid
			ORDER BY i.created_at, i.id FOR UPDATE OF i`, tenantID, cartID)
		if err != nil {
			return err
		}
		var items []cartLineSnapshot
		var skuCurrencies struct {
			mismatch bool
		}
		for rows.Next() {
			var it cartLineSnapshot
			var opts []byte
			var skuCurrency, productStatus string
			if err := rows.Scan(&it.itemID, &it.skuID, &it.productID, &it.qty, &opts, &it.optionsKey, &it.currency, &it.skuCode, &it.priceMinor, &skuCurrency, &productStatus); err != nil {
				rows.Close()
				return err
			}
			if productStatus != "published" {
				rows.Close()
				return apperr.New(apperr.CodeConflictState, "cart contains an item that is no longer available")
			}
			if skuCurrency != currency {
				skuCurrencies.mismatch = true
			}
			it.optionsJSON = opts
			it.currency = skuCurrency
			items = append(items, it)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(items) == 0 {
			return apperr.Validation("items", "cart is empty")
		}
		if skuCurrencies.mismatch {
			return apperr.New(apperr.CodePriceChanged, "cart currency mismatch")
		}
		// 3. 计价（服务端按最新价格/税率/运费重算）
		lines := make([]pricingapp.LineInput, 0, len(items))
		for i := range items {
			name, err := s.loadProductName(ctx, items[i].productID, locale)
			if err != nil {
				return err
			}
			items[i].productName = name
			lines = append(lines, pricingapp.LineInput{
				SkuID: items[i].skuID, SkuCode: items[i].skuCode, ProductName: name, Quantity: items[i].qty,
				UnitPriceMinor: items[i].priceMinor, Currency: items[i].currency, OptionsKey: items[i].optionsKey,
			})
		}
		shipOpts, err := s.Pricing.ShippingOptions(ctx, currency)
		if err != nil {
			return err
		}
		taxBps, err := s.Pricing.TaxRateBps(ctx, strings.ToUpper(in.ShippingAddress.CountryCode))
		if err != nil {
			return err
		}
		res, err := pricingapp.Calculate(pricingapp.CalcInput{
			Lines: lines, Currency: currency, ShippingOptions: shipOpts,
			ShippingMethodID: in.ShippingMethodID, TaxRateBps: taxBps,
		})
		if err != nil {
			return err
		}
		if res.PricingVersion != in.PricingVersion {
			return apperr.New(apperr.CodePriceChanged, "pricing changed since quote; please re-quote before placing the order")
		}
		// 4. 订单号（按天递增）
		now := s.now()
		var seq int64
		if err := q.QueryRow(ctx, `
			INSERT INTO orders.order_counters (tenant_id, day, last_seq) VALUES ($1::uuid, $2::date, 1)
			ON CONFLICT (tenant_id, day) DO UPDATE SET last_seq = orders.order_counters.last_seq + 1
			RETURNING last_seq`, tenantID, now.Format("2006-01-02")).Scan(&seq); err != nil {
			return err
		}
		orderNumber := fmt.Sprintf("ORD-%s-%04d", now.Format("20060102"), seq)
		orderID = ids.New()
		shipJSON, _ := json.Marshal(in.ShippingAddress)
		var billing any
		if in.BillingAddress != nil {
			b, _ := json.Marshal(in.BillingAddress)
			billing = string(b)
		}
		var custID any
		if in.CustomerID != "" {
			custID = in.CustomerID
		}
		_, err = q.Exec(ctx, `
			INSERT INTO orders.orders (tenant_id, id, order_number, customer_id, email, status, payment_status, fulfillment_status, refund_status,
				currency, subtotal_minor, discount_total_minor, tax_total_minor, shipping_total_minor, grand_total_minor,
				shipping_address, billing_address, shipping_method_id, note, pricing_version, idempotency_key, version, created_at, updated_at)
			VALUES ($1::uuid, $2::uuid, $3, $4::uuid, $5, 'pending_payment', 'unpaid', 'unfulfilled', 'none',
				$6, $7, $8, $9, $10, $11, $12::jsonb, $13::jsonb, $14, $15, $16, $17, 1, $18, $18)`,
			tenantID, orderID, orderNumber, custID, email, currency,
			res.SubtotalMinor, res.DiscountTotalMinor, res.TaxTotalMinor, res.ShippingTotalMinor, res.GrandTotalMinor,
			string(shipJSON), billing, res.ShippingMethodID, in.Note, res.PricingVersion, "ord:"+orderID, now)
		if err != nil {
			return err
		}
		// 5. 明细快照
		invLines := make([]inventoryapp.Line, 0, len(items))
		eventItems := make([]map[string]any, 0, len(items))
		for i := range items {
			it := items[i]
			lr := res.Lines[i]
			attrs, err := s.loadItemAttrs(ctx, it.productID)
			if err != nil {
				return err
			}
			attrsJSON, _ := json.Marshal(attrs)
			optsJSON := it.optionsJSON
			if len(optsJSON) == 0 {
				optsJSON = []byte("[]")
			}
			if _, err := q.Exec(ctx, `
				INSERT INTO orders.order_items (tenant_id, id, order_id, sku_id, product_id, product_name, sku_code, quantity,
					unit_price_minor, line_subtotal_minor, discount_minor, tax_minor, line_total_minor, currency, options, attributes, created_at)
				VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, $5::uuid, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15::jsonb, $16::jsonb, $17)`,
				tenantID, ids.New(), orderID, it.skuID, it.productID, it.productName, it.skuCode, it.qty,
				lr.UnitPriceMinor, lr.LineSubtotal, lr.DiscountMinor, lr.TaxMinor, lr.LineTotalMinor, it.currency,
				string(optsJSON), string(attrsJSON), now); err != nil {
				return err
			}
			invLines = append(invLines, inventoryapp.Line{SkuID: it.skuID, Quantity: int64(it.qty)})
			eventItems = append(eventItems, map[string]any{
				"sku_id": it.skuID, "sku_code": it.skuCode, "quantity": it.qty,
				"unit_price": map[string]any{"amount_minor": lr.UnitPriceMinor, "currency": it.currency},
			})
		}
		// 6. 库存预占（原子条件更新；任何一行不足则整体回滚，不产生订单）
		if err := s.Inventory.Reserve(ctx, orderID, invLines, now.Add(s.OrderTTL)); err != nil {
			return err
		}
		// 7. 状态历史
		actor := "guest"
		if in.CustomerID != "" {
			actor = "customer:" + in.CustomerID
		}
		if _, err := q.Exec(ctx, `
			INSERT INTO orders.status_history (tenant_id, id, order_id, field, from_value, to_value, reason, changed_by, changed_at)
			VALUES ($1::uuid, $2::uuid, $3::uuid, 'order_status', 'none', 'pending_payment', 'created', $4, $5)`,
			tenantID, ids.New(), orderID, actor, now); err != nil {
			return err
		}
		// 8. Outbox（同事务）
		if _, err := outbox.Enqueue(ctx, s.D, outbox.EnqueueInput{
			TenantID: tenantID, AggregateType: "order", AggregateID: orderID, EventType: "order.created",
			Payload: map[string]any{
				"order_id": orderID, "order_number": orderNumber, "status": "pending_payment",
				"total":    map[string]any{"amount_minor": res.GrandTotalMinor, "currency": currency},
				"currency": currency, "items": eventItems, "idempotency_key": "ord:" + orderID,
			},
		}); err != nil {
			return err
		}
		// 9. 购物车标记已转化
		if _, err := q.Exec(ctx, `UPDATE cart.carts SET status = 'converted', updated_at = now() WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, cartID); err != nil {
			return err
		}
		// 10. 审计
		actorID := in.CustomerID
		return audit.Write(ctx, s.D, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorCustomer, ActorID: actorID, Action: "order.created",
			ResourceType: "order", ResourceID: orderID,
			After:     map[string]any{"order_number": orderNumber, "grand_total_minor": res.GrandTotalMinor, "currency": currency},
			RequestID: httpx.RequestIDFrom(ctx), IP: httpx.ClientIPFrom(ctx),
		})
	})
	if err != nil {
		return nil, err
	}
	return s.loadOrder(ctx, orderID, false)
}

// ---------- 读取 ----------

const orderCols = `id::text, order_number, customer_id::text, email, status, payment_status, fulfillment_status, refund_status,
	currency, subtotal_minor, discount_total_minor, tax_total_minor, shipping_total_minor, grand_total_minor,
	shipping_address, billing_address, shipping_method_id, note, pricing_version, version,
	paid_at, fulfilled_at, completed_at, cancelled_at, created_at, updated_at`

func scanOrder(row pgx.Row) (*Order, error) {
	var o Order
	var shipRaw, billRaw []byte
	err := row.Scan(&o.ID, &o.OrderNumber, &o.CustomerID, &o.Email, &o.Status, &o.PaymentStatus, &o.FulfillmentStatus, &o.RefundStatus,
		&o.Currency, &o.SubtotalMinor, &o.DiscountTotalMinor, &o.TaxTotalMinor, &o.ShippingTotalMinor, &o.GrandTotalMinor,
		&shipRaw, &billRaw, &o.ShippingMethodID, &o.Note, &o.PricingVersion, &o.Version,
		&o.PaidAt, &o.FulfilledAt, &o.CompletedAt, &o.CancelledAt, &o.CreatedAt, &o.UpdatedAt)
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(shipRaw, &o.ShippingAddress)
	if len(billRaw) > 0 {
		var b Address
		if json.Unmarshal(billRaw, &b) == nil {
			o.BillingAddress = &b
		}
	}
	return &o, nil
}

func (s *Service) loadOrder(ctx context.Context, id string, admin bool) (*Order, error) {
	tenantID := tenant.FromContext(ctx)
	q := s.D.Q(ctx)
	o, err := scanOrder(q.QueryRow(ctx, `SELECT `+orderCols+` FROM orders.orders WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, id))
	if err != nil {
		if db.IsNoRows(err) {
			return nil, apperr.NotFound("order not found")
		}
		return nil, err
	}
	rows, err := q.Query(ctx, `
		SELECT id::text, order_id::text, sku_id::text, product_id::text, product_name, sku_code, quantity,
		       unit_price_minor, line_subtotal_minor, discount_minor, tax_minor, line_total_minor, currency, options, attributes
		FROM orders.order_items WHERE tenant_id = $1::uuid AND order_id = $2::uuid ORDER BY created_at, id`, tenantID, id)
	if err != nil {
		return nil, err
	}
	o.Items = []OrderItem{}
	for rows.Next() {
		var it OrderItem
		var opts, attrs []byte
		if err := rows.Scan(&it.ID, &it.OrderID, &it.SkuID, &it.ProductID, &it.ProductName, &it.SkuCode, &it.Quantity,
			&it.UnitPriceMinor, &it.LineSubtotalMinor, &it.DiscountMinor, &it.TaxMinor, &it.LineTotalMinor, &it.Currency, &opts, &attrs); err != nil {
			rows.Close()
			return nil, err
		}
		it.OptionsJSON = opts
		it.Attributes = []ItemAttr{}
		if len(attrs) > 0 {
			_ = json.Unmarshal(attrs, &it.Attributes)
		}
		o.Items = append(o.Items, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	srows, err := q.Query(ctx, `
		SELECT id::text, order_id::text, carrier, tracking_number, order_item_ids, shipped_at
		FROM orders.shipments WHERE tenant_id = $1::uuid AND order_id = $2::uuid ORDER BY shipped_at, id`, tenantID, id)
	if err != nil {
		return nil, err
	}
	o.Shipments = []Shipment{}
	for srows.Next() {
		var sh Shipment
		var itemIDs []byte
		if err := srows.Scan(&sh.ID, &sh.OrderID, &sh.Carrier, &sh.TrackingNumber, &itemIDs, &sh.ShippedAt); err != nil {
			srows.Close()
			return nil, err
		}
		if len(itemIDs) > 0 {
			_ = json.Unmarshal(itemIDs, &sh.OrderItemIDs)
		}
		o.Shipments = append(o.Shipments, sh)
	}
	srows.Close()
	if err := srows.Err(); err != nil {
		return nil, err
	}
	if !admin {
		return o, nil
	}
	hrows, err := q.Query(ctx, `
		SELECT field, from_value, to_value, COALESCE(reason, ''), changed_by, changed_at
		FROM orders.status_history WHERE tenant_id = $1::uuid AND order_id = $2::uuid ORDER BY changed_at, id`, tenantID, id)
	if err != nil {
		return nil, err
	}
	o.History = []HistoryEntry{}
	for hrows.Next() {
		var h HistoryEntry
		if err := hrows.Scan(&h.Field, &h.From, &h.To, &h.Reason, &h.ChangedBy, &h.ChangedAt); err != nil {
			hrows.Close()
			return nil, err
		}
		o.History = append(o.History, h)
	}
	hrows.Close()
	if err := hrows.Err(); err != nil {
		return nil, err
	}
	prows, err := q.Query(ctx, `
		SELECT id::text, provider, status, amount_minor, currency, external_txn_id, succeeded_at, created_at
		FROM payment.payments WHERE tenant_id = $1::uuid AND order_id = $2::uuid ORDER BY created_at, id`, tenantID, id)
	if err != nil {
		return nil, err
	}
	o.Payments = []PaymentSummary{}
	for prows.Next() {
		var p PaymentSummary
		if err := prows.Scan(&p.ID, &p.Provider, &p.Status, &p.AmountMinor, &p.Currency, &p.ExternalTxnID, &p.SucceededAt, &p.CreatedAt); err != nil {
			prows.Close()
			return nil, err
		}
		o.Payments = append(o.Payments, p)
	}
	prows.Close()
	if err := prows.Err(); err != nil {
		return nil, err
	}
	rrows, err := q.Query(ctx, `
		SELECT id::text, refund_number, order_id::text, payment_id::text, status, amount_minor, currency, reason, restock, allocations, failure_reason, created_at, updated_at, succeeded_at
		FROM payment.refunds WHERE tenant_id = $1::uuid AND order_id = $2::uuid ORDER BY created_at, id`, tenantID, id)
	if err != nil {
		return nil, err
	}
	o.Refunds = []RefundSummary{}
	for rrows.Next() {
		var r RefundSummary
		var allocs []byte
		if err := rrows.Scan(&r.ID, &r.RefundNumber, &r.OrderID, &r.PaymentID, &r.Status, &r.AmountMinor, &r.Currency, &r.Reason, &r.Restock, &allocs, &r.FailureReason, &r.CreatedAt, &r.UpdatedAt, &r.SucceededAt); err != nil {
			rrows.Close()
			return nil, err
		}
		r.Allocations = []RefundAllocation{}
		if len(allocs) > 0 {
			_ = json.Unmarshal(allocs, &r.Allocations)
		}
		o.Refunds = append(o.Refunds, r)
	}
	rrows.Close()
	return o, rrows.Err()
}

// GetForCustomer 会员查看自己的订单（非本人订单一律返回 404，防 IDOR）。
func (s *Service) GetForCustomer(ctx context.Context, customerID, orderID string) (*Order, error) {
	o, err := s.loadOrder(ctx, orderID, false)
	if err != nil {
		return nil, err
	}
	if o.CustomerID == nil || *o.CustomerID != customerID {
		return nil, apperr.NotFound("order not found")
	}
	return o, nil
}

// GetByID 按 ID 读取订单（内部使用/管理端）。
func (s *Service) GetByID(ctx context.Context, orderID string) (*Order, error) {
	return s.loadOrder(ctx, orderID, false)
}

// OrderEmail 按订单 ID 查询订单邮箱（通知模块收件人解析用，只读）。订单不存在时返回空串。
func (s *Service) OrderEmail(ctx context.Context, orderID string) (string, error) {
	tenantID := tenant.FromContext(ctx)
	var email string
	err := s.D.Q(ctx).QueryRow(ctx, `
		SELECT email FROM orders.orders WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, orderID).Scan(&email)
	if err != nil {
		if db.IsNoRows(err) {
			return "", nil
		}
		return "", err
	}
	return email, nil
}

// GetAdminOrder 管理端订单详情（含状态历史、支付、退款）。
func (s *Service) GetAdminOrder(ctx context.Context, orderID string) (*Order, error) {
	return s.loadOrder(ctx, orderID, true)
}

// LookupByNumberAndEmail 订单查询（订单号 + 邮箱，不泄露是否存在其他订单）。
func (s *Service) LookupByNumberAndEmail(ctx context.Context, orderNumber, email string) (*Order, error) {
	tenantID := tenant.FromContext(ctx)
	var id string
	err := s.D.Q(ctx).QueryRow(ctx, `
		SELECT id::text FROM orders.orders
		WHERE tenant_id = $1::uuid AND order_number = $2 AND lower(email) = lower($3)`, tenantID, strings.TrimSpace(orderNumber), strings.TrimSpace(email)).Scan(&id)
	if err != nil {
		if db.IsNoRows(err) {
			return nil, apperr.NotFound("order not found")
		}
		return nil, err
	}
	return s.loadOrder(ctx, id, false)
}

func encodeCursor(t time.Time, id string) string {
	return base64Encode(t.UTC().Format(time.RFC3339Nano) + "|" + id)
}

// ListForCustomer 会员订单列表。
func (s *Service) ListForCustomer(ctx context.Context, customerID, status string, limit int, cursor string) ([]Order, string, error) {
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
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT id::text, created_at FROM orders.orders
		WHERE tenant_id = $1::uuid AND customer_id = $2::uuid
		  AND ($3 = '' OR status = $3)
		  AND ($4 = '' OR (created_at, id) < ($5, $6::uuid))
		ORDER BY created_at DESC, id DESC LIMIT $7`, tenantID, customerID, status, cursor, curTime, curID, limit+1)
	if err != nil {
		return nil, "", err
	}
	type ref struct {
		id string
		t  time.Time
	}
	var refs []ref
	for rows.Next() {
		var r ref
		if err := rows.Scan(&r.id, &r.t); err != nil {
			rows.Close()
			return nil, "", err
		}
		refs = append(refs, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(refs) > limit {
		refs = refs[:limit]
		last := refs[len(refs)-1]
		next = encodeCursor(last.t, last.id)
	}
	out := make([]Order, 0, len(refs))
	for _, r := range refs {
		o, err := s.loadOrder(ctx, r.id, false)
		if err != nil {
			return nil, "", err
		}
		out = append(out, *o)
	}
	return out, next, nil
}

// ListAdmin 管理端订单列表（status / query 订单号或邮箱）。
func (s *Service) ListAdmin(ctx context.Context, status, query string, limit int, cursor string) ([]Order, string, error) {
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
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT id::text, created_at FROM orders.orders
		WHERE tenant_id = $1::uuid
		  AND ($2 = '' OR status = $2)
		  AND ($3 = '' OR order_number ILIKE '%' || $3 || '%' OR email ILIKE '%' || $3 || '%')
		  AND ($4 = '' OR (created_at, id) < ($5, $6::uuid))
		ORDER BY created_at DESC, id DESC LIMIT $7`, tenantID, status, query, cursor, curTime, curID, limit+1)
	if err != nil {
		return nil, "", err
	}
	type ref struct {
		id string
		t  time.Time
	}
	var refs []ref
	for rows.Next() {
		var r ref
		if err := rows.Scan(&r.id, &r.t); err != nil {
			rows.Close()
			return nil, "", err
		}
		refs = append(refs, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(refs) > limit {
		refs = refs[:limit]
		last := refs[len(refs)-1]
		next = encodeCursor(last.t, last.id)
	}
	out := make([]Order, 0, len(refs))
	for _, r := range refs {
		o, err := s.loadOrder(ctx, r.id, true)
		if err != nil {
			return nil, "", err
		}
		out = append(out, *o)
	}
	return out, next, nil
}
