// Package http 是管理后台 MCP 网关的装配适配器：实现位于 api/internal/mcp（handler.go、tools.go、args.go、schema.go、convert.go）。
//
// 架构规则 NO-010 只允许组合根（api/internal/server）导入其他模块的 app/http 子包，因此这里以 http 子包
// 暴露可被 server 导入的入口（类型别名 + 构造函数），不承载任何业务逻辑。
package http

import (
	"log/slog"

	mcp "niceshoply/api/internal/mcp"
	"niceshoply/api/internal/platform/db"
)

// Handler 为管理后台 MCP 端点处理器（实现见 api/internal/mcp）。
type Handler = mcp.Handler

// New 创建管理后台 MCP 处理器（12 个工具：6 只读 + 6 写）。
func New(orders mcp.OrderService, payment mcp.PaymentService, catalog mcp.CatalogService, inventory mcp.InventoryService, d *db.DB, logger *slog.Logger) *Handler {
	return mcp.New(orders, payment, catalog, inventory, d, logger)
}
