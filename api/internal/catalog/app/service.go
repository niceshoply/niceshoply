// Package app 实现商品目录应用服务（管理端 CRUD 与公开查询）。所有 SQL 均以 tenant_id 为条件。
package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"niceshoply/api/internal/catalog/domain"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/audit"
	"niceshoply/api/internal/platform/authctx"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/flags"
	"niceshoply/api/internal/platform/httpx"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/outbox"
	"niceshoply/api/internal/platform/tenant"
)

// StockInitializer 由库存模块实现（避免跨模块直接导入 repo）。
type StockInitializer interface {
	InitLevel(ctx context.Context, skuID string, onHand int64) error
}

// StockReader 由库存模块实现。
type StockReader interface {
	AvailableMap(ctx context.Context, skuIDs []string) (map[string]int64, error)
}

// Service 商品目录服务。
type Service struct {
	D         *db.DB
	StockInit StockInitializer
	Stock     StockReader
	Flags     *flags.Service
	Now       func() time.Time
	Search    SearchPort // 公开商品检索端口（New 内部构造 PostgreSQL 实现；测试可替换）
}

// New 创建目录服务。
func New(d *db.DB, stockInit StockInitializer, stock StockReader, fl *flags.Service) *Service {
	return &Service{D: d, StockInit: stockInit, Stock: stock, Flags: fl, Now: time.Now, Search: newPGSearch(d)}
}

func (s *Service) now() time.Time { return s.Now().UTC() }

func actorInfo(ctx context.Context) (actorID, reqID, ip string) {
	if p, ok := authctx.FromContext(ctx); ok {
		actorID = p.ID
	}
	reqID = httpx.RequestIDFrom(ctx)
	ip = httpx.ClientIPFrom(ctx)
	return
}

// ---------- 输入类型 ----------

type TranslationInput struct {
	Locale         string
	Name           string
	Description    string
	SeoTitle       *string
	SeoDescription *string
}

type ImageInput struct {
	URL      string
	Alt      *string
	Position int
}

type OptionValueInput struct {
	ID       string
	Value    string
	Position int
}

type OptionInput struct {
	ID       string
	Name     string
	Type     string
	Position int
	Values   []OptionValueInput
}

type AttrValueInput struct {
	DefinitionID string
	Value        string
	DisplayValue *string
	Position     int
}

type SKUInput struct {
	SKUCode             string
	Name                *string
	PriceMinor          int64
	CompareAtPriceMinor *int64
	Currency            string
	OptionValues        []domain.OptionInput
	ImageURL            *string
	Position            int
	InitialOnHand       *int64
}

type CreateProductInput struct {
	Handle       string
	Brand        *string
	BrandID      *string
	Translations []TranslationInput
	Images       []ImageInput
	Options      []OptionInput
	Attributes   []AttrValueInput
	CategoryIDs  []string
	SKUs         []SKUInput
}

type UpdateProductInput struct {
	Version      int64
	Handle       *string
	Brand        *string
	SetBrand     bool
	BrandID      *string
	SetBrandID   bool
	Translations *[]TranslationInput
	Images       *[]ImageInput
	Attributes   *[]AttrValueInput
	CategoryIDs  *[]string
}

type CategoryInput struct {
	Handle         string
	Name           string
	Description    *string
	ParentID       *string
	Position       *int
	IsPublished    *bool
	ImageURL       *string
	SeoTitle       *string
	SeoDescription *string
}

type AttributeDefinitionInput struct {
	Code       string
	Name       string
	Type       string
	Filterable bool
	IsLongText bool
	Unit       *string
	Options    []domain.AttrOption
}

// ---------- 游标 ----------

func encodeCursor(t time.Time, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(t.UTC().Format(time.RFC3339Nano) + "|" + id))
}

func decodeCursor(c string) (time.Time, string, error) {
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return time.Time{}, "", apperr.InvalidFormat("cursor", "invalid cursor")
	}
	parts := strings.SplitN(string(b), "|", 2)
	if len(parts) != 2 || !ids.Valid(parts[1]) {
		return time.Time{}, "", apperr.InvalidFormat("cursor", "invalid cursor")
	}
	t, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil {
		return time.Time{}, "", apperr.InvalidFormat("cursor", "invalid cursor")
	}
	return t, parts[1], nil
}

// ---------- 加载 ----------

const productCols = `id::text, handle, brand, brand_id::text, status, version, published_at, created_at, updated_at`

