// Command migrate 执行嵌入式 goose 迁移（空库初始化 / 升级）。
package main

import (
	"context"
	"fmt"
	"os"

	"niceshoply/api/internal/platform/config"
	"niceshoply/api/internal/platform/db"
)

func main() {
	cfg := config.Load()
	if err := db.Migrate(context.Background(), cfg.DatabaseURL); err != nil {
		fmt.Fprintln(os.Stderr, "migrate failed:", err)
		os.Exit(1)
	}
	fmt.Println("migrations applied")
}
