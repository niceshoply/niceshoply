package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"niceshoply/api/internal/catalog/domain"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/audit"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
)

// BrandInput 创建品牌输入。
type BrandInput struct {
	Handle         string
	Name           string
	Description    *string
	LogoURL        *string
	Status         *string
	SeoTitle       *string
	SeoDescription *string
}

// BrandUpdateInput 部分更新品牌输入；nil 表示未提供（保持不变），可选文本字段传空字符串表示清空（存 NULL）。
type BrandUpdateInput struct {
	Handle         *string
	Name           *string
	Description    *string
	LogoURL        *string
	Status         *string
	SeoTitle       *string
	SeoDescription *string
}

const brandCols = `id::text, handle, name, description, logo_url, status, seo_title, seo_description, created_at, updated_at`

func scanBrand(row pgx.Row) (*domain.Brand, error) {
	var b domain.Brand
	if err := row.Scan(&b.ID, &b.Handle, &b.Name, &b.Description, &b.LogoURL, &b.Status, &b.SeoTitle, &b.SeoDescription, &b.CreatedAt, &b.UpdatedAt); err != nil {
		return nil, err
	}
	return &b, nil
}

// cleanBrandText 去空白并把空串归一为 nil；超长返回校验错误。
func cleanBrandText(v *string, max int, field string) (*string, error) {
	if v == nil {
		return nil, nil
	}
	t := strings.TrimSpace(*v)
	if t == "" {
		return nil, nil
	}
	if len([]rune(t)) > max {
		return nil, apperr.Validation(field, fmt.Sprintf("must be at most %d characters", max))
	}
	return &t, nil
}

func normalizeBrandLogo(v *string) (*string, error) {
	logo, err := cleanBrandText(v, 500, "logo_url")
	if err != nil || logo == nil {
		return logo, err
	}
	if !(strings.HasPrefix(*logo, "http://") || strings.HasPrefix(*logo, "https://") || strings.HasPrefix(*logo, "/")) {
		return nil, apperr.Validation("logo_url", "must be http(s) or site-relative")
	}
	return logo, nil
}

func resolveBrandForProduct(ctx context.Context, s *Service, tenantID, raw string) (*string, string, error) {
	bid := ids.Normalize(raw)
	if bid == "" {
		return nil, "", apperr.InvalidFormat("brand_id", "must be a UUID")
	}
	var name string
	err := s.D.Q(ctx).QueryRow(ctx, `SELECT name FROM catalog.brands WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, bid).Scan(&name)
	if err != nil {
		if db.IsNoRows(err) {
			return nil, "", apperr.Validation("brand_id", "brand not found")
		}
		return nil, "", err
	}
	return &bid, name, nil
}

func validateBrandStatus(status string) (string, error) {
	status = strings.TrimSpace(status)
	if status == "" {
		return "", apperr.Validation("status", "must be active or hidden")
	}
	if !domain.ValidBrandStatus(status) {
		return "", apperr.Validation("status", "must be active or hidden")
	}
	return status, nil
}

// ListBrands 管理端品牌列表（含隐藏品牌，created_at/id 倒序游标分页，可按 status 过滤）。
func (s *Service) ListBrands(ctx context.Context, status string, limit int, cursor string) ([]domain.Brand, string, error) {
	tenantID := tenant.FromContext(ctx)
	if status != "" && !domain.ValidBrandStatus(status) {
		return nil, "", apperr.Validation("status", "must be active or hidden")
	}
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
		SELECT `+brandCols+` FROM catalog.brands
		WHERE tenant_id = $1::uuid
		  AND ($2 = '' OR status = $2)
		  AND ($3 = '' OR (created_at, id) < ($4, $5::uuid))
		ORDER BY created_at DESC, id DESC
		LIMIT $6`, tenantID, status, cursor, curTime, curID, limit+1)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := []domain.Brand{}
	for rows.Next() {
		b, err := scanBrand(rows)
		if err != nil {
			return nil, "", err
		}
		out = append(out, *b)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		next = encodeCursor(last.CreatedAt, last.ID)
	}
	return out, next, nil
}