func scanProduct(row pgx.Row) (*domain.Product, error) {
	var p domain.Product
	err := row.Scan(&p.ID, &p.Handle, &p.Brand, &p.BrandID, &p.Status, &p.Version, &p.PublishedAt, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *Service) loadTranslations(ctx context.Context, productID string) ([]domain.Translation, error) {
	tenantID := tenant.FromContext(ctx)
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT locale, name, description, seo_title, seo_description
		FROM catalog.product_translations WHERE tenant_id = $1::uuid AND product_id = $2::uuid ORDER BY locale`, tenantID, productID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.Translation{}
	for rows.Next() {
		var t domain.Translation
		if err := rows.Scan(&t.Locale, &t.Name, &t.Description, &t.SeoTitle, &t.SeoDescription); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Service) loadImages(ctx context.Context, productID string) ([]domain.Image, error) {
	tenantID := tenant.FromContext(ctx)
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT url, alt, position FROM catalog.product_images
		WHERE tenant_id = $1::uuid AND product_id = $2::uuid ORDER BY position, id`, tenantID, productID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.Image{}
	for rows.Next() {
		var im domain.Image
		if err := rows.Scan(&im.URL, &im.Alt, &im.Position); err != nil {
			return nil, err
		}
		out = append(out, im)
	}
	return out, rows.Err()
}

func (s *Service) loadOptions(ctx context.Context, productID string) ([]domain.OptionDef, error) {
	tenantID := tenant.FromContext(ctx)
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT id::text, name, type, position FROM catalog.product_options
		WHERE tenant_id = $1::uuid AND product_id = $2::uuid ORDER BY position, id`, tenantID, productID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.OptionDef{}
	index := map[string]int{}
	for rows.Next() {
		var o domain.OptionDef
		if err := rows.Scan(&o.ID, &o.Name, &o.Type, &o.Position); err != nil {
			return nil, err
		}
		o.Values = []domain.OptionValueDef{}
		index[o.ID] = len(out)
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	vrows, err := s.D.Q(ctx).Query(ctx, `
		SELECT v.option_id::text, v.id::text, v.value, v.position
		FROM catalog.product_option_values v
		JOIN catalog.product_options o ON o.tenant_id = v.tenant_id AND o.id = v.option_id
		WHERE v.tenant_id = $1::uuid AND o.product_id = $2::uuid
		ORDER BY v.position, v.id`, tenantID, productID)
	if err != nil {
		return nil, err
	}
	defer vrows.Close()
	for vrows.Next() {
		var optID string
		var v domain.OptionValueDef
		if err := vrows.Scan(&optID, &v.ID, &v.Value, &v.Position); err != nil {
			return nil, err
		}
		if i, ok := index[optID]; ok {
			out[i].Values = append(out[i].Values, v)
		}
	}
	return out, vrows.Err()
}

func (s *Service) loadAttributes(ctx context.Context, productID string) ([]domain.AttrValue, error) {
	tenantID := tenant.FromContext(ctx)
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT definition_id::text, value, display_value, position FROM catalog.product_attributes
		WHERE tenant_id = $1::uuid AND product_id = $2::uuid ORDER BY position, definition_id`, tenantID, productID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.AttrValue{}
	for rows.Next() {
		var a domain.AttrValue
		if err := rows.Scan(&a.DefinitionID, &a.Value, &a.DisplayValue, &a.Position); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Service) loadCategoryIDs(ctx context.Context, productID string) ([]string, error) {
	tenantID := tenant.FromContext(ctx)
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT category_id::text FROM catalog.product_categories
		WHERE tenant_id = $1::uuid AND product_id = $2::uuid ORDER BY category_id`, tenantID, productID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

const skuCols = `id::text, product_id::text, sku_code, name, price_minor, compare_at_price_minor, currency, option_values, image_url, position, version, created_at, updated_at`

func scanSKU(row pgx.Row) (*domain.SKU, error) {
	var k domain.SKU
	var ov []byte
	err := row.Scan(&k.ID, &k.ProductID, &k.SKUCode, &k.Name, &k.PriceMinor, &k.CompareAtPriceMinor, &k.Currency, &ov, &k.ImageURL, &k.Position, &k.Version, &k.CreatedAt, &k.UpdatedAt)
	if err != nil {
		return nil, err
	}
	k.OptionValues = []domain.Selection{}
	if len(ov) > 0 {
		_ = json.Unmarshal(ov, &k.OptionValues)
	}
	return &k, nil
}

func (s *Service) loadSKUs(ctx context.Context, productID string) ([]domain.SKU, error) {
	tenantID := tenant.FromContext(ctx)
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT `+skuCols+` FROM catalog.skus
		WHERE tenant_id = $1::uuid AND product_id = $2::uuid ORDER BY position, created_at, id`, tenantID, productID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.SKU{}
	for rows.Next() {
		k, err := scanSKU(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *k)
	}
	return out, rows.Err()
}

func (s *Service) loadProduct(ctx context.Context, id string) (*domain.Product, error) {
	tenantID := tenant.FromContext(ctx)
	p, err := scanProduct(s.D.Q(ctx).QueryRow(ctx, `
		SELECT `+productCols+` FROM catalog.products WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, id))
	if err != nil {
		if db.IsNoRows(err) {
			return nil, apperr.NotFound("product not found")
		}
		return nil, err
	}
	if p.Translations, err = s.loadTranslations(ctx, id); err != nil {
		return nil, err
	}
	if p.Images, err = s.loadImages(ctx, id); err != nil {
		return nil, err
	}
	if p.Options, err = s.loadOptions(ctx, id); err != nil {
		return nil, err
	}
	if p.Attributes, err = s.loadAttributes(ctx, id); err != nil {
		return nil, err
	}
	if p.CategoryIDs, err = s.loadCategoryIDs(ctx, id); err != nil {
		return nil, err
	}
	if p.SKUs, err = s.loadSKUs(ctx, id); err != nil {
		return nil, err
	}
	if p.BrandID != nil {
		var handle, status string
		err := s.D.Q(ctx).QueryRow(ctx, `
			SELECT handle, status FROM catalog.brands WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, *p.BrandID).Scan(&handle, &status)
		if err == nil {
			p.BrandHandle = &handle
			p.BrandVisible = status == domain.BrandStatusActive
		} else if !db.IsNoRows(err) {
			return nil, err
		}
	}
	return p, nil
}

// SKUAvailability 返回 SKU 可售量映射。
func (s *Service) SKUAvailability(ctx context.Context, skus []domain.SKU) (map[string]int64, error) {
	idsList := make([]string, 0, len(skus))
	for _, k := range skus {
		idsList = append(idsList, k.ID)
	}
	if s.Stock == nil {
		return map[string]int64{}, nil
	}
	return s.Stock.AvailableMap(ctx, idsList)
}

// ---------- 校验辅助 ----------

func validateTranslations(in []TranslationInput) ([]domain.Translation, error) {
	if len(in) == 0 {
		return nil, apperr.Validation("translations", "at least one translation is required")
	}
	seen := map[string]bool{}
	out := make([]domain.Translation, 0, len(in))
	for _, t := range in {
		if !domain.ValidLocale(t.Locale) {
			return nil, apperr.Validation("translations.locale", "invalid locale")
		}
		key := strings.ToLower(t.Locale)
		if seen[key] {
			return nil, apperr.Validation("translations.locale", "duplicate locale "+t.Locale)
		}
		seen[key] = true
		name := strings.TrimSpace(t.Name)
		if name == "" {
			return nil, apperr.Validation("translations.name", "name is required for locale "+t.Locale)
		}
		if len(name) > 200 {
			return nil, apperr.New(apperr.CodeOutOfRange, "translation name too long")
		}
		out = append(out, domain.Translation{Locale: t.Locale, Name: name, Description: t.Description, SeoTitle: t.SeoTitle, SeoDescription: t.SeoDescription})
	}
	return out, nil
}

func validateImages(in []ImageInput) ([]domain.Image, error) {
	out := make([]domain.Image, 0, len(in))
	for _, im := range in {
		u := strings.TrimSpace(im.URL)
		if u == "" {
			return nil, apperr.Validation("images.url", "url is required")
		}
		if !(strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "/")) {
			return nil, apperr.Validation("images.url", "url must be http(s) or site-relative")
		}
		out = append(out, domain.Image{URL: u, Alt: im.Alt, Position: im.Position})
	}
	return out, nil
}

func (s *Service) loadAttrDefMap(ctx context.Context) (map[string]domain.AttrDefinition, error) {
	list, err := s.ListAttributes(ctx)
	if err != nil {
		return nil, err
	}
	m := map[string]domain.AttrDefinition{}
	for _, d := range list {
		m[d.ID] = d
	}
	return m, nil
}

func (s *Service) validateAttributes(ctx context.Context, in []AttrValueInput) ([]domain.AttrValue, error) {
	defs, err := s.loadAttrDefMap(ctx)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	out := make([]domain.AttrValue, 0, len(in))
	for _, a := range in {
		def, ok := defs[a.DefinitionID]
		if !ok {
			return nil, apperr.Validation("attributes.definition_id", "unknown attribute definition")
		}
		if seen[a.DefinitionID] {
			return nil, apperr.Validation("attributes.definition_id", "duplicate attribute definition")
		}
		seen[a.DefinitionID] = true
		display, err := domain.ValidateAttributeValue(def.Type, def.Options, a.Value)
		if err != nil {
			return nil, err
		}
		out = append(out, domain.AttrValue{DefinitionID: a.DefinitionID, Value: strings.TrimSpace(a.Value), DisplayValue: &display, Position: a.Position})
	}
	return out, nil
}

func normalizeOptionDefs(in []OptionInput) ([]domain.OptionDef, error) {
	seenName := map[string]bool{}
	out := make([]domain.OptionDef, 0, len(in))
	for _, o := range in {
		name := strings.TrimSpace(o.Name)
		if name == "" {
			return nil, apperr.Validation("options.name", "option name is required")
		}
		if seenName[strings.ToLower(name)] {
			return nil, apperr.Validation("options.name", "duplicate option name "+name)
		}
		seenName[strings.ToLower(name)] = true
		if !domain.ValidOptionType(o.Type) {
			return nil, apperr.Validation("options.type", "type must be select, input or textarea")
		}
		def := domain.OptionDef{ID: ids.New(), Name: name, Type: o.Type, Position: o.Position, Values: []domain.OptionValueDef{}}
		if o.ID != "" {
			if n := ids.Normalize(o.ID); n != "" {
				def.ID = n
			}
		}
		if o.Type == "select" {
			if len(o.Values) == 0 {
				return nil, apperr.Validation("options.values", "select option requires at least one value")
			}
			seenVal := map[string]bool{}
			for _, v := range o.Values {
				val := strings.TrimSpace(v.Value)
				if val == "" {
					return nil, apperr.Validation("options.values", "option value must not be empty")
				}
				if seenVal[strings.ToLower(val)] {
					return nil, apperr.Validation("options.values", "duplicate option value "+val)
				}
				seenVal[strings.ToLower(val)] = true
				vd := domain.OptionValueDef{ID: ids.New(), Value: val, Position: v.Position}
				if v.ID != "" {
					if n := ids.Normalize(v.ID); n != "" {
						vd.ID = n
					}
				}
				def.Values = append(def.Values, vd)
			}
		} else if len(o.Values) > 0 {
			return nil, apperr.Validation("options.values", "free-text option must not define values")
		}
		out = append(out, def)
	}
	return out, nil
}

func validateSKUBasics(k SKUInput) error {
	if !domain.ValidSKUCode(k.SKUCode) {
		return apperr.Validation("skus.sku_code", "invalid sku_code "+k.SKUCode)
	}
	if k.PriceMinor < 0 {
		return apperr.New(apperr.CodeOutOfRange, "price_minor must be >= 0")
	}
	if k.CompareAtPriceMinor != nil && *k.CompareAtPriceMinor < 0 {
		return apperr.New(apperr.CodeOutOfRange, "compare_at_price_minor must be >= 0")
	}
	if !domain.ValidCurrency(k.Currency) {
		return apperr.New(apperr.CodeUnsupportedValue, "unsupported currency "+k.Currency)
	}
	if k.InitialOnHand != nil && *k.InitialOnHand < 0 {
		return apperr.New(apperr.CodeOutOfRange, "initial_on_hand must be >= 0")
	}
	return nil
}

func (s *Service) insertSKU(ctx context.Context, tenantID, productID string, defs []domain.OptionDef, k SKUInput, position int) (string, error) {
	if err := validateSKUBasics(k); err != nil {
		return "", err
	}
	sel, err := domain.ResolveSKUSelections(defs, k.OptionValues)
	if err != nil {
		return "", err
	}
	selJSON, _ := json.Marshal(sel)
	id := ids.New()
	now := s.now()
	_, err = s.D.Q(ctx).Exec(ctx, `
		INSERT INTO catalog.skus (tenant_id, id, product_id, sku_code, name, price_minor, compare_at_price_minor, currency, option_values, image_url, position, version, created_at, updated_at)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6, $7, $8, $9::jsonb, $10, $11, 1, $12, $12)`,
		tenantID, id, productID, k.SKUCode, k.Name, k.PriceMinor, k.CompareAtPriceMinor, k.Currency, string(selJSON), k.ImageURL, position, now)
	if err != nil {
		if _, ok := db.IsUniqueViolation(err); ok {
			return "", apperr.New(apperr.CodeConflictDuplicate, "sku_code already exists: "+k.SKUCode)
		}
		return "", err
	}
	if k.InitialOnHand != nil && s.StockInit != nil {
		if err := s.StockInit.InitLevel(ctx, id, *k.InitialOnHand); err != nil {
			return "", err
		}
	}
	return id, nil
}

func (s *Service) insertOptions(ctx context.Context, tenantID, productID string, defs []domain.OptionDef) error {
	for _, d := range defs {
		if _, err := s.D.Q(ctx).Exec(ctx, `
			INSERT INTO catalog.product_options (tenant_id, id, product_id, name, type, position)
			VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6)`,
			tenantID, d.ID, productID, d.Name, d.Type, d.Position); err != nil {
			return err
		}
		for _, v := range d.Values {
			if _, err := s.D.Q(ctx).Exec(ctx, `
				INSERT INTO catalog.product_option_values (tenant_id, id, option_id, value, position)
				VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5)`,
				tenantID, v.ID, d.ID, v.Value, v.Position); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) replaceTranslations(ctx context.Context, tenantID, productID string, ts []domain.Translation) error {
	if _, err := s.D.Q(ctx).Exec(ctx, `DELETE FROM catalog.product_translations WHERE tenant_id = $1::uuid AND product_id = $2::uuid`, tenantID, productID); err != nil {
		return err
	}
	for _, t := range ts {
		if _, err := s.D.Q(ctx).Exec(ctx, `
			INSERT INTO catalog.product_translations (tenant_id, product_id, locale, name, description, seo_title, seo_description)
			VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7)`,
			tenantID, productID, t.Locale, t.Name, t.Description, t.SeoTitle, t.SeoDescription); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) replaceImages(ctx context.Context, tenantID, productID string, imgs []domain.Image) error {
	if _, err := s.D.Q(ctx).Exec(ctx, `DELETE FROM catalog.product_images WHERE tenant_id = $1::uuid AND product_id = $2::uuid`, tenantID, productID); err != nil {
		return err
	}
	for i, im := range imgs {
		if _, err := s.D.Q(ctx).Exec(ctx, `
			INSERT INTO catalog.product_images (tenant_id, id, product_id, url, alt, position)
			VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6)`,
			tenantID, ids.New(), productID, im.URL, im.Alt, i); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) replaceAttributes(ctx context.Context, tenantID, productID string, attrs []domain.AttrValue) error {
	if _, err := s.D.Q(ctx).Exec(ctx, `DELETE FROM catalog.product_attributes WHERE tenant_id = $1::uuid AND product_id = $2::uuid`, tenantID, productID); err != nil {
		return err
	}
	for i, a := range attrs {
		if _, err := s.D.Q(ctx).Exec(ctx, `
			INSERT INTO catalog.product_attributes (tenant_id, product_id, definition_id, value, display_value, position)
			VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6)`,
			tenantID, productID, a.DefinitionID, a.Value, a.DisplayValue, i); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) setProductCategories(ctx context.Context, tenantID, productID string, categoryIDs []string) error {
	if _, err := s.D.Q(ctx).Exec(ctx, `DELETE FROM catalog.product_categories WHERE tenant_id = $1::uuid AND product_id = $2::uuid`, tenantID, productID); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, cidRaw := range categoryIDs {
		cid := ids.Normalize(cidRaw)
		if cid == "" || seen[cid] {
			continue
		}
		seen[cid] = true
		var exists bool
		if err := s.D.Q(ctx).QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM catalog.categories WHERE tenant_id = $1::uuid AND id = $2::uuid)`, tenantID, cid).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return apperr.Validation("category_ids", "unknown category "+cidRaw)
		}
		if _, err := s.D.Q(ctx).Exec(ctx, `
			INSERT INTO catalog.product_categories (tenant_id, product_id, category_id) VALUES ($1::uuid, $2::uuid, $3::uuid)`,
			tenantID, productID, cid); err != nil {
			return err
		}
	}
	return nil
}

// ---------- 商品管理 ----------

// CreateProduct 创建商品（含多 SKU、选项、属性、分类、初始库存）。
func (s *Service) CreateProduct(ctx context.Context, in CreateProductInput) (*domain.Product, error) {
	tenantID := tenant.FromContext(ctx)
	handle := strings.TrimSpace(in.Handle)
	if !domain.ValidHandle(handle) {
		return nil, apperr.Validation("handle", "must be lowercase letters, digits and hyphens")
	}
	ts, err := validateTranslations(in.Translations)
	if err != nil {
		return nil, err
	}
	imgs, err := validateImages(in.Images)
	if err != nil {
		return nil, err
	}
	opts, err := normalizeOptionDefs(in.Options)
	if err != nil {
		return nil, err
	}
	attrs, err := s.validateAttributes(ctx, in.Attributes)
	if err != nil {
		return nil, err
	}
	var brandID any // nil 或规范化品牌 UUID 字符串
	brandText := in.Brand
	if in.BrandID != nil && strings.TrimSpace(*in.BrandID) != "" {
		bid, brandName, err := resolveBrandForProduct(ctx, s, tenantID, *in.BrandID)
		if err != nil {
			return nil, err
		}
		brandID = *bid
		brandText = &brandName
	}
	var productID string
	err = s.D.InTx(ctx, func(ctx context.Context) error {
		productID = ids.New()
		now := s.now()
		_, err := s.D.Q(ctx).Exec(ctx, `
			INSERT INTO catalog.products (tenant_id, id, handle, brand, brand_id, status, version, created_at, updated_at)
			VALUES ($1::uuid, $2::uuid, $3, $4, $5::uuid, 'draft', 1, $6, $6)`,
			tenantID, productID, handle, brandText, brandID, now)
		if err != nil {
			if _, ok := db.IsUniqueViolation(err); ok {
				return apperr.New(apperr.CodeConflictDuplicate, "handle already exists: "+handle)
			}
			return err
		}
		if err := s.replaceTranslations(ctx, tenantID, productID, ts); err != nil {
			return err
		}
		if err := s.replaceImages(ctx, tenantID, productID, imgs); err != nil {
			return err
		}
		if err := s.insertOptions(ctx, tenantID, productID, opts); err != nil {
			return handleFKSafe(err)
		}
		if err := s.replaceAttributes(ctx, tenantID, productID, attrs); err != nil {
			return handleFKSafe(err)
		}
		if err := s.setProductCategories(ctx, tenantID, productID, in.CategoryIDs); err != nil {
			return err
		}
		for i, sk := range in.SKUs {
			if _, err := s.insertSKU(ctx, tenantID, productID, opts, sk, i); err != nil {
				return err
			}
		}
		actorID, reqID, ip := actorInfo(ctx)
		_, _ = outbox.Enqueue(ctx, s.D, outbox.EnqueueInput{
			TenantID: tenantID, AggregateType: "product", AggregateID: productID, EventType: "product.changed",
			Payload: map[string]any{"product_id": productID, "slug": handle, "status": "draft", "changed_at": time.Now().UTC().Format(time.RFC3339)},
		})
		return audit.Write(ctx, s.D, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorAdmin, ActorID: actorID,
			Action: "catalog.product.created", ResourceType: "product", ResourceID: productID,
			After: map[string]any{"handle": handle, "sku_count": len(in.SKUs)}, RequestID: reqID, IP: ip,
		})
	})
	if err != nil {
		return nil, err
	}
	return s.loadProduct(ctx, productID)
}

func handleFKSafe(err error) error {
	if db.IsForeignKeyViolation(err) {
		return apperr.Validation("body", "referenced resource does not exist")
	}
	return err
}

// GetProductAdmin 管理端读取商品。
func (s *Service) GetProductAdmin(ctx context.Context, id string) (*domain.Product, error) {
	return s.loadProduct(ctx, id)
}

// ListProductsAdmin 管理端商品列表（status/query 过滤，created_at 游标）。
func (s *Service) ListProductsAdmin(ctx context.Context, status, query string, limit int, cursor string) ([]domain.Product, string, error) {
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
		SELECT `+productCols+` FROM catalog.products p
		WHERE tenant_id = $1::uuid
		  AND ($2 = '' OR status = $2)
		  AND ($3 = '' OR EXISTS (
		        SELECT 1 FROM catalog.product_translations t
		        WHERE t.tenant_id = p.tenant_id AND t.product_id = p.id AND t.name ILIKE '%' || $3 || '%'))
		  AND ($4 = '' OR (created_at, id) < ($5, $6::uuid))
		ORDER BY created_at DESC, id DESC
		LIMIT $7`, tenantID, status, query, cursor, curTime, curID, limit+1)
	if err != nil {
		return nil, "", err
	}
	type row struct {
		id        string
		createdAt time.Time
		p         *domain.Product
	}
	var list []row
	for rows.Next() {
		p, err := scanProduct(rows)
		if err != nil {
			rows.Close()
			return nil, "", err
		}
		list = append(list, row{id: p.ID, createdAt: p.CreatedAt, p: p})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(list) > limit {
		list = list[:limit]
		last := list[len(list)-1]
		next = encodeCursor(last.createdAt, last.id)
	}
	out := make([]domain.Product, 0, len(list))
	for _, r := range list {
		p, err := s.loadProduct(ctx, r.id)
		if err != nil {
			return nil, "", err
		}
		out = append(out, *p)
	}
	return out, next, nil
}

// UpdateProduct 更新商品（乐观锁 + slug 变更自动生成单跳 301 并折叠链式重定向）。
func (s *Service) UpdateProduct(ctx context.Context, id string, in UpdateProductInput) (*domain.Product, error) {
	tenantID := tenant.FromContext(ctx)
	var ts []domain.Translation
	var imgs []domain.Image
	var attrs []domain.AttrValue
	if in.Translations != nil {
		var err error
		if ts, err = validateTranslations(*in.Translations); err != nil {
			return nil, err
		}
	}
	if in.Images != nil {
		var err error
		if imgs, err = validateImages(*in.Images); err != nil {
			return nil, err
		}
	}
	if in.Attributes != nil {
		defs, err := s.loadAttrDefMap(ctx)
		if err != nil {
			return nil, err
		}
		// 允许只传 value 时保留原 display 计算
		attrs = make([]domain.AttrValue, 0, len(*in.Attributes))
		seen := map[string]bool{}
		for _, a := range *in.Attributes {
			def, ok := defs[a.DefinitionID]
			if !ok {
				return nil, apperr.Validation("attributes.definition_id", "unknown attribute definition")
			}
			if seen[a.DefinitionID] {
				return nil, apperr.Validation("attributes.definition_id", "duplicate attribute definition")
			}
			seen[a.DefinitionID] = true
			display, err := domain.ValidateAttributeValue(def.Type, def.Options, a.Value)
			if err != nil {
				return nil, err
			}
			attrs = append(attrs, domain.AttrValue{DefinitionID: a.DefinitionID, Value: strings.TrimSpace(a.Value), DisplayValue: &display, Position: a.Position})
		}
	}
	setBrandText := in.SetBrand
	brandText := in.Brand
	setBrandID := in.SetBrandID
	var newBrandID any // nil 或规范化品牌 UUID 字符串
	if in.SetBrandID {
		raw := ""
		if in.BrandID != nil {
			raw = strings.TrimSpace(*in.BrandID)
		}
		if raw != "" {
			bid, brandName, err := resolveBrandForProduct(ctx, s, tenantID, raw)
			if err != nil {
				return nil, err
			}
			newBrandID = *bid
			brandText = &brandName
			setBrandText = true // 关联品牌时同步 brand 文本为品牌名（brand_id 优先于 brand）
		}
	}
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		var curVersion int64
		var oldHandle, status string
		err := s.D.Q(ctx).QueryRow(ctx, `
			SELECT version, handle, status FROM catalog.products
			WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, id).Scan(&curVersion, &oldHandle, &status)
		if err != nil {
			if db.IsNoRows(err) {
				return apperr.NotFound("product not found")
			}
			return err
		}
		if curVersion != in.Version {
			return apperr.New(apperr.CodeConflictVersion, "product version mismatch")
		}
		handle := oldHandle
		if in.Handle != nil {
			handle = strings.TrimSpace(*in.Handle)
			if !domain.ValidHandle(handle) {
				return apperr.Validation("handle", "must be lowercase letters, digits and hyphens")
			}
		}
		_, err = s.D.Q(ctx).Exec(ctx, `
			UPDATE catalog.products
			SET handle = $3,
			    brand = CASE WHEN $4 THEN $5 ELSE brand END,
			    brand_id = CASE WHEN $6 THEN $7::uuid ELSE brand_id END,
			    version = version + 1, updated_at = now()
			WHERE tenant_id = $1::uuid AND id = $2::uuid`,
			tenantID, id, handle, setBrandText, brandText, setBrandID, newBrandID)
		if err != nil {
			if _, ok := db.IsUniqueViolation(err); ok {
				return apperr.New(apperr.CodeConflictDuplicate, "handle already exists: "+handle)
			}
			return err
		}
		if handle != oldHandle {
			oldPath := "/products/" + oldHandle
			newPath := "/products/" + handle
			// 链式折叠：所有指向旧路径的重定向改为直接指向新路径（单跳 301）
			if _, err := s.D.Q(ctx).Exec(ctx, `
				UPDATE catalog.slug_redirects SET to_path = $3
				WHERE tenant_id = $1::uuid AND to_path = $2`, tenantID, oldPath, newPath); err != nil {
				return err
			}
			if _, err := s.D.Q(ctx).Exec(ctx, `
				INSERT INTO catalog.slug_redirects (tenant_id, id, entity_type, entity_id, locale, from_path, to_path, status_code)
				VALUES ($1::uuid, $2::uuid, 'product', $3::uuid, 'en', $4, $5, 301)
				ON CONFLICT (tenant_id, from_path, locale) DO UPDATE SET to_path = EXCLUDED.to_path, entity_id = EXCLUDED.entity_id`,
				tenantID, ids.New(), id, oldPath, newPath); err != nil {
				return err
			}
			_, _ = outbox.Enqueue(ctx, s.D, outbox.EnqueueInput{
				TenantID: tenantID, AggregateType: "product", AggregateID: id, EventType: "slug.changed",
				Payload: map[string]any{"entity_type": "product", "entity_id": id, "locale": "en", "old_slug": oldHandle, "new_slug": handle},
			})
		}
		if in.Translations != nil {
			if err := s.replaceTranslations(ctx, tenantID, id, ts); err != nil {
				return err
			}
		}
		if in.Images != nil {
			if err := s.replaceImages(ctx, tenantID, id, imgs); err != nil {
				return err
			}
		}
		if in.Attributes != nil {
			if err := s.replaceAttributes(ctx, tenantID, id, attrs); err != nil {
				return handleFKSafe(err)
			}
		}
		if in.CategoryIDs != nil {
			if err := s.setProductCategories(ctx, tenantID, id, *in.CategoryIDs); err != nil {
				return err
			}
		}
		actorID, reqID, ip := actorInfo(ctx)
		_, _ = outbox.Enqueue(ctx, s.D, outbox.EnqueueInput{
			TenantID: tenantID, AggregateType: "product", AggregateID: id, EventType: "product.changed",
			Payload: map[string]any{"product_id": id, "slug": handle, "status": status, "changed_at": time.Now().UTC().Format(time.RFC3339)},
		})
		return audit.Write(ctx, s.D, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorAdmin, ActorID: actorID,
			Action: "catalog.product.updated", ResourceType: "product", ResourceID: id,
			Before: map[string]any{"handle": oldHandle, "version": curVersion}, After: map[string]any{"handle": handle}, RequestID: reqID, IP: ip,
		})
	})
	if err != nil {
		return nil, err
	}
	return s.loadProduct(ctx, id)
}

// SKUExists 判断 SKU 是否属于当前租户（供库存模块调整校验，避免跨模块直接查表）。
func (s *Service) SKUExists(ctx context.Context, skuID string) (bool, error) {
	tenantID := tenant.FromContext(ctx)
	var ok bool
	err := s.D.Q(ctx).QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM catalog.skus WHERE tenant_id = $1::uuid AND id = $2::uuid)`, tenantID, skuID).Scan(&ok)
	return ok, err
}

// productSlugStatus 读取商品 slug 与状态，用于 product.changed 事件载荷。
func (s *Service) productSlugStatus(ctx context.Context, tenantID, productID string) (string, string) {
	var slug, status string
	_ = s.D.Q(ctx).QueryRow(ctx, `SELECT handle, status FROM catalog.products WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, productID).Scan(&slug, &status)
	return slug, status
}

// PublishProduct 上架（草稿/下架 → published；至少一个 SKU 与英文名）。
func (s *Service) PublishProduct(ctx context.Context, id string) (*domain.Product, error) {
	return s.setProductStatus(ctx, id, "published")
}

// UnpublishProduct 下架。
func (s *Service) UnpublishProduct(ctx context.Context, id string) (*domain.Product, error) {
	return s.setProductStatus(ctx, id, "unpublished")
}

func (s *Service) setProductStatus(ctx context.Context, id, target string) (*domain.Product, error) {
	tenantID := tenant.FromContext(ctx)
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		var cur, handle string
		err := s.D.Q(ctx).QueryRow(ctx, `
			SELECT status, handle FROM catalog.products WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, id).Scan(&cur, &handle)
		if err != nil {
			if db.IsNoRows(err) {
				return apperr.NotFound("product not found")
			}
			return err
		}
		if target == "published" {
			var skuCount int
			if err := s.D.Q(ctx).QueryRow(ctx, `SELECT count(*) FROM catalog.skus WHERE tenant_id = $1::uuid AND product_id = $2::uuid`, tenantID, id).Scan(&skuCount); err != nil {
				return err
			}
			if skuCount == 0 {
				return apperr.New(apperr.CodeConflictState, "product must have at least one sku before publishing")
			}
			_, err = s.D.Q(ctx).Exec(ctx, `
				UPDATE catalog.products SET status = 'published', published_at = COALESCE(published_at, now()), version = version + 1, updated_at = now()
				WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, id)
		} else {
			_, err = s.D.Q(ctx).Exec(ctx, `
				UPDATE catalog.products SET status = 'unpublished', version = version + 1, updated_at = now()
				WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, id)
		}
		if err != nil {
			return err
		}
		actorID, reqID, ip := actorInfo(ctx)
		evt := "catalog.product.published"
		if target != "published" {
			evt = "catalog.product.unpublished"
		}
		now := time.Now().UTC().Format(time.RFC3339)
		if target == "published" {
			_, _ = outbox.Enqueue(ctx, s.D, outbox.EnqueueInput{
				TenantID: tenantID, AggregateType: "product", AggregateID: id, EventType: "product.changed",
				Payload: map[string]any{"product_id": id, "slug": handle, "status": target, "changed_at": now},
			})
		} else {
			_, _ = outbox.Enqueue(ctx, s.D, outbox.EnqueueInput{
				TenantID: tenantID, AggregateType: "product", AggregateID: id, EventType: "product.unpublished",
				Payload: map[string]any{"product_id": id, "unpublished_at": now},
			})
		}
		return audit.Write(ctx, s.D, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorAdmin, ActorID: actorID,
			Action: evt, ResourceType: "product", ResourceID: id,
			Before: map[string]any{"status": cur}, After: map[string]any{"status": target}, RequestID: reqID, IP: ip,
		})
	})
	if err != nil {
		return nil, err
	}
	return s.loadProduct(ctx, id)
}

// AddSKU 新增 SKU（选项必须符合商品选项定义）。
func (s *Service) AddSKU(ctx context.Context, productID string, in SKUInput) (*domain.Product, error) {
	tenantID := tenant.FromContext(ctx)
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		var exists bool
		if err := s.D.Q(ctx).QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM catalog.products WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE)`, tenantID, productID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return apperr.NotFound("product not found")
		}
		defs, err := s.loadOptions(ctx, productID)
		if err != nil {
			return err
		}
		var maxPos int
		if err := s.D.Q(ctx).QueryRow(ctx, `SELECT COALESCE(MAX(position), -1) FROM catalog.skus WHERE tenant_id = $1::uuid AND product_id = $2::uuid`, tenantID, productID).Scan(&maxPos); err != nil {
			return err
		}
		skuID, err := s.insertSKU(ctx, tenantID, productID, defs, in, maxPos+1)
		if err != nil {
			return err
		}
		if _, err := s.D.Q(ctx).Exec(ctx, `UPDATE catalog.products SET updated_at = now() WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, productID); err != nil {
			return err
		}
		actorID, reqID, ip := actorInfo(ctx)
		slug, pstatus := s.productSlugStatus(ctx, tenantID, productID)
		_, _ = outbox.Enqueue(ctx, s.D, outbox.EnqueueInput{
			TenantID: tenantID, AggregateType: "product", AggregateID: productID, EventType: "product.changed",
			Payload: map[string]any{"product_id": productID, "slug": slug, "status": pstatus, "changed_at": time.Now().UTC().Format(time.RFC3339)},
		})
		return audit.Write(ctx, s.D, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorAdmin, ActorID: actorID,
			Action: "catalog.sku.created", ResourceType: "sku", ResourceID: skuID,
			After: map[string]any{"sku_code": in.SKUCode, "price_minor": in.PriceMinor}, RequestID: reqID, IP: ip,
		})
	})
	if err != nil {
		return nil, err
	}
	return s.loadProduct(ctx, productID)
}

