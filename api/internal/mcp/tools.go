package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"math"
	"net/http"
	"regexp"
	"strings"
	"time"

	adm "niceshoply/api/internal/gen/contracts/adminapi"
	inventoryapp "niceshoply/api/internal/inventory/app"
	ordersapp "niceshoply/api/internal/orders/app"
	paymentapp "niceshoply/api/internal/payment/app"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/authctx"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/httpx"
	"niceshoply/api/internal/platform/idem"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
)

// 工具名（契约 niceshoply-admin-mcp-v1.yaml tools[].name）。
const (
	ToolListOrders       = "list_orders"
	ToolGetOrder         = "get_order"
	ToolListInventory    = "list_inventory"
	ToolListProducts     = "list_products"
	ToolGetProduct       = "get_product"
	ToolListAuditLogs    = "list_audit_logs"
	ToolAdjustInventory  = "adjust_inventory"
	ToolPublishProduct   = "publish_product"
	ToolUnpublishProduct = "unpublish_product"
	ToolCancelOrder      = "cancel_order"
	ToolShipOrder        = "ship_order"
	ToolRefundOrder      = "refund_order"
)

// 权限点（与 identity RBAC 及既有管理端 HTTP 路由一致）。
const (
	PermOrderRead      = "order:read"
	PermOrderWrite     = "order:write"
	PermOrderRefund    = "order:refund"
	PermInventoryWrite = "inventory:write"
	PermCatalogWrite   = "catalog:product.write"
	PermAuditRead      = "audit:read"
)

// 写工具幂等 scope（与既有 REST 写接口的 scope 区分：MCP 工具独立命名空间）与指纹前缀。
const (
	scopeAdjustInventory  = "mcp.admin.adjust_inventory"
	scopePublishProduct   = "mcp.admin.publish_product"
	scopeUnpublishProduct = "mcp.admin.unpublish_product"
	scopeCancelOrder      = "mcp.admin.cancel_order"
	scopeShipOrder        = "mcp.admin.ship_order"
	scopeRefundOrder      = "mcp.admin.refund_order"
)

// currencyRE 为契约 refund_order.currency 的 pattern（ISO 4217 三位大写币种）。
var currencyRE = regexp.MustCompile(`^[A-Z]{3}$`)

