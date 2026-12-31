//go:build integration

// spec: UC-BRAND-001, UC-BRAND-002, UC-BRAND-003, UC-BRAND-004, UC-MEDIA-001, UC-MEDIA-002, UC-MEDIA-003

package integration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	catalogapp "niceshoply/api/internal/catalog/app"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
)

// ---------- 品牌/媒体测试辅助 ----------

func suffix8() string { return strings.ReplaceAll(ids.New(), "-", "")[:8] }

func createBrand(t *testing.T, hdr map[string]string, handle, name, status string) map[string]any {
	t.Helper()
	req := map[string]any{"handle": handle, "name": name}
	if status != "" {
		req["status"] = status
	}
	st, body := api(t, http.MethodPost, "/api/admin/v1/brands", req, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, body, "create brand")
	return body
}

func brandProductRequest(handle, skuCode, brand, brandID string) map[string]any {
	req := map[string]any{
		"handle": handle,
		"translations": []map[string]any{
			{"locale": "en", "name": "Branded Product", "description": "Branded product"},
			{"locale": "zh-CN", "name": "品牌商品", "description": "品牌商品描述"},
		},
		"skus": []map[string]any{
			{"sku_code": skuCode, "price_minor": 1500, "currency": "USD", "initial_on_hand": 4},
		},
	}
	if brand != "" {
		req["brand"] = brand
	}
	if brandID != "" {
		req["brand_id"] = brandID
	}
	return req
}

func wantAppErr(t *testing.T, err error, status int, code string, what string) {
	t.Helper()
	var ae *apperr.Error
	if !errors.As(err, &ae) {
		t.Fatalf("%s: expected *apperr.Error, got %v", what, err)
	}
	if ae.Status != status || ae.Code != code {
		t.Fatalf("%s: got status=%d code=%s, want status=%d code=%s (%v)", what, ae.Status, ae.Code, status, code, err)
	}
}

func makePNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func makeJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 120, G: 180, B: 60, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func makeGIF(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewPaletted(image.Rect(0, 0, w, h), color.Palette{color.Black, color.White})
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetColorIndex(x, y, uint8((x+y)%2))
		}
	}
	var buf bytes.Buffer
	if err := gif.Encode(&buf, img, nil); err != nil {
		t.Fatalf("encode gif: %v", err)
	}
	return buf.Bytes()
}

// uploadMedia 发送 multipart/form-data 上传（字段 file）；filename 可为恶意路径，declaredCT 为客户端伪装的类型。
func uploadMedia(t *testing.T, hdr map[string]string, filename string, data []byte, declaredCT string) (int, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	h := make(textproto.MIMEHeader)
	esc := strings.ReplaceAll(strings.ReplaceAll(filename, "\\", "\\\\"), `"`, `\"`)
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, esc))
	if declaredCT != "" {
		h.Set("Content-Type", declaredCT)
	}
	part, err := mw.CreatePart(h)
	if err != nil {
		t.Fatalf("create multipart part: %v", err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatalf("write multipart part: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}
	st, body, _ := rawReq(t, http.MethodPost, "/api/admin/v1/media/assets", buf.Bytes(), mw.FormDataContentType(), hdr)
	return st, body
}

func httpGetBytes(t *testing.T, path string) (int, []byte, http.Header) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, env.ts.URL+path, nil)
	if err != nil {
		t.Fatalf("new GET request %s: %v", path, err)
	}
	resp, err := env.client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read GET %s: %v", path, err)
	}
	return resp.StatusCode, b, resp.Header
}

func countMediaFiles(t *testing.T) int {
	t.Helper()
	n := 0
	_ = filepath.WalkDir(env.cfg.MediaRoot, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			n++
		}
		return nil
	})
	return n
}

// ---------- 品牌 ----------