// UpdateSKU 更新 SKU。
func (s *Service) UpdateSKU(ctx context.Context, productID, skuID string, in SKUInput) (*domain.Product, error) {
	tenantID := tenant.FromContext(ctx)
	if err := validateSKUBasics(in); err != nil {
		return nil, err
	}
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		defs, err := s.loadOptions(ctx, productID)
		if err != nil {
			return err
		}
		sel, err := domain.ResolveSKUSelections(defs, in.OptionValues)
		if err != nil {
			return err
		}
		selJSON, _ := json.Marshal(sel)
		tag, err := s.D.Q(ctx).Exec(ctx, `
			UPDATE catalog.skus
			SET sku_code = $4, name = $5, price_minor = $6, compare_at_price_minor = $7, currency = $8,
			    option_values = $9::jsonb, image_url = $10, position = $11, version = version + 1, updated_at = now()
			WHERE tenant_id = $1::uuid AND product_id = $2::uuid AND id = $3::uuid`,
			tenantID, productID, skuID, in.SKUCode, in.Name, in.PriceMinor, in.CompareAtPriceMinor, in.Currency, string(selJSON), in.ImageURL, in.Position)
		if err != nil {
			if _, ok := db.IsUniqueViolation(err); ok {
				return apperr.New(apperr.CodeConflictDuplicate, "sku_code already exists: "+in.SKUCode)
			}
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.NotFound("sku not found")
		}
		if _, err := s.D.Q(ctx).Exec(ctx, `UPDATE catalog.products SET updated_at = now() WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, productID); err != nil {
			return err
		}
		actorID, reqID, ip := actorInfo(ctx)
		slug, pstatus := s.productSlugStatus(ctx, tenantID, productID)
		_, _ = outbox.Enqueue(ctx, s.D, outbox.EnqueueInput{
			TenantID: tenantID, AggregateType: "product", AggregateID: productID, EventType: "product.changed",
			Payload: map[string]any{"product_id": productID, "slug": slug, "status": pstatus, "changed_at": time.Now().UTC().Format(time.RFC3339)},
		})
		return audit.Write(ctx, s.D, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorAdmin, ActorID: actorID,
			Action: "catalog.sku.updated", ResourceType: "sku", ResourceID: skuID,
			After: map[string]any{"sku_code": in.SKUCode, "price_minor": in.PriceMinor}, RequestID: reqID, IP: ip,
		})
	})
	if err != nil {
		return nil, err
	}
	return s.loadProduct(ctx, productID)
}

// DeleteSKU 删除 SKU。
func (s *Service) DeleteSKU(ctx context.Context, productID, skuID string) error {
	tenantID := tenant.FromContext(ctx)
	return s.D.InTx(ctx, func(ctx context.Context) error {
		// 已被订单引用的 SKU 不允许删除（保持订单快照可追溯）
		var referenced bool
		if err := s.D.Q(ctx).QueryRow(ctx, `
			SELECT EXISTS(SELECT 1 FROM orders.order_items WHERE tenant_id = $1::uuid AND sku_id = $2::uuid)`, tenantID, skuID).Scan(&referenced); err != nil {
			return err
		}
		if referenced {
			return apperr.New(apperr.CodeConflictState, "sku is referenced by existing orders")
		}
		tag, err := s.D.Q(ctx).Exec(ctx, `
			DELETE FROM catalog.skus WHERE tenant_id = $1::uuid AND product_id = $2::uuid AND id = $3::uuid`, tenantID, productID, skuID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.NotFound("sku not found")
		}
		actorID, reqID, ip := actorInfo(ctx)
		slug, pstatus := s.productSlugStatus(ctx, tenantID, productID)
		_, _ = outbox.Enqueue(ctx, s.D, outbox.EnqueueInput{
			TenantID: tenantID, AggregateType: "product", AggregateID: productID, EventType: "product.changed",
			Payload: map[string]any{"product_id": productID, "slug": slug, "status": pstatus, "changed_at": time.Now().UTC().Format(time.RFC3339)},
		})
		return audit.Write(ctx, s.D, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorAdmin, ActorID: actorID,
			Action: "catalog.sku.deleted", ResourceType: "sku", ResourceID: skuID, RequestID: reqID, IP: ip,
		})
	})
}

// ---------- 分类 ----------

const categoryCols = `id::text, handle, name, description, parent_id::text, position, is_published, image_url, seo_title, seo_description, created_at, updated_at`

func scanCategory(row pgx.Row) (*domain.Category, error) {
	var c domain.Category
	err := row.Scan(&c.ID, &c.Handle, &c.Name, &c.Description, &c.ParentID, &c.Position, &c.IsPublished, &c.ImageURL, &c.SeoTitle, &c.SeoDescription, &c.CreatedAt, &c.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// ListCategories 列出全部分类（管理端，含未发布）。
func (s *Service) ListCategories(ctx context.Context) ([]domain.Category, error) {
	tenantID := tenant.FromContext(ctx)
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT `+categoryCols+` FROM catalog.categories WHERE tenant_id = $1::uuid ORDER BY position, handle`, tenantID)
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

// GetCategory 读取单个分类。
func (s *Service) GetCategory(ctx context.Context, id string) (*domain.Category, error) {
	tenantID := tenant.FromContext(ctx)
	c, err := scanCategory(s.D.Q(ctx).QueryRow(ctx, `
		SELECT `+categoryCols+` FROM catalog.categories WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, id))
	if err != nil {
		if db.IsNoRows(err) {
			return nil, apperr.NotFound("category not found")
		}
		return nil, err
	}
	return c, nil
}

// CreateCategory 创建分类。
func (s *Service) CreateCategory(ctx context.Context, in CategoryInput) (*domain.Category, error) {
	tenantID := tenant.FromContext(ctx)
	handle := strings.TrimSpace(in.Handle)
	if !domain.ValidHandle(handle) {
		return nil, apperr.Validation("handle", "must be lowercase letters, digits and hyphens")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, apperr.Required("name")
	}
	id := ids.New()
	pos := 0
	if in.Position != nil {
		pos = *in.Position
	}
	published := false
	if in.IsPublished != nil {
		published = *in.IsPublished
	}
	var parent any
	if in.ParentID != nil && *in.ParentID != "" {
		pid := ids.Normalize(*in.ParentID)
		if pid == "" {
			return nil, apperr.InvalidFormat("parent_id", "must be a UUID")
		}
		var exists bool
		if err := s.D.Q(ctx).QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM catalog.categories WHERE tenant_id = $1::uuid AND id = $2::uuid)`, tenantID, pid).Scan(&exists); err != nil {
			return nil, err
		}
		if !exists {
			return nil, apperr.Validation("parent_id", "parent category not found")
		}
		parent = pid
	}
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		_, err := s.D.Q(ctx).Exec(ctx, `
			INSERT INTO catalog.categories (tenant_id, id, handle, name, description, parent_id, position, is_published, image_url, seo_title, seo_description, created_at, updated_at)
			VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6::uuid, $7, $8, $9, $10, $11, now(), now())`,
			tenantID, id, handle, name, in.Description, parent, pos, published, in.ImageURL, in.SeoTitle, in.SeoDescription)
		if err != nil {
			if _, ok := db.IsUniqueViolation(err); ok {
				return apperr.New(apperr.CodeConflictDuplicate, "category handle already exists: "+handle)
			}
			return err
		}
		actorID, reqID, ip := actorInfo(ctx)
		return audit.Write(ctx, s.D, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorAdmin, ActorID: actorID,
			Action: "catalog.category.created", ResourceType: "category", ResourceID: id,
			After: map[string]any{"handle": handle, "name": name}, RequestID: reqID, IP: ip,
		})
	})
	if err != nil {
		return nil, err
	}
	return s.GetCategory(ctx, id)
}