// GetBrand 管理端读取品牌（租户内，不存在返回 404）。
func (s *Service) GetBrand(ctx context.Context, id string) (*domain.Brand, error) {
	tenantID := tenant.FromContext(ctx)
	b, err := scanBrand(s.D.Q(ctx).QueryRow(ctx, `
		SELECT `+brandCols+` FROM catalog.brands WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, id))
	if err != nil {
		if db.IsNoRows(err) {
			return nil, apperr.NotFound("brand not found")
		}
		return nil, err
	}
	return b, nil
}

// CreateBrand 创建品牌（handle 租户内唯一）。
func (s *Service) CreateBrand(ctx context.Context, in BrandInput) (*domain.Brand, error) {
	tenantID := tenant.FromContext(ctx)
	handle := strings.TrimSpace(in.Handle)
	if !domain.ValidHandle(handle) {
		return nil, apperr.Validation("handle", "must be lowercase letters, digits and hyphens")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, apperr.Required("name")
	}
	if !domain.ValidBrandName(name) {
		return nil, apperr.Validation("name", "must be 1-120 characters")
	}
	status := domain.BrandStatusActive
	if in.Status != nil && strings.TrimSpace(*in.Status) != "" {
		st, err := validateBrandStatus(*in.Status)
		if err != nil {
			return nil, err
		}
		status = st
	}
	desc, err := cleanBrandText(in.Description, 2000, "description")
	if err != nil {
		return nil, err
	}
	logo, err := normalizeBrandLogo(in.LogoURL)
	if err != nil {
		return nil, err
	}
	seoTitle, err := cleanBrandText(in.SeoTitle, 200, "seo_title")
	if err != nil {
		return nil, err
	}
	seoDesc, err := cleanBrandText(in.SeoDescription, 500, "seo_description")
	if err != nil {
		return nil, err
	}
	id := ids.New()
	err = s.D.InTx(ctx, func(ctx context.Context) error {
		_, err := s.D.Q(ctx).Exec(ctx, `
			INSERT INTO catalog.brands (tenant_id, id, handle, name, description, logo_url, status, seo_title, seo_description, created_at, updated_at)
			VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8, $9, now(), now())`,
			tenantID, id, handle, name, desc, logo, status, seoTitle, seoDesc)
		if err != nil {
			if _, ok := db.IsUniqueViolation(err); ok {
				return domain.BrandHandleConflict(handle)
			}
			return err
		}
		actorID, reqID, ip := actorInfo(ctx)
		return audit.Write(ctx, s.D, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorAdmin, ActorID: actorID,
			Action: "catalog.brand.created", ResourceType: "brand", ResourceID: id,
			After: map[string]any{"handle": handle, "name": name, "status": status}, RequestID: reqID, IP: ip,
		})
	})
	if err != nil {
		return nil, err
	}
	return s.GetBrand(ctx, id)
}

// UpdateBrand 部分更新品牌；品牌重命名时同步已关联商品的 brand 文本。
func (s *Service) UpdateBrand(ctx context.Context, id string, in BrandUpdateInput) (*domain.Brand, error) {
	tenantID := tenant.FromContext(ctx)
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		var cur domain.Brand
		err := s.D.Q(ctx).QueryRow(ctx, `
			SELECT `+brandCols+` FROM catalog.brands WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, id).
			Scan(&cur.ID, &cur.Handle, &cur.Name, &cur.Description, &cur.LogoURL, &cur.Status, &cur.SeoTitle, &cur.SeoDescription, &cur.CreatedAt, &cur.UpdatedAt)
		if err != nil {
			if db.IsNoRows(err) {
				return apperr.NotFound("brand not found")
			}
			return err
		}
		handle, name, status := cur.Handle, cur.Name, cur.Status
		desc, logo, seoTitle, seoDesc := cur.Description, cur.LogoURL, cur.SeoTitle, cur.SeoDescription
		if in.Handle != nil {
			handle = strings.TrimSpace(*in.Handle)
			if !domain.ValidHandle(handle) {
				return apperr.Validation("handle", "must be lowercase letters, digits and hyphens")
			}
		}
		if in.Name != nil {
			name = strings.TrimSpace(*in.Name)
			if name == "" {
				return apperr.Required("name")
			}
			if !domain.ValidBrandName(name) {
				return apperr.Validation("name", "must be 1-120 characters")
			}
		}
		if in.Status != nil {
			st, err := validateBrandStatus(*in.Status)
			if err != nil {
				return err
			}
			status = st
		}
		if in.Description != nil {
			if desc, err = cleanBrandText(in.Description, 2000, "description"); err != nil {
				return err
			}
		}
		if in.LogoURL != nil {
			if logo, err = normalizeBrandLogo(in.LogoURL); err != nil {
				return err
			}
		}
		if in.SeoTitle != nil {
			if seoTitle, err = cleanBrandText(in.SeoTitle, 200, "seo_title"); err != nil {
				return err
			}
		}
		if in.SeoDescription != nil {
			if seoDesc, err = cleanBrandText(in.SeoDescription, 500, "seo_description"); err != nil {
				return err
			}
		}
		_, err = s.D.Q(ctx).Exec(ctx, `
			UPDATE catalog.brands
			SET handle = $3, name = $4, description = $5, logo_url = $6, status = $7, seo_title = $8, seo_description = $9, updated_at = now()
			WHERE tenant_id = $1::uuid AND id = $2::uuid`,
			tenantID, id, handle, name, desc, logo, status, seoTitle, seoDesc)
		if err != nil {
			if _, ok := db.IsUniqueViolation(err); ok {
				return domain.BrandHandleConflict(handle)
			}
			return err
		}
		if name != cur.Name {
			if _, err := s.D.Q(ctx).Exec(ctx, `
				UPDATE catalog.products SET brand = $3 WHERE tenant_id = $1::uuid AND brand_id = $2::uuid`,
				tenantID, id, name); err != nil {
				return err
			}
		}
		actorID, reqID, ip := actorInfo(ctx)
		return audit.Write(ctx, s.D, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorAdmin, ActorID: actorID,
			Action: "catalog.brand.updated", ResourceType: "brand", ResourceID: id,
			Before: map[string]any{"handle": cur.Handle, "name": cur.Name, "status": cur.Status},
			After:  map[string]any{"handle": handle, "name": name, "status": status}, RequestID: reqID, IP: ip,
		})
	})
	if err != nil {
		return nil, err
	}
	return s.GetBrand(ctx, id)
}

