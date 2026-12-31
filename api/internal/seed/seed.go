// Package seed 写入本地/开发/测试基线数据（幂等），供 cmd/seed 与集成测试共用。
package seed

import (
	"context"
	"os"
	"strings"
	"time"

	catalogapp "niceshoply/api/internal/catalog/app"
	inventoryapp "niceshoply/api/internal/inventory/app"
	"niceshoply/api/internal/platform/config"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/flags"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/secure"
)

func envOr(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

// splitCSV 拆分逗号分隔的环境变量值（去空白与空项）。
func splitCSV(v string) []string {
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Run 幂等写入基线数据（管理员、OIDC 客户端、示例商品/分类/属性、页面与博客）。
func Run(ctx context.Context, d *db.DB, cfg config.Config) error {
	tid := cfg.DefaultTenantID
	q := d.Q(ctx)

	// 1. super_admin 角色 + 管理员
	roleID := ids.New()
	if err := q.QueryRow(ctx, `SELECT id::text FROM identity.roles WHERE tenant_id = $1::uuid AND name = 'super_admin'`, tid).Scan(&roleID); err != nil {
		if !db.IsNoRows(err) {
			return err
		}
		if _, err := q.Exec(ctx, `
			INSERT INTO identity.roles (tenant_id, id, name, description, permissions, is_system)
			VALUES ($1::uuid, $2::uuid, 'super_admin', '超级管理员（全部权限）', ARRAY['*'], TRUE)`, tid, roleID); err != nil {
			return err
		}
	}
	adminEmail := strings.ToLower(envOr("SEED_ADMIN_EMAIL", "admin@example.test"))
	adminPassword := envOr("SEED_ADMIN_PASSWORD", "test-only-password-123")
	adminID := ""
	err := q.QueryRow(ctx, `SELECT id::text FROM identity.admin_users WHERE tenant_id = $1::uuid AND email = $2`, tid, adminEmail).Scan(&adminID)
	if db.IsNoRows(err) {
		adminID = ids.New()
		hash, err := secure.HashPassword(adminPassword)
		if err != nil {
			return err
		}
		if _, err := q.Exec(ctx, `
			INSERT INTO identity.admin_users (tenant_id, id, email, password_hash, name, is_active)
			VALUES ($1::uuid, $2::uuid, $3, $4, 'Store Admin', TRUE)`, tid, adminID, adminEmail, hash); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if _, err := q.Exec(ctx, `
		INSERT INTO identity.admin_user_roles (tenant_id, admin_user_id, role_id) VALUES ($1::uuid, $2::uuid, $3::uuid)
		ON CONFLICT (tenant_id, admin_user_id, role_id) DO NOTHING`, tid, adminID, roleID); err != nil {
		return err
	}

	// 2. OIDC 公开客户端（storefront 使用授权码 + PKCE）；回调地址可由 SEED_OIDC_REDIRECT_URIS 配置（逗号分隔），
	//    每次 seed 与配置同步，便于自托管用户更改域名/IP 后重新 up 生效。
	redirectURIs := splitCSV(envOr("SEED_OIDC_REDIRECT_URIS", "http://localhost:3000/auth/callback,http://127.0.0.1:3000/auth/callback"))
	if _, err := q.Exec(ctx, `
		INSERT INTO identity.oauth_clients (tenant_id, id, client_id, name, redirect_uris, scopes, is_public)
		VALUES ($1::uuid, $2::uuid, 'storefront-web', 'NiceShoply Storefront Web',
		        $3::text[],
		        ARRAY['openid', 'profile', 'email', 'offline_access'], TRUE)
		ON CONFLICT (tenant_id, client_id) DO UPDATE SET redirect_uris = EXCLUDED.redirect_uris`, tid, ids.New(), redirectURIs); err != nil {
		return err
	}

	// 3. 示例分类/属性/商品
	inv := inventoryapp.New(d)
	cat := catalogapp.New(d, inv, inv, flags.NewService(d))
	cats, err := cat.ListCategories(ctx)
	if err != nil {
		return err
	}
	var apparelID string
	for _, c := range cats {
		if c.Handle == "apparel" {
			apparelID = c.ID
		}
	}
	if apparelID == "" {
		pubTrue := true
		pos := 1
		c, err := cat.CreateCategory(ctx, catalogapp.CategoryInput{
			Handle: "apparel", Name: "Apparel", Description: strPtr("Everyday essentials"),
			Position: &pos, IsPublished: &pubTrue,
		})
		if err != nil {
			return err
		}
		apparelID = c.ID
	}

	defs, err := cat.ListAttributes(ctx)
	if err != nil {
		return err
	}
	hasAttr := func(code string) string {
		for _, x := range defs {
			if x.Code == code {
				return x.ID
			}
		}
		return ""
	}
	materialID := hasAttr("material")
	if materialID == "" {
		f := true
		dd, err := cat.CreateAttribute(ctx, catalogapp.AttributeDefinitionInput{
			Code: "material", Name: "Material", Type: "select", Filterable: f,
			Options: []catalogapp.AttrOption{{Value: "cotton", Label: "Cotton"}, {Value: "wool", Label: "Wool"}},
		})
		if err != nil {
			return err
		}
		materialID = dd.ID
	}
	careID := hasAttr("care")
	if careID == "" {
		lt := true
		dd, err := cat.CreateAttribute(ctx, catalogapp.AttributeDefinitionInput{Code: "care", Name: "Care Instructions", Type: "textarea", IsLongText: lt})
		if err != nil {
			return err
		}
		careID = dd.ID
	}

	var exists bool
	if err := q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM catalog.products WHERE tenant_id = $1::uuid AND handle = 'classic-tee')`, tid).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		onHand := func(n int64) *int64 { return &n }
		compare := int64(2499)
		prod, err := cat.CreateProduct(ctx, catalogapp.CreateProductInput{
			Handle: "classic-tee", Brand: strPtr("NiceShoply"),
			Translations: []catalogapp.TranslationInput{
				{Locale: "en", Name: "Classic Cotton Tee", Description: "Soft, breathable 100% cotton tee with a relaxed fit. Add optional embroidery for a personal touch.", SeoTitle: strPtr("Classic Cotton Tee"), SeoDescription: strPtr("Soft breathable cotton tee")},
				{Locale: "zh-CN", Name: "经典纯棉 T 恤", Description: "柔软透气的 100% 纯棉 T 恤，版型宽松，可选刺绣文字。", SeoTitle: strPtr("经典纯棉 T 恤"), SeoDescription: strPtr("柔软透气的纯棉 T 恤")},
			},
			Images: []catalogapp.ImageInput{{URL: "/images/classic-tee.svg"}},
			Options: []catalogapp.OptionInput{
				{Name: "Color", Type: "select", Position: 1, Values: []catalogapp.OptionValueInput{{Value: "Black", Position: 1}, {Value: "White", Position: 2}}},
				{Name: "Size", Type: "select", Position: 2, Values: []catalogapp.OptionValueInput{{Value: "M", Position: 1}, {Value: "L", Position: 2}}},
				{Name: "Embroidery", Type: "input", Position: 3},
			},
			Attributes: []catalogapp.AttrValueInput{
				{DefinitionID: materialID, Value: "cotton", Position: 1},
				{DefinitionID: careID, Value: "Machine wash cold, tumble dry low.", Position: 2},
			},
			CategoryIDs: []string{apparelID},
			SKUs: []catalogapp.SKUInput{
				{SKUCode: "TEE-BLK-M", PriceMinor: 1999, CompareAtPriceMinor: &compare, Currency: "USD", InitialOnHand: onHand(20),
					OptionValues: []catalogapp.OptionSelectionInput{{OptionName: "Color", Value: "Black"}, {OptionName: "Size", Value: "M"}}},
				{SKUCode: "TEE-BLK-L", PriceMinor: 1999, Currency: "USD", InitialOnHand: onHand(15),
					OptionValues: []catalogapp.OptionSelectionInput{{OptionName: "Color", Value: "Black"}, {OptionName: "Size", Value: "L"}}},
				{SKUCode: "TEE-WHT-M", PriceMinor: 2199, Currency: "USD", InitialOnHand: onHand(10),
					OptionValues: []catalogapp.OptionSelectionInput{{OptionName: "Color", Value: "White"}, {OptionName: "Size", Value: "M"}}},
			},
		})
		if err != nil {
			return err
		}
		if _, err := cat.PublishProduct(ctx, prod.ID); err != nil {
			return err
		}
	}

	// 4. 示例页面与博客
	now := time.Now().UTC()
	if _, err := q.Exec(ctx, `
		INSERT INTO content.pages (tenant_id, id, slug, locale, title, body_html, status, published_at)
		VALUES ($1::uuid, $2::uuid, 'about', 'en', 'About NiceShoply', '<h1>About NiceShoply</h1><p>Welcome to our demo store. Built on the NiceShoply Next modular commerce core.</p>', 'published', $3)
		ON CONFLICT (tenant_id, slug, locale) DO NOTHING`, tid, ids.New(), now); err != nil {
		return err
	}
	if _, err := q.Exec(ctx, `
		INSERT INTO content.pages (tenant_id, id, slug, locale, title, body_html, status, published_at)
		VALUES ($1::uuid, $2::uuid, 'about', 'zh-CN', '关于 NiceShoply', '<h1>关于 NiceShoply</h1><p>欢迎来到演示商店，基于 NiceShoply Next 模块化电商内核构建。</p>', 'published', $3)
		ON CONFLICT (tenant_id, slug, locale) DO NOTHING`, tid, ids.New(), now); err != nil {
		return err
	}
	if _, err := q.Exec(ctx, `
		INSERT INTO content.blog_posts (tenant_id, id, slug, locale, title, excerpt, body_html, author, tags, status, published_at)
		VALUES ($1::uuid, $2::uuid, 'hello-niceshoply', 'en', 'Hello NiceShoply', 'Introducing our new storefront.', '<p>This is the first post on our new storefront. Stay tuned for product updates.</p>', 'NiceShoply Team', ARRAY['announcements'], 'published', $3)
		ON CONFLICT (tenant_id, slug, locale) DO NOTHING`, tid, ids.New(), now); err != nil && !isUnique(err) {
		return err
	}
	return nil
}

func strPtr(s string) *string { return &s }

func isUnique(err error) bool {
	_, ok := db.IsUniqueViolation(err)
	return ok
}