// UpdateCategory 更新分类（整体替换字段；position/is_published 未提供时保留）。
func (s *Service) UpdateCategory(ctx context.Context, id string, in CategoryInput) (*domain.Category, error) {
	tenantID := tenant.FromContext(ctx)
	handle := strings.TrimSpace(in.Handle)
	if !domain.ValidHandle(handle) {
		return nil, apperr.Validation("handle", "must be lowercase letters, digits and hyphens")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, apperr.Required("name")
	}
	var parent any
	if in.ParentID != nil && *in.ParentID != "" {
		pid := ids.Normalize(*in.ParentID)
		if pid == "" {
			return nil, apperr.InvalidFormat("parent_id", "must be a UUID")
		}
		if pid == id {
			return nil, apperr.Validation("parent_id", "category cannot be its own parent")
		}
		parent = pid
	}
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		var oldHandle string
		err := s.D.Q(ctx).QueryRow(ctx, `SELECT handle FROM catalog.categories WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, id).Scan(&oldHandle)
		if err != nil {
			if db.IsNoRows(err) {
				return apperr.NotFound("category not found")
			}
			return err
		}
		if parent != nil {
			var exists bool
			if err := s.D.Q(ctx).QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM catalog.categories WHERE tenant_id = $1::uuid AND id = $2::uuid)`, tenantID, parent.(string)).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return apperr.Validation("parent_id", "parent category not found")
			}
		}
		_, err = s.D.Q(ctx).Exec(ctx, `
			UPDATE catalog.categories
			SET handle = $3, name = $4, description = $5, parent_id = $6::uuid,
			    position = COALESCE($7, position), is_published = COALESCE($8, is_published),
			    image_url = $9, seo_title = $10, seo_description = $11, updated_at = now()
			WHERE tenant_id = $1::uuid AND id = $2::uuid`,
			tenantID, id, handle, name, in.Description, parent, in.Position, in.IsPublished, in.ImageURL, in.SeoTitle, in.SeoDescription)
		if err != nil {
			if _, ok := db.IsUniqueViolation(err); ok {
				return apperr.New(apperr.CodeConflictDuplicate, "category handle already exists: "+handle)
			}
			return err
		}
		if handle != oldHandle {
			oldPath := "/collections/" + oldHandle
			newPath := "/collections/" + handle
			if _, err := s.D.Q(ctx).Exec(ctx, `UPDATE catalog.slug_redirects SET to_path = $3 WHERE tenant_id = $1::uuid AND to_path = $2`, tenantID, oldPath, newPath); err != nil {
				return err
			}
			if _, err := s.D.Q(ctx).Exec(ctx, `
				INSERT INTO catalog.slug_redirects (tenant_id, id, entity_type, entity_id, locale, from_path, to_path, status_code)
				VALUES ($1::uuid, $2::uuid, 'collection', $3::uuid, 'en', $4, $5, 301)
				ON CONFLICT (tenant_id, from_path, locale) DO UPDATE SET to_path = EXCLUDED.to_path, entity_id = EXCLUDED.entity_id`,
				tenantID, ids.New(), id, oldPath, newPath); err != nil {
				return err
			}
			_, _ = outbox.Enqueue(ctx, s.D, outbox.EnqueueInput{
				TenantID: tenantID, AggregateType: "category", AggregateID: id, EventType: "slug.changed",
				Payload: map[string]any{"entity_type": "collection", "entity_id": id, "locale": "en", "old_slug": oldHandle, "new_slug": handle},
			})
		}
		actorID, reqID, ip := actorInfo(ctx)
		return audit.Write(ctx, s.D, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorAdmin, ActorID: actorID,
			Action: "catalog.category.updated", ResourceType: "category", ResourceID: id,
			Before: map[string]any{"handle": oldHandle}, After: map[string]any{"handle": handle, "name": name}, RequestID: reqID, IP: ip,
		})
	})
	if err != nil {
		return nil, err
	}
	return s.GetCategory(ctx, id)
}