// UC-BRAND-001：管理端品牌 CRUD、校验、重复冲突与鉴权/权限。
func TestBrandCRUDValidationAndPermissions(t *testing.T) {
	hdr := adminAuth(t)
	suffix := suffix8()
	handle := "acme-" + suffix

	st, created := api(t, http.MethodPost, "/api/admin/v1/brands", map[string]any{
		"handle": handle, "name": "Acme Tools", "description": "tools", "logo_url": "/media/logo.png",
		"seo_title": "Acme", "seo_description": "Acme SEO", "status": "active",
	}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, created, "create brand")
	brandID := s(created["id"])
	if brandID == "" || s(created["handle"]) != handle || s(created["name"]) != "Acme Tools" || s(created["status"]) != "active" {
		t.Fatalf("unexpected created brand: %v", created)
	}
	if s(created["description"]) != "tools" || s(created["logo_url"]) != "/media/logo.png" || s(created["seo_title"]) != "Acme" {
		t.Fatalf("optional fields not persisted: %v", created)
	}
	if s(created["created_at"]) == "" || s(created["updated_at"]) == "" {
		t.Fatalf("missing timestamps: %v", created)
	}

	// 重复 handle → 409 CONFLICT_DUPLICATE
	st, dup := api(t, http.MethodPost, "/api/admin/v1/brands", map[string]any{"handle": handle, "name": "Dup"},
		with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 409, dup, "duplicate brand handle")
	wantErrCode(t, dup, "CONFLICT_DUPLICATE")

	// 非法输入 → 400
	st, bad := api(t, http.MethodPost, "/api/admin/v1/brands", map[string]any{"handle": "Bad Handle!", "name": "X"},
		with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, bad, "invalid handle")
	if s(bad["code"]) != "VALIDATION_FAILED" {
		t.Fatalf("invalid handle code: %v", bad)
	}
	st, bad = api(t, http.MethodPost, "/api/admin/v1/brands", map[string]any{"handle": "ok-" + suffix, "name": "  "},
		with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, bad, "empty brand name")
	st, bad = api(t, http.MethodPost, "/api/admin/v1/brands", map[string]any{"handle": "ok-" + suffix, "name": "X", "status": "deleted"},
		with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, bad, "invalid brand status")
	st, bad = api(t, http.MethodPost, "/api/admin/v1/brands", map[string]any{"handle": "ok-" + suffix, "name": "X", "logo_url": "ftp://evil/x.png"},
		with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, bad, "invalid logo url")

	// 列表包含（含隐藏过滤）
	st, lb := api(t, http.MethodGet, "/api/admin/v1/brands?limit=100", nil, hdr)
	wantStatus(t, st, 200, lb, "admin list brands")
	found := false
	for _, it := range list(lb["items"]) {
		if s(m(it)["id"]) == brandID {
			found = true
		}
	}
	if !found {
		t.Fatalf("brand %s missing from admin list", brandID)
	}

	// 详情
	st, got := api(t, http.MethodGet, "/api/admin/v1/brands/"+brandID, nil, hdr)
	wantStatus(t, st, 200, got, "admin get brand")
	if s(got["handle"]) != handle {
		t.Fatalf("get brand handle mismatch: %v", got)
	}

	// 部分更新（name/status/description 清空；handle 不变）
	st, upd := api(t, http.MethodPatch, "/api/admin/v1/brands/"+brandID, map[string]any{
		"name": "Acme Tools v2", "status": "hidden", "description": "",
	}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, upd, "update brand")
	if s(upd["name"]) != "Acme Tools v2" || s(upd["status"]) != "hidden" || s(upd["handle"]) != handle {
		t.Fatalf("partial update mismatch: %v", upd)
	}
	if d, ok := upd["description"]; ok && s(d) != "" {
		t.Fatalf("description should be cleared: %v", upd)
	}
	st, hid := api(t, http.MethodGet, "/api/admin/v1/brands?status=hidden&limit=100", nil, hdr)
	wantStatus(t, st, 200, hid, "admin list hidden brands")
	found = false
	for _, it := range list(hid["items"]) {
		if s(m(it)["id"]) == brandID {
			found = true
		}
	}
	if !found {
		t.Fatalf("hidden brand %s missing from status=hidden list", brandID)
	}

	// 更新 handle 冲突 → 409
	brand2 := createBrand(t, hdr, "beta-"+suffix, "Beta", "")
	brand2ID := s(brand2["id"])
	st, conflict := api(t, http.MethodPatch, "/api/admin/v1/brands/"+brand2ID, map[string]any{"handle": handle},
		with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 409, conflict, "update brand duplicate handle")
	wantErrCode(t, conflict, "CONFLICT_DUPLICATE")

	// 删除 → 204，再获取/再删除 → 404
	st, delBody := api(t, http.MethodDelete, "/api/admin/v1/brands/"+brand2ID, nil, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 204, delBody, "delete brand")
	st, gone := api(t, http.MethodGet, "/api/admin/v1/brands/"+brand2ID, nil, hdr)
	wantStatus(t, st, 404, gone, "get deleted brand")
	wantErrCode(t, gone, "NOT_FOUND")
	st, gone = api(t, http.MethodDelete, "/api/admin/v1/brands/"+brand2ID, nil, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 404, gone, "delete missing brand")

	// 未鉴权 → 401
	st, unauth := api(t, http.MethodGet, "/api/admin/v1/brands", nil, nil)
	wantStatus(t, st, 401, unauth, "brands list without token")
	wantErrCode(t, unauth, "AUTH_UNAUTHENTICATED")
	st, unauth = api(t, http.MethodPost, "/api/admin/v1/brands", map[string]any{"handle": "x-" + suffix, "name": "X"}, nil)
	wantStatus(t, st, 401, unauth, "create brand without token")

	// 无 catalog:brand.write 权限 → 403
	email := "brandreader-" + suffix + "@admin.example.test"
	createLimitedAdmin(t, email, "limited-pass-123", "brand_reader_"+suffix, []string{"catalog:product.write"})
	st, login := api(t, http.MethodPost, "/api/admin/v1/auth/login", map[string]any{"email": email, "password": "limited-pass-123"}, nil)
	wantStatus(t, st, 200, login, "limited admin login")
	limitedHdr := bearer(s(login["access_token"]))
	st, denied := api(t, http.MethodGet, "/api/admin/v1/brands", nil, limitedHdr)
	wantStatus(t, st, 403, denied, "brands list without permission")
	wantErrCode(t, denied, "AUTH_FORBIDDEN")
	st, denied = api(t, http.MethodPost, "/api/admin/v1/brands", map[string]any{"handle": "y-" + suffix, "name": "Y"}, with(limitedHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 403, denied, "brand create without permission")
}

// UC-BRAND-002：公开品牌列表/详情（仅可见品牌、404）与租户隔离。
func TestBrandPublicReadAndTenantIsolation(t *testing.T) {
	hdr := adminAuth(t)
	suffix := suffix8()
	visibleHandle := "visible-" + suffix
	hiddenHandle := "hidden-" + suffix
	visible := createBrand(t, hdr, visibleHandle, "Visible Brand", "active")
	hidden := createBrand(t, hdr, hiddenHandle, "Hidden Brand", "hidden")
	visibleID, hiddenID := s(visible["id"]), s(hidden["id"])
	// 第二个可见品牌，确保公开列表至少两条以验证游标分页
	createBrand(t, hdr, "visible2-"+suffix, "Visible Brand 2", "active")

	// 公开列表：包含 visible，不包含 hidden
	st, pl := api(t, http.MethodGet, "/api/v1/catalog/brands?limit=100", nil, nil)
	wantStatus(t, st, 200, pl, "public list brands")
	seenVisible, seenHidden := false, false
	for _, it := range list(pl["items"]) {
		im := m(it)
		if s(im["id"]) == visibleID {
			seenVisible = true
		}
		if s(im["id"]) == hiddenID {
			seenHidden = true
		}
	}
	if !seenVisible || seenHidden {
		t.Fatalf("public list should contain visible (%v) and not hidden (%v)", seenVisible, seenHidden)
	}

	// 公开详情：可见 200；隐藏/不存在 404
	st, detail := api(t, http.MethodGet, "/api/v1/catalog/brands/"+visibleHandle, nil, nil)
	wantStatus(t, st, 200, detail, "public get brand")
	if s(detail["id"]) != visibleID || s(detail["name"]) != "Visible Brand" || s(detail["handle"]) != visibleHandle {
		t.Fatalf("unexpected public brand: %v", detail)
	}
	st, hiddenGet := api(t, http.MethodGet, "/api/v1/catalog/brands/"+hiddenHandle, nil, nil)
	wantStatus(t, st, 404, hiddenGet, "public get hidden brand")
	wantErrCode(t, hiddenGet, "NOT_FOUND")
	st, missing := api(t, http.MethodGet, "/api/v1/catalog/brands/does-not-exist-"+suffix, nil, nil)
	wantStatus(t, st, 404, missing, "public get missing brand")

	// 公开列表分页（limit=1 → next_cursor 非空 → 第二页可继续读）
	st, page1 := api(t, http.MethodGet, "/api/v1/catalog/brands?limit=1", nil, nil)
	wantStatus(t, st, 200, page1, "public list brands page1")
	if len(list(page1["items"])) != 1 || s(page1["next_cursor"]) == "" {
		t.Fatalf("expected 1 item and next_cursor: %v", page1)
	}
	st, page2 := api(t, http.MethodGet, "/api/v1/catalog/brands?limit=1&cursor="+s(page1["next_cursor"]), nil, nil)
	wantStatus(t, st, 200, page2, "public list brands page2")
	if len(list(page2["items"])) != 1 || s(m(list(page2["items"])[0])["id"]) == s(m(list(page1["items"])[0])["id"]) {
		t.Fatalf("pagination did not advance: page1=%v page2=%v", page1, page2)
	}

	// 租户隔离：租户 B 可创建同 handle 品牌，租户 A 不可见/不可改/不可删；公开端按租户隔离
	tenantB := ids.New()
	ctxB := tenant.WithTenant(context.Background(), tenantB)
	bBrand, err := env.srv.Catalog.CreateBrand(ctxB, catalogapp.BrandInput{Handle: visibleHandle, Name: "Tenant B Brand"})
	if err != nil {
		t.Fatalf("tenant B create brand: %v", err)
	}
	// tenant A admin 列表/详情看不到 B 品牌
	st, lb := api(t, http.MethodGet, "/api/admin/v1/brands?limit=100", nil, hdr)
	wantStatus(t, st, 200, lb, "admin list brands")
	for _, it := range list(lb["items"]) {
		if s(m(it)["id"]) == bBrand.ID {
			t.Fatalf("tenant A admin list leaked tenant B brand %s", bBrand.ID)
		}
	}
	st, leak := api(t, http.MethodGet, "/api/admin/v1/brands/"+bBrand.ID, nil, hdr)
	wantStatus(t, st, 404, leak, "tenant A get tenant B brand")

	// 租户 B 服务层读取/更新/删除租户 A 品牌 → 404
	_, err = env.srv.Catalog.GetBrand(ctxB, visibleID)
	wantAppErr(t, err, 404, apperr.CodeNotFound, "tenant B get tenant A brand")
	_, err = env.srv.Catalog.UpdateBrand(ctxB, visibleID, catalogapp.BrandUpdateInput{Name: ptrString("hacked")})
	wantAppErr(t, err, 404, apperr.CodeNotFound, "tenant B update tenant A brand")
	err = env.srv.Catalog.DeleteBrand(ctxB, visibleID)
	wantAppErr(t, err, 404, apperr.CodeNotFound, "tenant B delete tenant A brand")
	st, still := api(t, http.MethodGet, "/api/admin/v1/brands/"+visibleID, nil, hdr)
	wantStatus(t, st, 200, still, "tenant A brand intact")

	// 公开端租户隔离：B 只看到自己的品牌
	pubListB, _, err := env.srv.Catalog.ListPublicBrands(ctxB, 100, "")
	if err != nil {
		t.Fatalf("tenant B list public brands: %v", err)
	}
	for _, b := range pubListB {
		if b.ID == visibleID || b.ID == hiddenID {
			t.Fatalf("tenant B public list leaked tenant A brand %s", b.ID)
		}
	}
	pubB, err := env.srv.Catalog.GetPublicBrand(ctxB, visibleHandle)
	if err != nil {
		t.Fatalf("tenant B get public brand: %v", err)
	}
	if pubB.ID != bBrand.ID || pubB.Name != "Tenant B Brand" {
		t.Fatalf("tenant B public brand mismatch: %+v", pubB)
	}
}

func ptrString(s string) *string { return &s }

// UC-BRAND-003：商品关联品牌（brand_id 同步 brand 文本、公开输出新字段、更新/解除、非法拒绝、旧行为兼容）。
func TestProductBrandAssociationCompatibility(t *testing.T) {
	hdr := adminAuth(t)
	suffix := suffix8()
	brand1 := createBrand(t, hdr, "one-"+suffix, "Acme One", "")
	brand2 := createBrand(t, hdr, "two-"+suffix, "Beta Two", "")
	b1, b2 := s(brand1["id"]), s(brand2["id"])

	handle := "branded-" + suffix
	st, created := api(t, http.MethodPost, "/api/admin/v1/products",
		brandProductRequest(handle, "BR-"+suffix, "Ignored Legacy", b1), with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, created, "create product with brand_id")
	pid := s(created["id"])
	if s(created["brand_id"]) != b1 || s(created["brand"]) != "Acme One" {
		t.Fatalf("brand_id should sync brand text: %v", created)
	}
	st, body := api(t, http.MethodPost, "/api/admin/v1/products/"+pid+"/publish", nil, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, body, "publish branded product")
	st, adminAfterPublish := api(t, http.MethodGet, "/api/admin/v1/products/"+pid, nil, hdr)
	wantStatus(t, st, 200, adminAfterPublish, "admin product after publish")
	st, pub := api(t, http.MethodGet, "/api/v1/catalog/products/"+pid, nil, map[string]string{"Accept-Language": "en"})
	wantStatus(t, st, 200, pub, "public branded product")
	if s(pub["brand"]) != "Acme One" || s(pub["brand_id"]) != b1 || s(pub["brand_slug"]) != "one-"+suffix {
		t.Fatalf("public product brand fields mismatch: %v", pub)
	}

	// 更新 brand_id → brand 文本同步为新品牌名
	st, upd := api(t, http.MethodPatch, "/api/admin/v1/products/"+pid, map[string]any{
		"version": n(adminAfterPublish["version"]), "brand_id": b2,
	}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, upd, "update product brand_id")
	if s(upd["brand_id"]) != b2 || s(upd["brand"]) != "Beta Two" {
		t.Fatalf("update brand_id mismatch: %v", upd)
	}
	st, pub = api(t, http.MethodGet, "/api/v1/catalog/products/"+pid, nil, map[string]string{"Accept-Language": "en"})
	wantStatus(t, st, 200, pub, "public product after brand update")
	if s(pub["brand_id"]) != b2 || s(pub["brand_slug"]) != "two-"+suffix || s(pub["brand"]) != "Beta Two" {
		t.Fatalf("public product brand update mismatch: %v", pub)
	}

	// 品牌隐藏后：公开商品不暴露 brand_id/brand_slug，但 brand 文本保留
	st, _ = api(t, http.MethodPatch, "/api/admin/v1/brands/"+b2, map[string]any{"status": "hidden"}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, map[string]any{}, "hide brand")
	st, pub = api(t, http.MethodGet, "/api/v1/catalog/products/"+pid, nil, map[string]string{"Accept-Language": "en"})
	wantStatus(t, st, 200, pub, "public product with hidden brand")
	if _, ok := pub["brand_id"]; ok {
		t.Fatalf("hidden brand must not expose brand_id: %v", pub)
	}
	if _, ok := pub["brand_slug"]; ok {
		t.Fatalf("hidden brand must not expose brand_slug: %v", pub)
	}
	if s(pub["brand"]) != "Beta Two" {
		t.Fatalf("brand text should remain for hidden brand: %v", pub)
	}
	st, _ = api(t, http.MethodPatch, "/api/admin/v1/brands/"+b2, map[string]any{"status": "active"}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, map[string]any{}, "reactivate brand")

	// 非法/未知/其他租户 brand_id 被拒绝（400）
	st, badID := api(t, http.MethodPatch, "/api/admin/v1/products/"+pid, map[string]any{
		"version": n(upd["version"]), "brand_id": "not-a-uuid",
	}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, badID, "update product invalid brand_id")
	if s(badID["code"]) != "VALIDATION_INVALID_FORMAT" {
		t.Fatalf("invalid brand_id code: %v", badID)
	}
	st, unknownID := api(t, http.MethodPatch, "/api/admin/v1/products/"+pid, map[string]any{
		"version": n(upd["version"]), "brand_id": ids.New(),
	}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, unknownID, "update product unknown brand_id")
	ctxB := tenant.WithTenant(context.Background(), ids.New())
	foreign, err := env.srv.Catalog.CreateBrand(ctxB, catalogapp.BrandInput{Handle: "foreign-" + suffix, Name: "Foreign"})
	if err != nil {
		t.Fatalf("create foreign brand: %v", err)
	}
	st, foreignID := api(t, http.MethodPatch, "/api/admin/v1/products/"+pid, map[string]any{
		"version": n(upd["version"]), "brand_id": foreign.ID,
	}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, foreignID, "update product cross-tenant brand_id")
	st, foreignCreate := api(t, http.MethodPost, "/api/admin/v1/products",
		brandProductRequest("foreign-prod-"+suffix, "FP-"+suffix, "", foreign.ID), with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, foreignCreate, "create product with cross-tenant brand_id")

	// 解除品牌关联（brand_id=""）：brand_id 清除，brand 文本保留
	st, cleared := api(t, http.MethodPatch, "/api/admin/v1/products/"+pid, map[string]any{
		"version": n(upd["version"]), "brand_id": "",
	}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, cleared, "clear product brand_id")
	if _, ok := cleared["brand_id"]; ok {
		t.Fatalf("brand_id should be cleared: %v", cleared)
	}
	if s(cleared["brand"]) != "Beta Two" {
		t.Fatalf("brand text should be preserved after unlink: %v", cleared)
	}
	st, pub = api(t, http.MethodGet, "/api/v1/catalog/products/"+pid, nil, map[string]string{"Accept-Language": "en"})
	wantStatus(t, st, 200, pub, "public product after unlink")
	if _, ok := pub["brand_id"]; ok {
		t.Fatalf("unlinked product must not expose brand_id: %v", pub)
	}

	// 旧商品未关联 brand_id：保留原 brand 文本，不出现 brand_id/brand_slug
	legacyHandle := "legacy-" + suffix
	legacy := createProduct(t, hdr, legacyHandle, "Legacy Tee", "旧款 T 恤", 1200, 3, "USD")
	st, pub = api(t, http.MethodGet, "/api/v1/catalog/products/"+legacy.ID, nil, map[string]string{"Accept-Language": "en"})
	wantStatus(t, st, 200, pub, "public legacy product")
	if s(pub["brand"]) != "TestBrand" {
		t.Fatalf("legacy brand text changed: %v", pub)
	}
	if _, ok := pub["brand_id"]; ok {
		t.Fatalf("legacy product must not expose brand_id: %v", pub)
	}
	if _, ok := pub["brand_slug"]; ok {
		t.Fatalf("legacy product must not expose brand_slug: %v", pub)
	}
	// 品牌改名同步已关联商品的 brand 文本（重新关联 brand1 后改名验证）
	st, req2 := api(t, http.MethodPatch, "/api/admin/v1/products/"+pid, map[string]any{
		"version": n(cleared["version"]), "brand_id": b1,
	}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, req2, "relink product brand")
	st, _ = api(t, http.MethodPatch, "/api/admin/v1/brands/"+b1, map[string]any{"name": "Acme Renamed"}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, map[string]any{}, "rename brand")
	st, afterRename := api(t, http.MethodGet, "/api/admin/v1/products/"+pid, nil, hdr)
	wantStatus(t, st, 200, afterRename, "admin product after brand rename")
	if s(afterRename["brand"]) != "Acme Renamed" {
		t.Fatalf("brand rename should sync product brand text: %v", afterRename)
	}
}

// UC-BRAND-004：被商品引用的品牌删除返回 409；解除引用后可删除。
func TestBrandDeleteReferencedConflict(t *testing.T) {
	hdr := adminAuth(t)
	suffix := suffix8()
	brand := createBrand(t, hdr, "del-"+suffix, "Delete Me", "")
	brandID := s(brand["id"])
	handle := "delprod-" + suffix
	st, created := api(t, http.MethodPost, "/api/admin/v1/products",
		brandProductRequest(handle, "DP-"+suffix, "", brandID), with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, created, "create product linked to brand")
	pid := s(created["id"])

	st, conflict := api(t, http.MethodDelete, "/api/admin/v1/brands/"+brandID, nil, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 409, conflict, "delete referenced brand")
	wantErrCode(t, conflict, "CONFLICT_STATE")
	st, still := api(t, http.MethodGet, "/api/admin/v1/brands/"+brandID, nil, hdr)
	wantStatus(t, st, 200, still, "referenced brand still present")

	// 解除引用后删除成功；商品仍存在且 brand 文本保留
	st, cleared := api(t, http.MethodPatch, "/api/admin/v1/products/"+pid, map[string]any{
		"version": n(created["version"]), "brand_id": "",
	}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, cleared, "unlink product brand")
	st, delBody := api(t, http.MethodDelete, "/api/admin/v1/brands/"+brandID, nil, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 204, delBody, "delete unreferenced brand")
	st, gone := api(t, http.MethodGet, "/api/admin/v1/brands/"+brandID, nil, hdr)
	wantStatus(t, st, 404, gone, "get deleted brand")
	st, prod := api(t, http.MethodGet, "/api/admin/v1/products/"+pid, nil, hdr)
	wantStatus(t, st, 200, prod, "product survives brand deletion")
	if s(prod["brand"]) != "Delete Me" {
		t.Fatalf("product brand text should be preserved: %v", prod)
	}
	st, missing := api(t, http.MethodDelete, "/api/admin/v1/brands/"+ids.New(), nil, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 404, missing, "delete missing brand")
}

// ---------- 媒体 ----------

// UC-MEDIA-001：上传合法图片（元数据/落盘/公开读取）、拒绝伪装类型与超限、鉴权与权限。
func TestMediaUploadValidationAndStorage(t *testing.T) {
	hdr := adminAuth(t)
	beforeAssets := sqlInt(t, `SELECT count(*) FROM media.assets WHERE tenant_id = $1::uuid`, tid())
	beforeFiles := countMediaFiles(t)

	pngData := makePNG(t, 4, 3, color.RGBA{R: 201, G: 30, B: 40, A: 255})
	wantSha := sha256.Sum256(pngData)
	wantHex := hex.EncodeToString(wantSha[:])

	// 上传合法 PNG：恶意文件名 + 伪装 Content-Type 也应被规范化/按魔数识别
	st, body := uploadMedia(t, hdr, "../../evil/My Photo.png", pngData, "text/html")
	wantStatus(t, st, 201, body, "upload png")
	id := s(body["id"])
	if id == "" || s(body["content_type"]) != "image/png" {
		t.Fatalf("unexpected upload response: %v", body)
	}
	if n(body["size_bytes"]) != int64(len(pngData)) || s(body["sha256"]) != wantHex {
		t.Fatalf("size/sha256 mismatch: %v", body)
	}
	if body["width"] == nil || body["height"] == nil || n(body["width"]) != 4 || n(body["height"]) != 3 {
		t.Fatalf("png dimensions mismatch: %v", body)
	}
	if s(body["filename"]) != "My Photo.png" {
		t.Fatalf("filename not sanitized: %q", s(body["filename"]))
	}
	wantURL := "/media/t/" + tid() + "/media/" + id + ".png"
	if s(body["url"]) != wantURL {
		t.Fatalf("url = %q, want %q", s(body["url"]), wantURL)
	}
	if s(body["created_at"]) == "" {
		t.Fatalf("missing created_at: %v", body)
	}
	// 文件落在 MediaRoot 下租户前缀路径且字节一致
	diskPath := filepath.Join(env.cfg.MediaRoot, filepath.FromSlash(strings.TrimPrefix(s(body["url"]), "/media/")))
	onDisk, err := os.ReadFile(diskPath)
	if err != nil {
		t.Fatalf("media file not at expected path %s: %v", diskPath, err)
	}
	if !bytes.Equal(onDisk, pngData) {
		t.Fatal("stored bytes differ from uploaded bytes")
	}

	// 合法 JPEG / GIF：尺寸解码
	jpgData := makeJPEG(t, 6, 5)
	st, jb := uploadMedia(t, hdr, "photo.jpg", jpgData, "image/jpeg")
	wantStatus(t, st, 201, jb, "upload jpeg")
	if s(jb["content_type"]) != "image/jpeg" || n(jb["width"]) != 6 || n(jb["height"]) != 5 || !strings.HasSuffix(s(jb["url"]), ".jpg") {
		t.Fatalf("jpeg upload mismatch: %v", jb)
	}
	gifData := makeGIF(t, 5, 4)
	st, gb := uploadMedia(t, hdr, "anim.gif", gifData, "image/gif")
	wantStatus(t, st, 201, gb, "upload gif")
	if s(gb["content_type"]) != "image/gif" || n(gb["width"]) != 5 || n(gb["height"]) != 4 || !strings.HasSuffix(s(gb["url"]), ".gif") {
		t.Fatalf("gif upload mismatch: %v", gb)
	}

	// 伪装成图片的 HTML / SVG / 文本 → 400 VALIDATION_FAILED
	for name, payload := range map[string][]byte{
		"fake-html.png": []byte("<html><body><script>alert(1)</script></body></html>"),
		"fake-svg.png":  []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`),
		"fake-text.png": []byte("this is just plain text pretending to be a png"),
	} {
		st, bad := uploadMedia(t, hdr, name, payload, "image/png")
		wantStatus(t, st, 400, bad, "upload "+name)
		if s(bad["code"]) != "VALIDATION_FAILED" {
			t.Fatalf("upload %s code: %v", name, bad)
		}
	}

	// 超限（MediaMaxBytes=64KiB）：65KiB → 400 VALIDATION_FAILED
	oversize := bytes.Repeat([]byte("A"), 65*1024)
	st, tooBig := uploadMedia(t, hdr, "big.png", oversize, "image/png")
	wantStatus(t, st, 400, tooBig, "upload oversize")
	if s(tooBig["code"]) != "VALIDATION_FAILED" {
		t.Fatalf("oversize code: %v", tooBig)
	}
	reason := ""
	for _, d := range list(tooBig["details"]) {
		reason += s(m(d)["reason"])
	}
	if !strings.Contains(reason, "exceeds maximum size") {
		t.Fatalf("oversize reason unexpected: %v", tooBig)
	}

	// 空文件 → 400 VALIDATION_REQUIRED_FIELD
	st, empty := uploadMedia(t, hdr, "empty.png", nil, "image/png")
	wantStatus(t, st, 400, empty, "upload empty file")

	// 失败上传不产生 DB 行或磁盘文件（仅新增 3 个合法资产）
	afterAssets := sqlInt(t, `SELECT count(*) FROM media.assets WHERE tenant_id = $1::uuid`, tid())
	if afterAssets != beforeAssets+3 {
		t.Fatalf("media assets count = %d, want %d", afterAssets, beforeAssets+3)
	}
	if afterFiles := countMediaFiles(t); afterFiles != beforeFiles+3 {
		t.Fatalf("media files count = %d, want %d", afterFiles, beforeFiles+3)
	}

	// 未鉴权 → 401
	st, unauth := uploadMedia(t, nil, "x.png", pngData, "image/png")
	wantStatus(t, st, 401, unauth, "upload without token")
	wantErrCode(t, unauth, "AUTH_UNAUTHENTICATED")

	// 无 media:write 权限 → 403（上传/列表）
	suffix := suffix8()
	email := "mediareader-" + suffix + "@admin.example.test"
	createLimitedAdmin(t, email, "limited-pass-123", "media_reader_"+suffix, []string{"order:read"})
	st, login := api(t, http.MethodPost, "/api/admin/v1/auth/login", map[string]any{"email": email, "password": "limited-pass-123"}, nil)
	wantStatus(t, st, 200, login, "limited admin login")
	limitedHdr := bearer(s(login["access_token"]))
	st, denied := uploadMedia(t, limitedHdr, "x.png", pngData, "image/png")
	wantStatus(t, st, 403, denied, "upload without permission")
	wantErrCode(t, denied, "AUTH_FORBIDDEN")
	st, deniedList := api(t, http.MethodGet, "/api/admin/v1/media/assets", nil, limitedHdr)
	wantStatus(t, st, 403, deniedList, "media list without permission")
	wantErrCode(t, deniedList, "AUTH_FORBIDDEN")

	// 上传写入审计
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'media.asset.uploaded' AND resource_id = $2`, tid(), id); cnt < 1 {
		t.Fatal("expected media.asset.uploaded audit entry")
	}
}

// UC-MEDIA-002：公开访问（字节/类型/ETag/Cache-Control）、错误租户前缀与路径穿越 404。
func TestMediaPublicServeSecurity(t *testing.T) {
	hdr := adminAuth(t)
	pngData := makePNG(t, 2, 2, color.RGBA{R: 9, G: 99, B: 199, A: 255})
	sum := sha256.Sum256(pngData)
	shaHex := hex.EncodeToString(sum[:])
	st, body := uploadMedia(t, hdr, "serve.png", pngData, "image/png")
	wantStatus(t, st, 201, body, "upload png for serve")
	id := s(body["id"])
	url := s(body["url"])

	st, got, headers := httpGetBytes(t, url)
	wantStatus(t, st, 200, map[string]any{}, "public GET media")
	if !bytes.Equal(got, pngData) {
		t.Fatal("served bytes differ from uploaded bytes")
	}
	if ct := headers.Get("Content-Type"); ct != "image/png" {
		t.Fatalf("Content-Type = %q, want image/png", ct)
	}
	if cl := headers.Get("Content-Length"); cl != strconv.Itoa(len(pngData)) {
		t.Fatalf("Content-Length = %q, want %d", cl, len(pngData))
	}
	if et := headers.Get("ETag"); et != `"`+shaHex+`"` {
		t.Fatalf("ETag = %q, want %q", et, `"`+shaHex+`"`)
	}
	if cc := headers.Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
		t.Fatalf("Cache-Control = %q", cc)
	}

	// 错误租户前缀 → 404
	wrongTenantURL := strings.Replace(url, "/t/"+tid()+"/", "/t/"+ids.New()+"/", 1)
	st, _, _ = httpGetBytes(t, wrongTenantURL)
	if st != 404 {
		t.Fatalf("wrong tenant prefix status = %d, want 404", st)
	}
	// 错误扩展名 → 404
	st, _, _ = httpGetBytes(t, strings.Replace(url, ".png", ".jpg", 1))
	if st != 404 {
		t.Fatalf("wrong extension status = %d, want 404", st)
	}
	// 未知资产 → 404
	st, _, _ = httpGetBytes(t, "/media/t/"+tid()+"/media/"+ids.New()+".png")
	if st != 404 {
		t.Fatalf("missing asset status = %d, want 404", st)
	}
	// 目录遍历与非法路径 → 404（绝不暴露 MediaRoot 外文件）
	// 在 MediaRoot 外创建诱饵文件，确保任何穿越读取都无法命中。
	decoyDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(decoyDir, "secret.txt"), []byte("TOP-SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	traversal := []string{
		"/media/t/" + tid() + "/media/../../etc/passwd",
		"/media/t/" + tid() + "/media/../../../etc/passwd",
		"/media/t/" + tid() + "/media/%2e%2e%2f%2e%2e%2fetc%2fpasswd",
		"/media/t/" + tid() + "/media/..%2f..%2fsecret.txt",
		"/media/t/../media/" + id + ".png",
		"/media/t/" + tid() + "/media/" + id + ".png/extra",
		"/media/t/" + tid() + "/media/.hidden",
		"/media/t/" + tid() + "/media/" + id + ".png%00.jpg",
	}
	for _, p := range traversal {
		st, raw, _ := httpGetBytes(t, p)
		if st != 404 {
			t.Fatalf("traversal GET %s status = %d, want 404", p, st)
		}
		if bytes.Contains(raw, []byte("TOP-SECRET")) || bytes.Contains(raw, []byte("root:")) {
			t.Fatalf("traversal GET %s leaked file content", p)
		}
	}
}

