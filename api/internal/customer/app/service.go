// Package app 实现会员地址簿应用服务（归属校验：只能操作本人地址，否则 404）。
package app

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
)

// Address 收货地址。
type Address struct {
	ID            string
	RecipientName string
	Phone         *string
	Line1         string
	Line2         *string
	City          string
	Province      *string
	PostalCode    *string
	CountryCode   string
	IsDefault     bool
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// Input 地址输入。
type Input struct {
	RecipientName string
	Phone         *string
	Line1         string
	Line2         *string
	City          string
	Province      *string
	PostalCode    *string
	CountryCode   string
	IsDefault     *bool
}

// Service 地址服务。
type Service struct {
	D *db.DB
}

// New 创建地址服务。
func New(d *db.DB) *Service { return &Service{D: d} }

const addrCols = `id::text, recipient_name, phone, line1, line2, city, province, postal_code, country_code, is_default, created_at, updated_at`

func scanAddress(row pgx.Row) (*Address, error) {
	var a Address
	if err := row.Scan(&a.ID, &a.RecipientName, &a.Phone, &a.Line1, &a.Line2, &a.City, &a.Province, &a.PostalCode, &a.CountryCode, &a.IsDefault, &a.CreatedAt, &a.UpdatedAt); err != nil {
		return nil, err
	}
	return &a, nil
}

func validateInput(in Input) error {
	if strings.TrimSpace(in.RecipientName) == "" {
		return apperr.Required("recipient_name")
	}
	if strings.TrimSpace(in.Line1) == "" {
		return apperr.Required("line1")
	}
	if strings.TrimSpace(in.City) == "" {
		return apperr.Required("city")
	}
	if len(in.CountryCode) != 2 {
		return apperr.InvalidFormat("country_code", "must be ISO 3166-1 alpha-2")
	}
	return nil
}

// List 列出会员地址（默认地址优先）。
func (s *Service) List(ctx context.Context, customerID string) ([]Address, error) {
	tenantID := tenant.FromContext(ctx)
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT `+addrCols+` FROM customer.addresses
		WHERE tenant_id = $1::uuid AND customer_id = $2::uuid ORDER BY is_default DESC, created_at, id`, tenantID, customerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Address{}
	for rows.Next() {
		a, err := scanAddress(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

// Create 新增地址（首个地址或 is_default=true 时设为默认）。
func (s *Service) Create(ctx context.Context, customerID string, in Input) (*Address, error) {
	tenantID := tenant.FromContext(ctx)
	if err := validateInput(in); err != nil {
		return nil, err
	}
	id := ids.New()
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		var count int
		if err := s.D.Q(ctx).QueryRow(ctx, `SELECT count(*) FROM customer.addresses WHERE tenant_id = $1::uuid AND customer_id = $2::uuid`, tenantID, customerID).Scan(&count); err != nil {
			return err
		}
		if count >= 20 {
			return apperr.New(apperr.CodeOutOfRange, "address limit reached (20)")
		}
		makeDefault := count == 0 || (in.IsDefault != nil && *in.IsDefault)
		if makeDefault {
			if _, err := s.D.Q(ctx).Exec(ctx, `UPDATE customer.addresses SET is_default = FALSE, updated_at = now() WHERE tenant_id = $1::uuid AND customer_id = $2::uuid AND is_default = TRUE`, tenantID, customerID); err != nil {
				return err
			}
		}
		_, err := s.D.Q(ctx).Exec(ctx, `
			INSERT INTO customer.addresses (tenant_id, id, customer_id, recipient_name, phone, line1, line2, city, province, postal_code, country_code, is_default, created_at, updated_at)
			VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6, $7, $8, $9, $10, $11, $12, now(), now())`,
			tenantID, id, customerID, strings.TrimSpace(in.RecipientName), in.Phone, strings.TrimSpace(in.Line1), in.Line2, strings.TrimSpace(in.City), in.Province, in.PostalCode, strings.ToUpper(in.CountryCode), makeDefault)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.get(ctx, customerID, id)
}

func (s *Service) get(ctx context.Context, customerID, id string) (*Address, error) {
	tenantID := tenant.FromContext(ctx)
	a, err := scanAddress(s.D.Q(ctx).QueryRow(ctx, `
		SELECT `+addrCols+` FROM customer.addresses WHERE tenant_id = $1::uuid AND customer_id = $2::uuid AND id = $3::uuid`, tenantID, customerID, id))
	if err != nil {
		if db.IsNoRows(err) {
			return nil, apperr.NotFound("address not found")
		}
		return nil, err
	}
	return a, nil
}

// Update 更新本人地址（他人地址 404）。
func (s *Service) Update(ctx context.Context, customerID, addressID string, in Input) (*Address, error) {
	tenantID := tenant.FromContext(ctx)
	if err := validateInput(in); err != nil {
		return nil, err
	}
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		var exists bool
		if err := s.D.Q(ctx).QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM customer.addresses WHERE tenant_id = $1::uuid AND customer_id = $2::uuid AND id = $3::uuid)`, tenantID, customerID, addressID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return apperr.NotFound("address not found")
		}
		if in.IsDefault != nil && *in.IsDefault {
			if _, err := s.D.Q(ctx).Exec(ctx, `UPDATE customer.addresses SET is_default = FALSE, updated_at = now() WHERE tenant_id = $1::uuid AND customer_id = $2::uuid AND is_default = TRUE AND id <> $3::uuid`, tenantID, customerID, addressID); err != nil {
				return err
			}
		}
		_, err := s.D.Q(ctx).Exec(ctx, `
			UPDATE customer.addresses
			SET recipient_name = $4, phone = $5, line1 = $6, line2 = $7, city = $8, province = $9, postal_code = $10, country_code = $11,
			    is_default = CASE WHEN $12::boolean IS NULL THEN is_default ELSE $12::boolean END, updated_at = now()
			WHERE tenant_id = $1::uuid AND customer_id = $2::uuid AND id = $3::uuid`,
			tenantID, customerID, addressID, strings.TrimSpace(in.RecipientName), in.Phone, strings.TrimSpace(in.Line1), in.Line2, strings.TrimSpace(in.City), in.Province, in.PostalCode, strings.ToUpper(in.CountryCode), in.IsDefault)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.get(ctx, customerID, addressID)
}