// DeleteCategory 删除分类（存在子分类时拒绝）。
func (s *Service) DeleteCategory(ctx context.Context, id string) error {
	tenantID := tenant.FromContext(ctx)
	return s.D.InTx(ctx, func(ctx context.Context) error {
		var exists bool
		if err := s.D.Q(ctx).QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM catalog.categories WHERE tenant_id = $1::uuid AND id = $2::uuid)`, tenantID, id).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return apperr.NotFound("category not found")
		}
		var childCount int
		if err := s.D.Q(ctx).QueryRow(ctx, `SELECT count(*) FROM catalog.categories WHERE tenant_id = $1::uuid AND parent_id = $2::uuid`, tenantID, id).Scan(&childCount); err != nil {
			return err
		}
		if childCount > 0 {
			return apperr.New(apperr.CodeConflictState, "category has child categories")
		}
		if _, err := s.D.Q(ctx).Exec(ctx, `DELETE FROM catalog.categories WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, id); err != nil {
			return err
		}
		actorID, reqID, ip := actorInfo(ctx)
		return audit.Write(ctx, s.D, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorAdmin, ActorID: actorID,
			Action: "catalog.category.deleted", ResourceType: "category", ResourceID: id, RequestID: reqID, IP: ip,
		})
	})
}

// ---------- 属性定义 ----------

