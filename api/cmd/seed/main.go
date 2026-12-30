// Command seed 写入本地/开发基线数据（幂等）：
// 管理员 admin@example.test / test-only-password-123（super_admin 角色）、OIDC 客户端 storefront-web、
// 示例分类/属性/多语言多 SKU 商品（含自由文本选项与初始库存）、示例页面与博客。逻辑见 internal/seed。
package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"niceshoply/api/internal/platform/config"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/tenant"
	"niceshoply/api/internal/seed"
)

func envOr(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func main() {
	cfg := config.Load()
	ctx := tenant.WithTenant(context.Background(), cfg.DefaultTenantID)
	d, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		fmt.Fprintln(os.Stderr, "database_unavailable:", err)
		os.Exit(1)
	}
	defer d.Close()
	if err := seed.Run(ctx, d, cfg); err != nil {
		fmt.Fprintln(os.Stderr, "seed failed:", err)
		os.Exit(1)
	}
	fmt.Println("seed completed: admin=" + envOr("SEED_ADMIN_EMAIL", "admin@example.test") + " oidc_client=storefront-web")
}