// DeleteBrand 删除品牌；仍被商品引用时返回 409 CONFLICT_STATE。
func (s *Service) DeleteBrand(ctx context.Context, id string) error {
	tenantID := tenant.FromContext(ctx)
	return s.D.InTx(ctx, func(ctx context.Context) error {
		var lockedID string
		if err := s.D.Q(ctx).QueryRow(ctx, `
			SELECT id::text FROM catalog.brands WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, id).Scan(&lockedID); err != nil {
			if db.IsNoRows(err) {
				return apperr.NotFound("brand not found")
			}
			return err
		}
		var refCount int
		if err := s.D.Q(ctx).QueryRow(ctx, `
			SELECT count(*) FROM catalog.products WHERE tenant_id = $1::uuid AND brand_id = $2::uuid`, tenantID, id).Scan(&refCount); err != nil {
			return err
		}
		if refCount > 0 {
			return apperr.New(apperr.CodeConflictState, "brand is referenced by products")
		}
		if _, err := s.D.Q(ctx).Exec(ctx, `DELETE FROM catalog.brands WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, id); err != nil {
			if db.IsForeignKeyViolation(err) {
				return apperr.New(apperr.CodeConflictState, "brand is referenced by products")
			}
			return err
		}
		actorID, reqID, ip := actorInfo(ctx)
		return audit.Write(ctx, s.D, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorAdmin, ActorID: actorID,
			Action: "catalog.brand.deleted", ResourceType: "brand", ResourceID: id, RequestID: reqID, IP: ip,
		})
	})
}

// ListPublicBrands 公开品牌列表（仅 status=active，created_at/id 倒序游标分页）。
func (s *Service) ListPublicBrands(ctx context.Context, limit int, cursor string) ([]domain.Brand, string, error) {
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
		SELECT `+brandCols+` FROM catalog.brands
		WHERE tenant_id = $1::uuid AND status = 'active'
		  AND ($2 = '' OR (created_at, id) < ($3, $4::uuid))
		ORDER BY created_at DESC, id DESC
		LIMIT $5`, tenantID, cursor, curTime, curID, limit+1)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := []domain.Brand{}
	for rows.Next() {
		b, err := scanBrand(rows)
		if err != nil {
			return nil, "", err
		}
		out = append(out, *b)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		next = encodeCursor(last.CreatedAt, last.ID)
	}
	return out, next, nil
}

// GetPublicBrand 按 handle 获取可见品牌；不存在或隐藏统一 404。
func (s *Service) GetPublicBrand(ctx context.Context, handle string) (*domain.Brand, error) {
	tenantID := tenant.FromContext(ctx)
	b, err := scanBrand(s.D.Q(ctx).QueryRow(ctx, `
		SELECT `+brandCols+` FROM catalog.brands
		WHERE tenant_id = $1::uuid AND handle = $2 AND status = 'active'`, tenantID, strings.TrimSpace(handle)))
	if err != nil {
		if db.IsNoRows(err) {
			return nil, apperr.NotFound("brand not found")
		}
		return nil, err
	}
	return b, nil
}