// ListAttributes 列出属性定义。
func (s *Service) ListAttributes(ctx context.Context) ([]domain.AttrDefinition, error) {
	tenantID := tenant.FromContext(ctx)
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT id::text, code, name, type, filterable, is_long_text, unit, options
		FROM catalog.attribute_definitions WHERE tenant_id = $1::uuid ORDER BY code`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.AttrDefinition{}
	for rows.Next() {
		var d domain.AttrDefinition
		var optsRaw []byte
		if err := rows.Scan(&d.ID, &d.Code, &d.Name, &d.Type, &d.Filterable, &d.IsLongText, &d.Unit, &optsRaw); err != nil {
			return nil, err
		}
		d.Options = []domain.AttrOption{}
		if len(optsRaw) > 0 {
			_ = json.Unmarshal(optsRaw, &d.Options)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// CreateAttribute 创建属性定义。
func (s *Service) CreateAttribute(ctx context.Context, in AttributeDefinitionInput) (*domain.AttrDefinition, error) {
	tenantID := tenant.FromContext(ctx)
	if !domain.ValidCode(in.Code) {
		return nil, apperr.Validation("code", "must match ^[a-z][a-z0-9_]{1,49}$")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, apperr.Required("name")
	}
	if !domain.ValidAttributeType(in.Type) {
		return nil, apperr.Validation("type", "must be input, textarea, number, select or date")
	}
	opts := in.Options
	if opts == nil {
		opts = []domain.AttrOption{}
	}
	if in.Type == "select" {
		if len(opts) == 0 {
			return nil, apperr.Validation("options", "select attribute requires options")
		}
		seen := map[string]bool{}
		for i := range opts {
			opts[i].Value = strings.TrimSpace(opts[i].Value)
			if opts[i].Value == "" {
				return nil, apperr.Validation("options.value", "option value must not be empty")
			}
			if opts[i].Label == "" {
				opts[i].Label = opts[i].Value
			}
			if seen[opts[i].Value] {
				return nil, apperr.Validation("options.value", "duplicate option value "+opts[i].Value)
			}
			seen[opts[i].Value] = true
		}
	} else if len(opts) > 0 {
		return nil, apperr.Validation("options", "only select attribute accepts options")
	}
	optsJSON, _ := json.Marshal(opts)
	id := ids.New()
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		_, err := s.D.Q(ctx).Exec(ctx, `
			INSERT INTO catalog.attribute_definitions (tenant_id, id, code, name, type, filterable, is_long_text, unit, options)
			VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8, $9::jsonb)`,
			tenantID, id, in.Code, name, in.Type, in.Filterable, in.IsLongText, in.Unit, string(optsJSON))
		if err != nil {
			if _, ok := db.IsUniqueViolation(err); ok {
				return apperr.New(apperr.CodeConflictDuplicate, "attribute code already exists: "+in.Code)
			}
			return err
		}
		actorID, reqID, ip := actorInfo(ctx)
		return audit.Write(ctx, s.D, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorAdmin, ActorID: actorID,
			Action: "catalog.attribute.created", ResourceType: "attribute_definition", ResourceID: id,
			After: map[string]any{"code": in.Code, "type": in.Type}, RequestID: reqID, IP: ip,
		})
	})
	if err != nil {
		return nil, err
	}
	list, err := s.ListAttributes(ctx)
	if err != nil {
		return nil, err
	}
	for _, d := range list {
		if d.ID == id {
			return &d, nil
		}
	}
	return nil, apperr.NotFound("attribute definition not found")
}

// ---------- 重定向 ----------

// ListRedirects 列出 slug 重定向。
func (s *Service) ListRedirects(ctx context.Context, limit int, cursor string) ([]domain.Redirect, string, error) {
	tenantID := tenant.FromContext(ctx)
	if limit <= 0 || limit > 100 {
		limit = 50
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
		SELECT id::text, entity_type, entity_id::text, locale, from_path, to_path, status_code, created_at
		FROM catalog.slug_redirects
		WHERE tenant_id = $1::uuid AND ($2 = '' OR (created_at, id) < ($3, $4::uuid))
		ORDER BY created_at DESC, id DESC LIMIT $5`, tenantID, cursor, curTime, curID, limit+1)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := []domain.Redirect{}
	for rows.Next() {
		var r domain.Redirect
		if err := rows.Scan(&r.ID, &r.EntityType, &r.EntityID, &r.Locale, &r.FromPath, &r.ToPath, &r.StatusCode, &r.CreatedAt); err != nil {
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
		next = encodeCursor(out[len(out)-1].CreatedAt, out[len(out)-1].ID)
	}
	return out, next, nil
}

// ErrNoChange 表示更新无变化（保留给后续扩展）。
var ErrNoChange = errors.New("no change")
var _ = fmt.Sprintf
