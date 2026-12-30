//go:build integration

// spec: UC-TENANT-001, UC-TENANT-002, UC-TENANT-003
package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	catalogapp "niceshoply/api/internal/catalog/app"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
)

func strPtr(s string) *string { return &s }
func int64Ptr(i int64) *int64 { return &i }

// UC-TENANT-001：同一表内两租户数据，跨租户按 ID 读取/修改/删除返回 404，不泄露存在性。
func TestCrossTenantIsolation(t *testing.T) {
	adminHdr := adminAuth(t)
	suffix := strings.ReplaceAll(ids.New(), "-", "")[:8]
	tenantB := ids.New()
	handleB := "tenant-b-" + suffix
	ctxB := tenant.WithTenant(context.Background(), tenantB)
	prodB, err := env.srv.Catalog.CreateProduct(ctxB, catalogapp.CreateProductInput{
		Handle: handleB,
		Translations: []catalogapp.TranslationInput{
			{Locale: "en", Name: "Tenant B Secret Product", Description: "belongs to tenant B"},
		},
		SKUs: []catalogapp.SKUInput{{
			SKUCode: "TB-" + strings.ToUpper(suffix), PriceMinor: 4200, Currency: "USD",
			InitialOnHand: int64Ptr(5),
		}},
	})
	if err != nil {
		t.Fatalf("create tenant B product: %v", err)
	}
	if _, err := env.srv.Catalog.PublishProduct(ctxB, prodB.ID); err != nil {
		t.Fatalf("publish tenant B product: %v", err)
	}
	skuB := prodB.SKUs[0].ID

	// 租户 A（默认租户）通过管理端按 ID 访问租户 B 的商品：读取/修改/上下架/删除 SKU 一律 404
	st, body := api(t, http.MethodGet, "/api/admin/v1/products/"+prodB.ID, nil, adminHdr)
	wantStatus(t, st, 404, body, "cross-tenant admin read")
	st, body = api(t, http.MethodPatch, "/api/admin/v1/products/"+prodB.ID, map[string]any{"version": 1, "handle": "hijack-" + suffix}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 404, body, "cross-tenant admin update")
	st, body = api(t, http.MethodPost, "/api/admin/v1/products/"+prodB.ID+"/unpublish", nil, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 404, body, "cross-tenant unpublish")
	st, body = api(t, http.MethodDelete, "/api/admin/v1/products/"+prodB.ID+"/skus/"+skuB, nil, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 404, body, "cross-tenant sku delete")
	st, body = api(t, http.MethodPatch, "/api/admin/v1/products/"+prodB.ID+"/skus/"+skuB, map[string]any{
		"sku_code": "TB-" + strings.ToUpper(suffix), "price_minor": 1, "currency": "USD", "option_values": []map[string]any{},
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 404, body, "cross-tenant sku update")
	st, body = api(t, http.MethodPost, "/api/admin/v1/inventory/"+skuB+"/adjust", map[string]any{"delta_on_hand": 100, "reason": "hijack"}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 404, body, "cross-tenant inventory adjust")

	// 公开接口同样不可见（404）；搜索/列表不包含
	st, body = api(t, http.MethodGet, "/api/v1/catalog/products/"+prodB.ID, nil, nil)
	wantStatus(t, st, 404, body, "cross-tenant public read")
	st, listResp := api(t, http.MethodGet, "/api/v1/catalog/products?query=Tenant%20B%20Secret", nil, nil)
	wantStatus(t, st, 200, listResp, "public list")
	if len(list(listResp["items"])) != 0 {
		t.Fatalf("tenant B product leaked into tenant A listing: %v", listResp["items"])
	}

	// 返回错误不得泄露存在性（统一 NOT_FOUND），且租户 B 数据未被修改
	if s(body["code"]) != "NOT_FOUND" {
		t.Fatalf("cross-tenant error code should be NOT_FOUND: %v", body)
	}
	var name string
	if err := env.db.Pool.QueryRow(context.Background(), `SELECT handle FROM catalog.products WHERE tenant_id=$1::uuid AND id=$2::uuid`, tenantB, prodB.ID).Scan(&name); err != nil {
		t.Fatalf("tenant B product missing after cross-tenant attempts: %v", err)
	}
	if name != handleB {
		t.Fatalf("tenant B product modified: %s", name)
	}
	if got := sqlInt(t, `SELECT count(*) FROM catalog.products WHERE id=$1::uuid AND tenant_id=$2::uuid`, prodB.ID, tenantB); got != 1 {
		t.Fatalf("tenant B product not found under its own tenant: %d", got)
	}
	if oh, rs := invRowB(t, tenantB, skuB); oh != 5 || rs != 0 {
		t.Fatalf("tenant B inventory modified: %d/%d", oh, rs)
	}
	// 租户 B 自己可正常读取（证明数据存在只是被租户边界隔离）
	b2, err := env.srv.Catalog.GetPublicProduct(ctxB, prodB.ID, "en")
	if err != nil || b2.Handle != handleB {
		t.Fatalf("tenant B cannot read own product: %v", err)
	}
}

func invRowB(t *testing.T, tenantID, skuID string) (onHand, reserved int64) {
	t.Helper()
	err := env.db.Pool.QueryRow(context.Background(),
		`SELECT on_hand, reserved FROM inventory.levels WHERE tenant_id = $1::uuid AND sku_id = $2::uuid AND warehouse_id = 'default'`,
		tenantID, skuID).Scan(&onHand, &reserved)
	if err != nil {
		t.Fatalf("inventory row (tenant %s): %v", tenantID, err)
	}
	return
}

// UC-TENANT-002：业务数据持久化行内 tenant_id 为当前租户；唯一约束首列为 tenant_id。
func TestPersistedRowsCarryTenantID(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "trow-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "Tenant Row Tee", "租户行商品", 1100, 5, "USD")
	c := registerCustomer(t, "trow")
	order := placeOrder(t, p, p.SKUs[0].Code, 1, "", &c)
	oid := s(order["id"])
	st, pay := createPayment(t, c.Hdr, oid)
	wantStatus(t, st, 201, pay, "create payment")

	checks := []struct {
		table string
		where string
		args  []any
	}{
		{"catalog.products", "id = $2::uuid", []any{p.ID}},
		{"catalog.skus", "id = $2::uuid", []any{p.SKUs[0].ID}},
		{"catalog.product_translations", "product_id = $2::uuid", []any{p.ID}},
		{"inventory.levels", "sku_id = $2::uuid", []any{p.SKUs[0].ID}},
		{"inventory.reservations", "order_id = $2::uuid", []any{oid}},
		{"cart.carts", "id = (SELECT cart_id FROM cart.items WHERE tenant_id = $1::uuid AND sku_id = $3::uuid LIMIT 1) OR customer_id = (SELECT id FROM identity.customers WHERE tenant_id=$1::uuid AND email=$4)", nil},
		{"orders.orders", "id = $2::uuid", []any{oid}},
		{"orders.order_items", "order_id = $2::uuid", []any{oid}},
		{"orders.status_history", "order_id = $2::uuid", []any{oid}},
		{"payment.payments", "order_id = $2::uuid", []any{oid}},
		{"platform.outbox", "aggregate_id = $2::uuid", []any{oid}},
		{"platform.idempotency_keys", "scope = 'orders.create'", nil},
		{"platform.audit_logs", "action = 'order.created' AND resource_id = $2", []any{oid}},
	}
	for _, ck := range checks {
		var total, mine int64
		q := `SELECT count(*), count(*) FILTER (WHERE tenant_id = $1::uuid) FROM ` + ck.table + ` WHERE ` + ck.where
		args := append([]any{tid()}, ck.args...)
		if ck.where == "" {
			q = `SELECT count(*), count(*) FILTER (WHERE tenant_id = $1::uuid) FROM ` + ck.table
			args = []any{tid()}
		}
		// cart.carts 查询参数顺序含 $3/$4，补全参数
		if ck.table == "cart.carts" {
			args = []any{tid(), tid(), p.SKUs[0].ID, c.Email}
			q = `SELECT count(*), count(*) FILTER (WHERE tenant_id = $1::uuid) FROM cart.carts WHERE id = (SELECT cart_id FROM cart.items WHERE tenant_id = $2::uuid AND sku_id = $3::uuid LIMIT 1) OR customer_id = (SELECT id FROM identity.customers WHERE tenant_id=$2::uuid AND email=$4)`
		}
		if ck.table == "platform.idempotency_keys" {
			q = `SELECT count(*), count(*) FILTER (WHERE tenant_id = $1::uuid) FROM platform.idempotency_keys WHERE scope = 'orders.create'`
			args = []any{tid()}
		}
		if err := env.db.Pool.QueryRow(context.Background(), q, args...).Scan(&total, &mine); err != nil {
			t.Fatalf("tenant check %s: %v", ck.table, err)
		}
		if total == 0 {
			t.Fatalf("%s: expected rows for created data", ck.table)
		}
		if total != mine {
			t.Fatalf("%s: %d of %d rows missing default tenant_id", ck.table, total-mine, total)
		}
	}

	// 全部业务表唯一约束（含主键）首列均为 tenant_id（平台白名单 platform.feature_flags 除外）
	bad := sqlInt(t, `
		SELECT count(*) FROM pg_indexes
		WHERE schemaname IN ('identity','customer','catalog','inventory','pricing','cart','orders','payment','content','platform')
		  AND indexdef LIKE 'CREATE UNIQUE INDEX%'
		  AND indexdef NOT LIKE '%(tenant_id,%'
		  AND NOT (schemaname = 'platform' AND tablename IN ('feature_flags', 'outbox', 'audit_logs'))`)
	if bad != 0 {
		t.Fatalf("%d unique indexes do not lead with tenant_id", bad)
	}
	// 每个业务表都具备 tenant_id 列（白名单除外）
	missing := sqlInt(t, `
		SELECT count(*) FROM information_schema.tables t
		WHERE t.table_schema IN ('identity','customer','catalog','inventory','pricing','cart','orders','payment','content')
		  AND t.table_type = 'BASE TABLE'
		  AND NOT EXISTS (SELECT 1 FROM information_schema.columns c WHERE c.table_schema = t.table_schema AND c.table_name = t.table_name AND c.column_name = 'tenant_id')`)
	if missing != 0 {
		t.Fatalf("%d business tables missing tenant_id column", missing)
	}
}

// UC-TENANT-003：Outbox/审计/幂等键写入均带 tenant_id；Webhook 信封携带 tenant_id。
func TestOutboxAuditIdempotencyTenantID(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "tobx-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "Tenant Outbox Tee", "租户事件商品", 900, 5, "USD")
	c := registerCustomer(t, "tobx")
	order := placeOrder(t, p, p.SKUs[0].Code, 1, "", &c)
	oid := s(order["id"])

	// Outbox 行 tenant_id = 默认租户，且 payload 结构完整（可在任意 worker 实例重放）
	if got := sqlInt(t, `SELECT count(*) FROM platform.outbox WHERE aggregate_id=$1::uuid AND tenant_id <> $2::uuid`, oid, tid()); got != 0 {
		t.Fatalf("%d outbox rows with wrong tenant_id", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM platform.outbox WHERE aggregate_id=$1::uuid AND tenant_id=$2::uuid AND status='pending'`, oid, tid()); got != 1 {
		t.Fatalf("expected pending order.created row for tenant: %d", got)
	}
	// 审计行 tenant_id 正确（订单创建、商品创建、管理员登录等）
	if got := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id=$1::uuid AND resource_id=$2 AND action='order.created'`, tid(), oid); got != 1 {
		t.Fatalf("order.created audit for tenant missing: %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE resource_id=$1 AND tenant_id <> $2::uuid`, oid, tid()); got != 0 {
		t.Fatalf("%d audit rows with wrong tenant_id", got)
	}
	// 幂等键行 tenant_id 正确（orders.create 幂等记录）
	if got := sqlInt(t, `SELECT count(*) FROM platform.idempotency_keys WHERE tenant_id=$1::uuid AND scope='orders.create' AND response_status=201`, tid()); got < 1 {
		t.Fatalf("idempotency key row for orders.create missing: %d", got)
	}
	// Webhook 投递：订阅 + 接收端校验信封 tenant_id 与事件 tenant 一致
	got := make(chan []byte, 512)
	receiver := newCaptureServer(t, got)
	subID := ids.New()
	secret := "whsec_t3_" + strings.ReplaceAll(ids.New(), "-", "")[:10]
	sqlExec(t, `INSERT INTO platform.webhook_subscriptions (tenant_id, id, url, secret, event_types, active) VALUES ($1::uuid, $2::uuid, $3, $4, ARRAY['order.created'], TRUE)`,
		tid(), subID, receiver, secret)
	defer sqlExec(t, `UPDATE platform.webhook_subscriptions SET active = FALSE WHERE tenant_id=$1::uuid AND id=$2::uuid`, tid(), subID)
	runWorkerOnce(t)
	// 订阅会匹配历史测试遗留的全部 pending order.created 事件：循环消费直到找到本订单的信封
	deadline := time.After(3 * time.Second)
	for matched := false; !matched; {
		select {
		case body := <-got:
			if !strings.Contains(string(body), oid) {
				continue
			}
			var envl map[string]any
			if err := json.Unmarshal(body, &envl); err != nil {
				t.Fatalf("webhook envelope not JSON: %v", err)
			}
			if s(envl["tenant_id"]) != tid() {
				t.Fatalf("webhook envelope tenant_id wrong: %v", envl["tenant_id"])
			}
			matched = true
		case <-deadline:
			t.Fatal("webhook receiver got no delivery for our order.created")
		}
	}
}