// UC-MEDIA-003：管理端列表/详情/删除与跨租户隔离；删除后公开 URL 404 且文件移除。
func TestMediaAdminLifecycleAndTenantIsolation(t *testing.T) {
	hdr := adminAuth(t)
	st, a1 := uploadMedia(t, hdr, "first.png", makePNG(t, 3, 3, color.RGBA{R: 1, G: 1, B: 1, A: 255}), "image/png")
	wantStatus(t, st, 201, a1, "upload asset 1")
	st, a2 := uploadMedia(t, hdr, "second.png", makePNG(t, 3, 3, color.RGBA{R: 2, G: 2, B: 2, A: 255}), "image/png")
	wantStatus(t, st, 201, a2, "upload asset 2")
	id1, id2 := s(a1["id"]), s(a2["id"])

	// 列表包含两个资产
	st, lb := api(t, http.MethodGet, "/api/admin/v1/media/assets?limit=100", nil, hdr)
	wantStatus(t, st, 200, lb, "admin list media")
	seen := map[string]bool{}
	for _, it := range list(lb["items"]) {
		seen[s(m(it)["id"])] = true
	}
	if !seen[id1] || !seen[id2] {
		t.Fatalf("media list missing uploaded assets: %v", seen)
	}
	// 分页：limit=1 → next_cursor 非空
	st, page1 := api(t, http.MethodGet, "/api/admin/v1/media/assets?limit=1", nil, hdr)
	wantStatus(t, st, 200, page1, "admin list media page1")
	if len(list(page1["items"])) != 1 || s(page1["next_cursor"]) == "" {
		t.Fatalf("expected page size 1 with cursor: %v", page1)
	}
	st, page2 := api(t, http.MethodGet, "/api/admin/v1/media/assets?limit=1&cursor="+s(page1["next_cursor"]), nil, hdr)
	wantStatus(t, st, 200, page2, "admin list media page2")
	if len(list(page2["items"])) != 1 || s(m(list(page2["items"])[0])["id"]) == s(m(list(page1["items"])[0])["id"]) {
		t.Fatalf("media pagination did not advance: %v / %v", page1, page2)
	}

	// 详情
	st, got := api(t, http.MethodGet, "/api/admin/v1/media/assets/"+id1, nil, hdr)
	wantStatus(t, st, 200, got, "admin get media")
	if s(got["id"]) != id1 || s(got["sha256"]) != s(a1["sha256"]) || s(got["url"]) != s(a1["url"]) {
		t.Fatalf("media detail mismatch: %v", got)
	}

	// 跨租户：租户 B 上传资产，租户 A admin 读/删 → 404，列表不含 B 资产
	tenantB := ids.New()
	ctxB := tenant.WithTenant(context.Background(), tenantB)
	bAsset, err := env.srv.Media.Upload(ctxB, "b.png", makePNG(t, 2, 1, color.RGBA{R: 50, G: 60, B: 70, A: 255}))
	if err != nil {
		t.Fatalf("tenant B upload: %v", err)
	}
	st, crossGet := api(t, http.MethodGet, "/api/admin/v1/media/assets/"+bAsset.ID, nil, hdr)
	wantStatus(t, st, 404, crossGet, "tenant A get tenant B media")
	st, crossDel := api(t, http.MethodDelete, "/api/admin/v1/media/assets/"+bAsset.ID, nil, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 404, crossDel, "tenant A delete tenant B media")
	st, lb = api(t, http.MethodGet, "/api/admin/v1/media/assets?limit=100", nil, hdr)
	wantStatus(t, st, 200, lb, "admin list media")
	for _, it := range list(lb["items"]) {
		if s(m(it)["id"]) == bAsset.ID {
			t.Fatalf("tenant A media list leaked tenant B asset %s", bAsset.ID)
		}
	}
	// 租户 B asset 公开 URL 用自己的租户前缀可访问
	st, bBytes, _ := httpGetBytes(t, bAsset.URL)
	if st != 200 || len(bBytes) == 0 {
		t.Fatalf("tenant B own public asset status = %d len=%d", st, len(bBytes))
	}
	// 用租户 B 前缀访问租户 A 资产 → 404
	st, _, _ = httpGetBytes(t, "/media/t/"+tenantB+"/media/"+id1+".png")
	if st != 404 {
		t.Fatalf("cross-tenant public URL status = %d, want 404", st)
	}

	// 删除：204 → 公开 URL 404 → admin 详情 404 → 磁盘文件移除
	st, delBody := api(t, http.MethodDelete, "/api/admin/v1/media/assets/"+id1, nil, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 204, delBody, "delete media asset")
	st, _, _ = httpGetBytes(t, s(a1["url"]))
	if st != 404 {
		t.Fatalf("public URL after delete status = %d, want 404", st)
	}
	st, gone := api(t, http.MethodGet, "/api/admin/v1/media/assets/"+id1, nil, hdr)
	wantStatus(t, st, 404, gone, "admin get deleted media")
	diskPath := filepath.Join(env.cfg.MediaRoot, filepath.FromSlash(strings.TrimPrefix(s(a1["url"]), "/media/")))
	if _, err := os.Stat(diskPath); !os.IsNotExist(err) {
		t.Fatalf("media file should be removed after delete, stat err=%v", err)
	}
	st, gone = api(t, http.MethodDelete, "/api/admin/v1/media/assets/"+id1, nil, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 404, gone, "delete missing media asset")
	// 审计：删除记录
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'media.asset.deleted' AND resource_id = $2`, tid(), id1); cnt < 1 {
		t.Fatal("expected media.asset.deleted audit entry")
	}
}