// Delete 删除本人地址；删除默认地址后顺延第一个地址为默认。
func (s *Service) Delete(ctx context.Context, customerID, addressID string) error {
	tenantID := tenant.FromContext(ctx)
	return s.D.InTx(ctx, func(ctx context.Context) error {
		var wasDefault bool
		err := s.D.Q(ctx).QueryRow(ctx, `
			SELECT is_default FROM customer.addresses WHERE tenant_id = $1::uuid AND customer_id = $2::uuid AND id = $3::uuid FOR UPDATE`, tenantID, customerID, addressID).Scan(&wasDefault)
		if err != nil {
			if db.IsNoRows(err) {
				return apperr.NotFound("address not found")
			}
			return err
		}
		if _, err := s.D.Q(ctx).Exec(ctx, `DELETE FROM customer.addresses WHERE tenant_id = $1::uuid AND customer_id = $2::uuid AND id = $3::uuid`, tenantID, customerID, addressID); err != nil {
			return err
		}
		if wasDefault {
			_, err := s.D.Q(ctx).Exec(ctx, `
				UPDATE customer.addresses SET is_default = TRUE, updated_at = now()
				WHERE tenant_id = $1::uuid AND id = (
					SELECT id FROM customer.addresses WHERE tenant_id = $1::uuid AND customer_id = $2::uuid ORDER BY created_at, id LIMIT 1
				)`, tenantID, customerID)
			return err
		}
		return nil
	})
}