// adminTools 返回管理后台 MCP 端点的 12 个工具定义（顺序与契约一致：6 只读 + 6 写）。
func adminTools() []*toolDef {
	return []*toolDef{
		// ---------- 只读 ----------
		{
			Tool: Tool{
				Name:        ToolListOrders,
				Title:       "查询订单列表",
				Description: "按状态/关键词分页查询订单（只读），返回 AdminOrderList JSON 文本。",
				Annotations: readOnlyAnnotations("查询订单列表"),
				InputSchema: objectSchema(map[string]any{
					"status": map[string]any{"type": "string", "enum": []string{"pending_payment", "paid", "processing", "fulfilled", "completed", "cancelled"}},
					"query":  propString(200),
					"limit":  propLimit(),
					"cursor": propCursor(),
				}),
			},
			permission: PermOrderRead,
			call:       callListOrders,
		},
		{
			Tool: Tool{
				Name:        ToolGetOrder,
				Title:       "获取订单详情",
				Description: "按订单 ID 获取订单详情（只读）。",
				Annotations: readOnlyAnnotations("获取订单详情"),
				InputSchema: objectSchema(map[string]any{
					"order_id": propUUID(),
				}, "order_id"),
			},
			permission: PermOrderRead,
			call:       callGetOrder,
		},
		{
			Tool: Tool{
				Name:        ToolListInventory,
				Title:       "查询库存列表",
				Description: "分页查询 SKU 库存（只读）。",
				Annotations: readOnlyAnnotations("查询库存列表"),
				InputSchema: objectSchema(map[string]any{
					"limit":  propLimit(),
					"cursor": propCursor(),
				}),
			},
			permission: PermInventoryWrite,
			call:       callListInventory,
		},
		{
			Tool: Tool{
				Name:        ToolListProducts,
				Title:       "查询商品列表",
				Description: "按状态/关键词分页查询商品（只读），含草稿与已下架商品。",
				Annotations: readOnlyAnnotations("查询商品列表"),
				InputSchema: objectSchema(map[string]any{
					"status": map[string]any{"type": "string", "enum": []string{"draft", "published", "unpublished"}},
					"query":  propString(200),
					"limit":  propLimit(),
					"cursor": propCursor(),
				}),
			},
			permission: PermCatalogWrite,
			call:       callListProducts,
		},
		{
			Tool: Tool{
				Name:        ToolGetProduct,
				Title:       "获取商品详情",
				Description: "按商品 ID 获取商品详情（只读）。",
				Annotations: readOnlyAnnotations("获取商品详情"),
				InputSchema: objectSchema(map[string]any{
					"product_id": propUUID(),
				}, "product_id"),
			},
			permission: PermCatalogWrite,
			call:       callGetProduct,
		},
		{
			Tool: Tool{
				Name:        ToolListAuditLogs,
				Title:       "查询审计日志",
				Description: "按资源类型/动作分页查询后台审计日志（只读）。",
				Annotations: readOnlyAnnotations("查询审计日志"),
				InputSchema: objectSchema(map[string]any{
					"resource_type": propString(100),
					"action":        propString(100),
					"limit":         propLimit(),
					"cursor":        propCursor(),
				}),
			},
			permission: PermAuditRead,
			call:       callListAuditLogs,
		},
		// ---------- 写（confirm=true） ----------
		{
			Tool: Tool{
				Name:        ToolAdjustInventory,
				Title:       "调整库存",
				Description: "调整指定 SKU 的现有库存（写操作，需 confirm=true）；写入既有审计日志。",
				Annotations: writeAnnotations("调整库存", true),
				InputSchema: objectSchema(map[string]any{
					"sku_id":          propUUID(),
					"delta_on_hand":   map[string]any{"type": "integer", "description": "现有库存增减量（非 0，可为负）"},
					"reason":          propReason(),
					"confirm":         propConfirm(),
					"idempotency_key": propIdempotencyKey(),
				}, "sku_id", "delta_on_hand", "reason", "confirm"),
			},
			permission: PermInventoryWrite,
			write:      true,
			call:       callAdjustInventory,
		},
		{
			Tool: Tool{
				Name:        ToolPublishProduct,
				Title:       "上架商品",
				Description: "将商品发布上架（写操作，需 confirm=true）；写入既有审计日志。",
				Annotations: writeAnnotations("上架商品", false),
				InputSchema: objectSchema(map[string]any{
					"product_id": propUUID(),
					"confirm":    propConfirm(),
				}, "product_id", "confirm"),
			},
			permission: PermCatalogWrite,
			write:      true,
			call:       callPublishProduct,
		},
		{
			Tool: Tool{
				Name:        ToolUnpublishProduct,
				Title:       "下架商品",
				Description: "将商品下架（写操作，需 confirm=true）；写入既有审计日志。",
				Annotations: writeAnnotations("下架商品", true),
				InputSchema: objectSchema(map[string]any{
					"product_id": propUUID(),
					"confirm":    propConfirm(),
				}, "product_id", "confirm"),
			},
			permission: PermCatalogWrite,
			write:      true,
			call:       callUnpublishProduct,
		},
		{
			Tool: Tool{
				Name:        ToolCancelOrder,
				Title:       "取消订单",
				Description: "取消指定订单（写操作，需 confirm=true）；写入既有审计日志。",
				Annotations: writeAnnotations("取消订单", true),
				InputSchema: objectSchema(map[string]any{
					"order_id": propUUID(),
					"reason":   propReason(),
					"confirm":  propConfirm(),
				}, "order_id", "reason", "confirm"),
			},
			permission: PermOrderWrite,
			write:      true,
			call:       callCancelOrder,
		},
		{
			Tool: Tool{
				Name:        ToolShipOrder,
				Title:       "订单发货",
				Description: "为订单创建发货单（写操作，需 confirm=true）；省略 order_item_ids 表示整单发货。",
				Annotations: writeAnnotations("订单发货", false),
				InputSchema: objectSchema(map[string]any{
					"order_id":        propUUID(),
					"carrier":         map[string]any{"type": "string", "minLength": 1, "maxLength": 100},
					"tracking_number": map[string]any{"type": "string", "minLength": 1, "maxLength": 200},
					"order_item_ids": map[string]any{
						"type":  "array",
						"items": map[string]any{"type": "string", "format": "uuid"},
					},
					"confirm": propConfirm(),
				}, "order_id", "carrier", "tracking_number", "confirm"),
			},
			permission: PermOrderWrite,
			write:      true,
			call:       callShipOrder,
		},
		{
			Tool: Tool{
				Name:        ToolRefundOrder,
				Title:       "订单退款",
				Description: "为订单创建退款（写操作，需 confirm=true）；金额为最小单位整数 + ISO 4217 币种。",
				Annotations: writeAnnotations("订单退款", true),
				InputSchema: objectSchema(map[string]any{
					"order_id":        propUUID(),
					"amount_minor":    map[string]any{"type": "integer", "minimum": 1},
					"currency":        map[string]any{"type": "string", "pattern": "^[A-Z]{3}$"},
					"reason":          propReason(),
					"restock":         map[string]any{"type": "boolean", "default": false},
					"confirm":         propConfirm(),
					"idempotency_key": propIdempotencyKey(),
				}, "order_id", "amount_minor", "currency", "reason", "confirm"),
			},
			permission: PermOrderRefund,
			write:      true,
			call:       callRefundOrder,
		},
	}
}

