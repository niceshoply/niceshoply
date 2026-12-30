package app

import (
	"context"
	"encoding/json"
	"time"

	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
)

// Service 计价数据服务（配送方式/税率/报价单）。
type Service struct {
	D   *db.DB
	Now func() time.Time
}

// New 创建计价服务。
func New(d *db.DB) *Service { return &Service{D: d, Now: time.Now} }

// QuoteTTL 报价单有效期。
const QuoteTTL = 15 * time.Minute

// ShippingOptions 读取启用中的配送方式（按币种）。
func (s *Service) ShippingOptions(ctx context.Context, currency string) ([]ShippingOption, error) {
	tenantID := tenant.FromContext(ctx)
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT id, label, amount_minor FROM pricing.shipping_methods
		WHERE tenant_id = $1::uuid AND currency = $2 AND is_active = TRUE ORDER BY position, id`, tenantID, currency)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ShippingOption{}
	for rows.Next() {
		var o ShippingOption
		if err := rows.Scan(&o.ID, &o.Label, &o.AmountMinor); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// TaxRateBps 目的地国家税率（基点）；未配置为 0。
func (s *Service) TaxRateBps(ctx context.Context, countryCode string) (int, error) {
	if countryCode == "" {
		return 0, nil
	}
	tenantID := tenant.FromContext(ctx)
	var bps int
	err := s.D.Q(ctx).QueryRow(ctx, `
		SELECT rate_bps FROM pricing.tax_rules
		WHERE tenant_id = $1::uuid AND country_code = $2 AND is_active = TRUE`, tenantID, countryCode).Scan(&bps)
	if err != nil {
		if db.IsNoRows(err) {
			return 0, nil
		}
		return 0, err
	}
	return bps, nil
}

// Quote 报价单（pricing.quotes）。
type Quote struct {
	ID                 string
	CartID             string
	CustomerID         *string
	PricingVersion     string
	Currency           string
	Lines              []LineResult
	ShippingOptions    []ShippingOption
	ShippingMethodID   string
	SubtotalMinor      int64
	DiscountTotalMinor int64
	TaxTotalMinor      int64
	ShippingTotalMinor int64
	GrandTotalMinor    int64
	Email              *string
	Address            map[string]any
	TaxCountryCode     string
	ExpiresAt          time.Time
	CreatedAt          time.Time
}

// SaveQuote 保存报价单快照。
func (s *Service) SaveQuote(ctx context.Context, q *Quote) (*Quote, error) {
	tenantID := tenant.FromContext(ctx)
	q.ID = ids.New()
	q.CreatedAt = s.Now().UTC()
	q.ExpiresAt = q.CreatedAt.Add(QuoteTTL)
	linesJSON, _ := json.Marshal(q.Lines)
	shipJSON, _ := json.Marshal(q.ShippingOptions)
	addrJSON, _ := json.Marshal(q.Address)
	var method any
	if q.ShippingMethodID != "" {
		method = q.ShippingMethodID
	}
	var cust any
	if q.CustomerID != nil && *q.CustomerID != "" {
		cust = *q.CustomerID
	}
	var country any
	if q.TaxCountryCode != "" {
		country = q.TaxCountryCode
	}
	_, err := s.D.Q(ctx).Exec(ctx, `
		INSERT INTO pricing.quotes (tenant_id, id, cart_id, customer_id, pricing_version, currency, lines, shipping_options,
			shipping_method_id, subtotal_minor, discount_total_minor, tax_total_minor, shipping_total_minor, grand_total_minor,
			email, address, tax_country_code, expires_at, created_at)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, $5, $6, $7::jsonb, $8::jsonb, $9, $10, $11, $12, $13, $14, $15, $16::jsonb, $17, $18, $19)`,
		tenantID, q.ID, q.CartID, cust, q.PricingVersion, q.Currency, string(linesJSON), string(shipJSON),
		method, q.SubtotalMinor, q.DiscountTotalMinor, q.TaxTotalMinor, q.ShippingTotalMinor, q.GrandTotalMinor,
		q.Email, string(addrJSON), country, q.ExpiresAt, q.CreatedAt)
	if err != nil {
		return nil, err
	}
	return q, nil
}

// GetQuote 读取报价单。
func (s *Service) GetQuote(ctx context.Context, id string) (*Quote, error) {
	tenantID := tenant.FromContext(ctx)
	var q Quote
	var linesRaw, shipRaw, addrRaw []byte
	var custID *string
	var method, email, country *string
	err := s.D.Q(ctx).QueryRow(ctx, `
		SELECT id::text, cart_id::text, customer_id::text, pricing_version, currency, lines, shipping_options,
		       shipping_method_id, subtotal_minor, discount_total_minor, tax_total_minor, shipping_total_minor, grand_total_minor,
		       email, address, tax_country_code, expires_at, created_at
		FROM pricing.quotes WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, id).
		Scan(&q.ID, &q.CartID, &custID, &q.PricingVersion, &q.Currency, &linesRaw, &shipRaw, &method,
			&q.SubtotalMinor, &q.DiscountTotalMinor, &q.TaxTotalMinor, &q.ShippingTotalMinor, &q.GrandTotalMinor,
			&email, &addrRaw, &country, &q.ExpiresAt, &q.CreatedAt)
	if err != nil {
		if db.IsNoRows(err) {
			return nil, apperr.NotFound("quote not found")
		}
		return nil, err
	}
	q.CustomerID = custID
	q.ShippingMethodID = derefStr(method)
	q.Email = email
	q.TaxCountryCode = derefStr(country)
	_ = json.Unmarshal(linesRaw, &q.Lines)
	_ = json.Unmarshal(shipRaw, &q.ShippingOptions)
	_ = json.Unmarshal(addrRaw, &q.Address)
	return &q, nil
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