// optionalString 将可选 *string 转为空串（用于枚举/过滤参数缺省）。
func optionalString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// ---------- 只读工具实现 ----------

// callListOrders 实现 list_orders（只读，order:read）：复用 orders.Service.ListAdmin。
func callListOrders(h *Handler, ctx context.Context, _ authctx.Principal, obj *argObject) (json.RawMessage, error) {
	status, err := obj.enum("status", false, "pending_payment", "paid", "processing", "fulfilled", "completed", "cancelled")
	if err != nil {
		return nil, err
	}
	query, err := obj.str("query", false, -1, 200)
	if err != nil {
		return nil, err
	}
	limit, err := readLimit(obj)
	if err != nil {
		return nil, err
	}
	cursor, err := readCursor(obj)
	if err != nil {
		return nil, err
	}
	orders, next, err := h.orders.ListAdmin(ctx, optionalString(status), optionalString(query), limit, cursor)
	if err != nil {
		return nil, err
	}
	items := make([]adm.AdminOrder, 0, len(orders))
	for i := range orders {
		items = append(items, adminOrder(&orders[i]))
	}
	return marshalResult(adm.AdminOrderList{Items: items, NextCursor: next})
}

// callGetOrder 实现 get_order（只读，order:read）：复用 orders.Service.GetAdminOrder。
func callGetOrder(h *Handler, ctx context.Context, _ authctx.Principal, obj *argObject) (json.RawMessage, error) {
	id, err := obj.uuid("order_id", true)
	if err != nil {
		return nil, err
	}
	o, err := h.orders.GetAdminOrder(ctx, id)
	if err != nil {
		return nil, err
	}
	return marshalResult(adminOrder(o))
}

// callListInventory 实现 list_inventory（只读，inventory:write）：复用 inventory.Service.List。
func callListInventory(h *Handler, ctx context.Context, _ authctx.Principal, obj *argObject) (json.RawMessage, error) {
	limit, err := readLimit(obj)
	if err != nil {
		return nil, err
	}
	cursor, err := readCursor(obj)
	if err != nil {
		return nil, err
	}
	rows, next, err := h.inventory.List(ctx, limit, cursor)
	if err != nil {
		return nil, err
	}
	items := make([]adm.InventoryLevel, 0, len(rows))
	for _, r := range rows {
		items = append(items, admInventoryLevel(r))
	}
	return marshalResult(adm.InventoryList{Items: items, NextCursor: next})
}

// callListProducts 实现 list_products（只读，catalog:product.write）：复用 catalog.Service.ListProductsAdmin。
func callListProducts(h *Handler, ctx context.Context, _ authctx.Principal, obj *argObject) (json.RawMessage, error) {
	status, err := obj.enum("status", false, "draft", "published", "unpublished")
	if err != nil {
		return nil, err
	}
	query, err := obj.str("query", false, -1, 200)
	if err != nil {
		return nil, err
	}
	limit, err := readLimit(obj)
	if err != nil {
		return nil, err
	}
	cursor, err := readCursor(obj)
	if err != nil {
		return nil, err
	}
	products, next, err := h.catalog.ListProductsAdmin(ctx, optionalString(status), optionalString(query), limit, cursor)
	if err != nil {
		return nil, err
	}
	items := make([]adm.AdminProduct, 0, len(products))
	for i := range products {
		avail, err := h.catalog.SKUAvailability(ctx, products[i].SKUs)
		if err != nil {
			return nil, err
		}
		items = append(items, admProduct(products[i], avail))
	}
	return marshalResult(adm.AdminProductList{Items: items, NextCursor: next})
}

// callGetProduct 实现 get_product（只读，catalog:product.write）：复用 catalog.Service.GetProductAdmin。
func callGetProduct(h *Handler, ctx context.Context, _ authctx.Principal, obj *argObject) (json.RawMessage, error) {
	id, err := obj.uuid("product_id", true)
	if err != nil {
		return nil, err
	}
	p, err := h.catalog.GetProductAdmin(ctx, id)
	if err != nil {
		return nil, err
	}
	avail, err := h.catalog.SKUAvailability(ctx, p.SKUs)
	if err != nil {
		return nil, err
	}
	return marshalResult(admProduct(*p, avail))
}

// auditLogQuery 为 list_audit_logs 的查询条件（与既有管理端 GET /api/admin/v1/audit-logs 一致）。
type auditLogQuery struct {
	resourceType string
	action       string
	limit        int
	cursor       string
}

// callListAuditLogs 实现 list_audit_logs（只读，audit:read）：查询 platform.audit_logs（(created_at,id) 倒序游标）。
func callListAuditLogs(h *Handler, ctx context.Context, _ authctx.Principal, obj *argObject) (json.RawMessage, error) {
	resourceType, err := obj.str("resource_type", false, -1, 100)
	if err != nil {
		return nil, err
	}
	action, err := obj.str("action", false, -1, 100)
	if err != nil {
		return nil, err
	}
	limit, err := readLimit(obj)
	if err != nil {
		return nil, err
	}
	cursor, err := readCursor(obj)
	if err != nil {
		return nil, err
	}
	res, err := h.listAudit(ctx, h.db, auditLogQuery{
		resourceType: optionalString(resourceType), action: optionalString(action), limit: limit, cursor: cursor,
	})
	if err != nil {
		return nil, err
	}
	return marshalResult(res)
}

// queryAuditLogs 为 list_audit_logs 的默认实现：只读查询 platform.audit_logs（逻辑与 platform/httpapi.listAuditLogs 一致，
// 均带 tenant_id 条件；MCP limit 为 1..50，缺省 20）。
func queryAuditLogs(ctx context.Context, d *db.DB, q auditLogQuery) (*adm.AuditLogList, error) {
	tenantID := tenant.FromContext(ctx)
	limit := q.limit
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	var curTime time.Time
	curID := ids.NilUUID
	if q.cursor != "" {
		b, err := base64.RawURLEncoding.DecodeString(q.cursor)
		if err != nil {
			return nil, apperr.InvalidFormat("cursor", "invalid cursor")
		}
		parts := strings.SplitN(string(b), "|", 2)
		if len(parts) != 2 || !ids.Valid(parts[1]) {
			return nil, apperr.InvalidFormat("cursor", "invalid cursor")
		}
		t, err := time.Parse(time.RFC3339Nano, parts[0])
		if err != nil {
			return nil, apperr.InvalidFormat("cursor", "invalid cursor")
		}
		curTime, curID = t, parts[1]
	}
	rows, err := d.Q(ctx).Query(ctx, `
		SELECT id::text, actor_type, actor_id::text, action, resource_type, resource_id, before_summary, after_summary, request_id, created_at
		FROM platform.audit_logs
		WHERE tenant_id = $1::uuid
		  AND ($2 = '' OR resource_type = $2)
		  AND ($3 = '' OR action = $3)
		  AND ($4 = '' OR (created_at, id) < ($5, $6::uuid))
		ORDER BY created_at DESC, id DESC LIMIT $7`, tenantID, q.resourceType, q.action, q.cursor, curTime, curID, limit+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []auditLogRow
	for rows.Next() {
		var a adm.AuditLog
		var actorType string
		var actorID *string
		var beforeRaw, afterRaw []byte
		var createdAt time.Time
		if err := rows.Scan(&a.Id, &actorType, &actorID, &a.Action, &a.ResourceType, &a.ResourceId, &beforeRaw, &afterRaw, &a.RequestId, &createdAt); err != nil {
			return nil, err
		}
		a.ActorType = adm.AuditLogActorType(actorType)
		if actorID != nil && ids.Valid(*actorID) {
			u := httpx.ToUUID(*actorID)
			a.ActorId = &u
		}
		if len(beforeRaw) > 0 && string(beforeRaw) != "null" {
			var m map[string]any
			if json.Unmarshal(beforeRaw, &m) == nil {
				a.BeforeSummary = &m
			}
		}
		if len(afterRaw) > 0 && string(afterRaw) != "null" {
			var m map[string]any
			if json.Unmarshal(afterRaw, &m) == nil {
				a.AfterSummary = &m
			}
		}
		a.CreatedAt = createdAt
		list = append(list, auditLogRow{item: a, createdAt: createdAt})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	next := ""
	if len(list) > limit {
		list = list[:limit]
		last := list[len(list)-1]
		next = base64.RawURLEncoding.EncodeToString([]byte(last.createdAt.UTC().Format(time.RFC3339Nano) + "|" + last.item.Id.String()))
	}
	items := make([]adm.AuditLog, 0, len(list))
	for _, x := range list {
		items = append(items, x.item)
	}
	return &adm.AuditLogList{Items: items, NextCursor: next}, nil
}

// ---------- 写工具实现（confirm=true 已由 callTool 校验；幂等由 runIdem 与业务写同事务完成） ----------

// callAdjustInventory 实现 adjust_inventory（写，inventory:write）：复用 inventory.Service.Adjust + GetLevelRow。
func callAdjustInventory(h *Handler, ctx context.Context, p authctx.Principal, obj *argObject) (json.RawMessage, error) {
	skuID, err := obj.uuid("sku_id", true)
	if err != nil {
		return nil, err
	}
	delta, err := obj.integer64("delta_on_hand", true, math.MinInt64, math.MaxInt64)
	if err != nil {
		return nil, err
	}
	reason, err := obj.str("reason", true, 1, 500)
	if err != nil {
		return nil, err
	}
	idemKey, err := readIdempotencyKey(obj)
	if err != nil {
		return nil, err
	}
	fp := idem.Fingerprint(scopeAdjustInventory, p.ID, skuID, *delta, *reason)
	return h.runIdem(ctx, h.db, scopeAdjustInventory, idemKey, fp, func(ctx context.Context) (int, any, error) {
		if _, _, err := h.inventory.Adjust(ctx, skuID, inventoryapp.AdjustInput{
			DeltaOnHand: *delta, Reason: *reason, ActorID: p.ID,
			RequestID: httpx.RequestIDFrom(ctx), IP: httpx.ClientIPFrom(ctx),
		}); err != nil {
			return 0, nil, err
		}
		row, err := h.inventory.GetLevelRow(ctx, skuID)
		if err != nil {
			return 0, nil, err
		}
		if row == nil {
			return 0, nil, apperr.NotFound("sku inventory not found")
		}
		return http.StatusOK, admInventoryLevel(*row), nil
	})
}

// callPublishProduct 实现 publish_product（写，catalog:product.write）：复用 catalog.Service.PublishProduct。
// 契约未声明 idempotency_key，每次调用生成新的 UUIDv7 幂等键（不跨调用去重）。
func callPublishProduct(h *Handler, ctx context.Context, p authctx.Principal, obj *argObject) (json.RawMessage, error) {
	productID, err := obj.uuid("product_id", true)
	if err != nil {
		return nil, err
	}
	fp := idem.Fingerprint(scopePublishProduct, p.ID, productID)
	return h.runIdem(ctx, h.db, scopePublishProduct, ids.New(), fp, func(ctx context.Context) (int, any, error) {
		prod, err := h.catalog.PublishProduct(ctx, productID)
		if err != nil {
			return 0, nil, err
		}
		avail, err := h.catalog.SKUAvailability(ctx, prod.SKUs)
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, admProduct(*prod, avail), nil
	})
}

// callUnpublishProduct 实现 unpublish_product（写，catalog:product.write）：复用 catalog.Service.UnpublishProduct。
func callUnpublishProduct(h *Handler, ctx context.Context, p authctx.Principal, obj *argObject) (json.RawMessage, error) {
	productID, err := obj.uuid("product_id", true)
	if err != nil {
		return nil, err
	}
	fp := idem.Fingerprint(scopeUnpublishProduct, p.ID, productID)
	return h.runIdem(ctx, h.db, scopeUnpublishProduct, ids.New(), fp, func(ctx context.Context) (int, any, error) {
		prod, err := h.catalog.UnpublishProduct(ctx, productID)
		if err != nil {
			return 0, nil, err
		}
		avail, err := h.catalog.SKUAvailability(ctx, prod.SKUs)
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, admProduct(*prod, avail), nil
	})
}

// callCancelOrder 实现 cancel_order（写，order:write）：复用 orders.Service.CancelOrder（ActorKind=admin）。
func callCancelOrder(h *Handler, ctx context.Context, p authctx.Principal, obj *argObject) (json.RawMessage, error) {
	orderID, err := obj.uuid("order_id", true)
	if err != nil {
		return nil, err
	}
	reason, err := obj.str("reason", true, 1, 500)
	if err != nil {
		return nil, err
	}
	fp := idem.Fingerprint(scopeCancelOrder, p.ID, orderID, *reason)
	return h.runIdem(ctx, h.db, scopeCancelOrder, ids.New(), fp, func(ctx context.Context) (int, any, error) {
		o, err := h.orders.CancelOrder(ctx, ordersapp.CancelInput{
			OrderID: orderID, Reason: *reason, ActorKind: "admin", ActorID: p.ID,
			RequestID: httpx.RequestIDFrom(ctx), IP: httpx.ClientIPFrom(ctx),
		})
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, adminOrder(o), nil
	})
}

// callShipOrder 实现 ship_order（写，order:write）：复用 orders.Service.Ship（省略 order_item_ids 表示整单发货）。
func callShipOrder(h *Handler, ctx context.Context, p authctx.Principal, obj *argObject) (json.RawMessage, error) {
	orderID, err := obj.uuid("order_id", true)
	if err != nil {
		return nil, err
	}
	carrier, err := obj.str("carrier", true, 1, 100)
	if err != nil {
		return nil, err
	}
	tracking, err := obj.str("tracking_number", true, 1, 200)
	if err != nil {
		return nil, err
	}
	itemIDs, err := obj.uuidArray("order_item_ids", false, 500)
	if err != nil {
		return nil, err
	}
	fp := idem.Fingerprint(scopeShipOrder, p.ID, orderID, *carrier, *tracking, itemIDs)
	return h.runIdem(ctx, h.db, scopeShipOrder, ids.New(), fp, func(ctx context.Context) (int, any, error) {
		o, err := h.orders.Ship(ctx, ordersapp.ShipInput{
			OrderID: orderID, Carrier: *carrier, TrackingNumber: *tracking, ItemIDs: itemIDs,
			ActorID: p.ID, RequestID: httpx.RequestIDFrom(ctx), IP: httpx.ClientIPFrom(ctx),
		})
		if err != nil {
			return 0, nil, err
		}
		return http.StatusCreated, adminOrder(o), nil
	})
}

// callRefundOrder 实现 refund_order（写，order:refund）：复用 payment.Service.CreateRefund。
// 幂等键同时作为 CreateRefundInput.IdempotencyKey 透传底层（payment.refunds 同订单同幂等键去重）。
func callRefundOrder(h *Handler, ctx context.Context, p authctx.Principal, obj *argObject) (json.RawMessage, error) {
	orderID, err := obj.uuid("order_id", true)
	if err != nil {
		return nil, err
	}
	amount, err := obj.integer64("amount_minor", true, 1, math.MaxInt64)
	if err != nil {
		return nil, err
	}
	currency, err := obj.str("currency", true, -1, -1)
	if err != nil {
		return nil, err
	}
	if !currencyRE.MatchString(*currency) {
		return nil, paramErrorf("参数 currency 必须匹配 ^[A-Z]{3}$")
	}
	reason, err := obj.str("reason", true, 1, 500)
	if err != nil {
		return nil, err
	}
	// 与既有管理端 REST 退款接口一致：空白 reason 视为缺少必填字段（VALIDATION_FAILED）。
	if strings.TrimSpace(*reason) == "" {
		return nil, apperr.Required("reason")
	}
	restock, err := obj.boolean("restock", false, false)
	if err != nil {
		return nil, err
	}
	idemKey, err := readIdempotencyKey(obj)
	if err != nil {
		return nil, err
	}
	fp := idem.Fingerprint(scopeRefundOrder, p.ID, orderID, *amount, *currency, *reason, restock)
	return h.runIdem(ctx, h.db, scopeRefundOrder, idemKey, fp, func(ctx context.Context) (int, any, error) {
		ref, err := h.payment.CreateRefund(ctx, paymentapp.CreateRefundInput{
			OrderID: orderID, AmountMinor: *amount, Currency: *currency, Reason: *reason, Restock: restock,
			IdempotencyKey: idemKey, ActorID: p.ID, RequestID: httpx.RequestIDFrom(ctx), IP: httpx.ClientIPFrom(ctx),
		})
		if err != nil {
			return 0, nil, err
		}
		return http.StatusCreated, admRefund(ref), nil
	})
}
