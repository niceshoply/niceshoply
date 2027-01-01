package http

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"niceshoply/api/internal/catalog/app"
	"niceshoply/api/internal/catalog/domain"
	adm "niceshoply/api/internal/gen/contracts/adminapi"
	pub "niceshoply/api/internal/gen/contracts/publicapi"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/httpx"
)

// Handler 商品目录 HTTP 处理器。
type Handler struct {
	Svc *app.Service
}

func New(svc *app.Service) *Handler { return &Handler{Svc: svc} }

// RegisterPublicRoutes 注册公开目录路由。
func (h *Handler) RegisterPublicRoutes(r chi.Router) {
	r.Get("/api/v1/catalog/products", h.listPublicProducts)
	r.Get("/api/v1/catalog/products/{productId}", h.getPublicProduct)
	r.Get("/api/v1/catalog/products/{productId}/recommendations", h.recommendations)
	r.Get("/api/v1/catalog/search", h.search)
	r.Get("/api/v1/catalog/collections", h.listCollections)
	r.Get("/api/v1/catalog/collections/{handle}", h.getCollection)
	r.Get("/api/v1/catalog/brands", h.listPublicBrands)
	r.Get("/api/v1/catalog/brands/{handle}", h.getPublicBrand)
	r.Get("/api/v1/catalog/redirects", h.resolveRedirect)
}

// RegisterAdminRoutes 注册管理端目录路由；require(perm) 返回权限中间件。
func (h *Handler) RegisterAdminRoutes(r chi.Router, require func(perm string) func(http.Handler) http.Handler) {
	pw := require(domain.PermCatalogWrite)
	cw := require(domain.PermCategoryWrite)
	aw := require(domain.PermAttributeWrite)
	bw := require(domain.PermBrandWrite)
	r.With(pw).Get("/api/admin/v1/products", h.adminListProducts)
	r.With(pw).Post("/api/admin/v1/products", h.adminCreateProduct)
	r.With(pw).Get("/api/admin/v1/products/{productId}", h.adminGetProduct)
	r.With(pw).Patch("/api/admin/v1/products/{productId}", h.adminUpdateProduct)
	r.With(pw).Post("/api/admin/v1/products/{productId}/publish", h.adminPublishProduct)
	r.With(pw).Post("/api/admin/v1/products/{productId}/unpublish", h.adminUnpublishProduct)
	r.With(pw).Post("/api/admin/v1/products/{productId}/skus", h.adminAddSku)
	r.With(pw).Patch("/api/admin/v1/products/{productId}/skus/{skuId}", h.adminUpdateSku)
	r.With(pw).Delete("/api/admin/v1/products/{productId}/skus/{skuId}", h.adminDeleteSku)
	r.With(pw).Get("/api/admin/v1/redirects", h.adminListRedirects)

	r.With(cw).Get("/api/admin/v1/categories", h.adminListCategories)
	r.With(cw).Post("/api/admin/v1/categories", h.adminCreateCategory)
	r.With(cw).Patch("/api/admin/v1/categories/{categoryId}", h.adminUpdateCategory)
	r.With(cw).Delete("/api/admin/v1/categories/{categoryId}", h.adminDeleteCategory)

	r.With(aw).Get("/api/admin/v1/attributes", h.adminListAttributes)
	r.With(aw).Post("/api/admin/v1/attributes", h.adminCreateAttribute)

	r.With(bw).Get("/api/admin/v1/brands", h.adminListBrands)
	r.With(bw).Post("/api/admin/v1/brands", h.adminCreateBrand)
	r.With(bw).Get("/api/admin/v1/brands/{brandId}", h.adminGetBrand)
	r.With(bw).Patch("/api/admin/v1/brands/{brandId}", h.adminUpdateBrand)
	r.With(bw).Delete("/api/admin/v1/brands/{brandId}", h.adminDeleteBrand)
}

// ---------- 公开 ----------

func (h *Handler) listPublicProducts(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	locale := localeFrom(r)
	params, err := searchParamsFromRequest(r, "query", false)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	handle, err := parseHandleFilter(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	q := params.toAppQuery(locale)
	q.Handle = handle
	products, next, err := h.Svc.ListPublicProductsFiltered(ctx, q)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	items := make([]pub.ProductSummary, 0, len(products))
	for _, p := range products {
		avail, err := h.Svc.SKUAvailability(ctx, p.SKUs)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		items = append(items, pubProductSummary(p, avail, locale))
	}
	httpx.WriteJSON(w, http.StatusOK, pub.ProductList{Items: items, NextCursor: next})
}

func (h *Handler) getPublicProduct(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := httpx.UUIDParam(r, "productId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	locale := localeFrom(r)
	p, err := h.Svc.GetPublicProduct(ctx, id, locale)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	avail, err := h.Svc.SKUAvailability(ctx, p.SKUs)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	defs, err := h.Svc.ListAttributes(ctx)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	defMap := map[string]domain.AttrDefinition{}
	for _, d := range defs {
		defMap[d.ID] = d
	}
	httpx.WriteJSON(w, http.StatusOK, pubProductWithBrand(*p, avail, defMap, locale))
}

func (h *Handler) recommendations(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := httpx.UUIDParam(r, "productId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	locale := localeFrom(r)
	limit := httpx.QueryInt(r, "limit", 4)
	products, err := h.Svc.Recommendations(ctx, id, locale, limit)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	items := make([]pub.ProductSummary, 0, len(products))
	for _, p := range products {
		avail, err := h.Svc.SKUAvailability(ctx, p.SKUs)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		items = append(items, pubProductSummary(p, avail, locale))
	}
	httpx.WriteJSON(w, http.StatusOK, pub.ProductList{Items: items, NextCursor: ""})
}

func (h *Handler) search(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	locale := localeFrom(r)
	params, err := searchParamsFromRequest(r, "q", true)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	products, next, err := h.Svc.SearchPublicProductsFiltered(ctx, params.toAppQuery(locale))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	items := make([]pub.ProductSummary, 0, len(products))
	for _, p := range products {
		avail, err := h.Svc.SKUAvailability(ctx, p.SKUs)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		items = append(items, pubProductSummary(p, avail, locale))
	}
	httpx.WriteJSON(w, http.StatusOK, pub.ProductList{Items: items, NextCursor: next})
}

func (h *Handler) listCollections(w http.ResponseWriter, r *http.Request) {
	list, err := h.Svc.ListPublicCollections(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	items := make([]pub.Collection, 0, len(list))
	for _, c := range list {
		items = append(items, pubCollection(c))
	}
	httpx.WriteJSON(w, http.StatusOK, pub.CollectionList{Items: items})
}

func (h *Handler) getCollection(w http.ResponseWriter, r *http.Request) {
	c, err := h.Svc.GetPublicCollection(r.Context(), chi.URLParam(r, "handle"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, pubCollection(*c))
}

func (h *Handler) resolveRedirect(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if path == "" {
		httpx.WriteError(w, r, apperr.Required("path"))
		return
	}
	res, err := h.Svc.ResolveRedirect(r.Context(), path, localeFrom(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out := pub.RedirectResolution{Found: res.Found}
	if res.Found {
		to := res.To
		st := pub.RedirectResolutionStatus(res.Status)
		et := res.EntityType
		out.To, out.Status, out.EntityType = &to, &st, &et
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// ---------- 管理端 ----------

func (h *Handler) adminProductOut(w http.ResponseWriter, r *http.Request, p *domain.Product, status int) {
	avail, err := h.Svc.SKUAvailability(r.Context(), p.SKUs)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, status, admProduct(*p, avail))
}

func (h *Handler) adminListProducts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	status := q.Get("status")
	products, next, err := h.Svc.ListProductsAdmin(r.Context(), status, q.Get("query"), httpx.QueryInt(r, "limit", 20), q.Get("cursor"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	items := make([]adm.AdminProduct, 0, len(products))
	for i := range products {
		avail, err := h.Svc.SKUAvailability(r.Context(), products[i].SKUs)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		items = append(items, admProduct(products[i], avail))
	}
	httpx.WriteJSON(w, http.StatusOK, adm.AdminProductList{Items: items, NextCursor: next})
}

func (h *Handler) adminCreateProduct(w http.ResponseWriter, r *http.Request) {
	var req adm.CreateProductRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	in := app.CreateProductInput{
		Handle: req.Handle, Brand: req.Brand,
		Translations: translationsFromReq(req.Translations),
	}
	if req.BrandId != nil {
		bid := req.BrandId.String()
		in.BrandID = &bid
	}
	if req.Images != nil {
		in.Images = imagesFromReq(*req.Images)
	}
	if req.Options != nil {
		in.Options = optionsFromReq(*req.Options)
	}
	if req.Attributes != nil {
		in.Attributes = attrsFromReq(*req.Attributes)
	}
	if req.CategoryIds != nil {
		for _, c := range *req.CategoryIds {
			in.CategoryIDs = append(in.CategoryIDs, c.String())
		}
	}
	for _, sk := range req.Skus {
		in.SKUs = append(in.SKUs, skuInputFromReq(sk))
	}
	p, err := h.Svc.CreateProduct(r.Context(), in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	h.adminProductOut(w, r, p, http.StatusCreated)
}

func (h *Handler) adminGetProduct(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.UUIDParam(r, "productId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	p, err := h.Svc.GetProductAdmin(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	h.adminProductOut(w, r, p, http.StatusOK)
}

func (h *Handler) adminUpdateProduct(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.UUIDParam(r, "productId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var req adm.UpdateProductRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	in := app.UpdateProductInput{Version: req.Version, Handle: req.Handle, Brand: req.Brand, SetBrand: req.Brand != nil}
	if req.BrandId != nil {
		in.SetBrandID = true
		in.BrandID = req.BrandId
	}
	if req.Translations != nil {
		ts := translationsFromReq(*req.Translations)
		in.Translations = &ts
	}
	if req.Images != nil {
		imgs := imagesFromReq(*req.Images)
		in.Images = &imgs
	}
	if req.Attributes != nil {
		attrs := attrsFromReq(*req.Attributes)
		in.Attributes = &attrs
	}
	if req.CategoryIds != nil {
		cids := make([]string, 0, len(*req.CategoryIds))
		for _, c := range *req.CategoryIds {
			cids = append(cids, c.String())
		}
		in.CategoryIDs = &cids
	}
	p, err := h.Svc.UpdateProduct(r.Context(), id, in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	h.adminProductOut(w, r, p, http.StatusOK)
}

func (h *Handler) adminPublishProduct(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.UUIDParam(r, "productId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	p, err := h.Svc.PublishProduct(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	h.adminProductOut(w, r, p, http.StatusOK)
}

func (h *Handler) adminUnpublishProduct(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.UUIDParam(r, "productId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	p, err := h.Svc.UnpublishProduct(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	h.adminProductOut(w, r, p, http.StatusOK)
}

func (h *Handler) adminAddSku(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.UUIDParam(r, "productId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var req adm.SkuInput
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	p, err := h.Svc.AddSKU(r.Context(), id, skuInputFromReq(req))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	h.adminProductOut(w, r, p, http.StatusCreated)
}

func (h *Handler) adminUpdateSku(w http.ResponseWriter, r *http.Request) {
	pid, err := httpx.UUIDParam(r, "productId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	sid, err := httpx.UUIDParam(r, "skuId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var req adm.SkuInput
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	p, err := h.Svc.UpdateSKU(r.Context(), pid, sid, skuInputFromReq(req))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	h.adminProductOut(w, r, p, http.StatusOK)
}

func (h *Handler) adminDeleteSku(w http.ResponseWriter, r *http.Request) {
	pid, err := httpx.UUIDParam(r, "productId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	sid, err := httpx.UUIDParam(r, "skuId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := h.Svc.DeleteSKU(r.Context(), pid, sid); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) adminListRedirects(w http.ResponseWriter, r *http.Request) {
	list, next, err := h.Svc.ListRedirects(r.Context(), httpx.QueryInt(r, "limit", 50), r.URL.Query().Get("cursor"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	items := make([]adm.Redirect, 0, len(list))
	for _, x := range list {
		items = append(items, admRedirect(x))
	}
	httpx.WriteJSON(w, http.StatusOK, adm.RedirectList{Items: items, NextCursor: next})
}

func (h *Handler) adminListCategories(w http.ResponseWriter, r *http.Request) {
	list, err := h.Svc.ListCategories(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	items := make([]adm.AdminCategory, 0, len(list))
	for _, c := range list {
		items = append(items, admCategory(c))
	}
	httpx.WriteJSON(w, http.StatusOK, adm.AdminCategoryList{Items: items})
}

func (h *Handler) adminCreateCategory(w http.ResponseWriter, r *http.Request) {
	var req adm.CategoryInput
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	c, err := h.Svc.CreateCategory(r.Context(), categoryInputFromReq(req))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, admCategory(*c))
}

func (h *Handler) adminUpdateCategory(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.UUIDParam(r, "categoryId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var req adm.CategoryInput
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	c, err := h.Svc.UpdateCategory(r.Context(), id, categoryInputFromReq(req))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, admCategory(*c))
}

func (h *Handler) adminDeleteCategory(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.UUIDParam(r, "categoryId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := h.Svc.DeleteCategory(r.Context(), id); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) adminListAttributes(w http.ResponseWriter, r *http.Request) {
	list, err := h.Svc.ListAttributes(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	items := make([]adm.AttributeDefinition, 0, len(list))
	for _, d := range list {
		items = append(items, admAttrDef(d))
	}
	httpx.WriteJSON(w, http.StatusOK, adm.AttributeDefinitionList{Items: items})
}

func (h *Handler) adminCreateAttribute(w http.ResponseWriter, r *http.Request) {
	var req adm.AttributeDefinitionInput
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	in := app.AttributeDefinitionInput{Code: req.Code, Name: req.Name, Type: string(req.Type), Unit: req.Unit}
	if req.Filterable != nil {
		in.Filterable = *req.Filterable
	}
	if req.IsLongText != nil {
		in.IsLongText = *req.IsLongText
	}
	if req.Options != nil {
		for _, o := range *req.Options {
			in.Options = append(in.Options, domain.AttrOption{Value: o.Value, Label: o.Label})
		}
	}
	d, err := h.Svc.CreateAttribute(r.Context(), in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, admAttrDef(*d))
}

// ---------- 公开品牌 ----------

func (h *Handler) listPublicBrands(w http.ResponseWriter, r *http.Request) {
	list, next, err := h.Svc.ListPublicBrands(r.Context(), httpx.QueryInt(r, "limit", 20), r.URL.Query().Get("cursor"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	items := make([]pub.Brand, 0, len(list))
	for _, b := range list {
		items = append(items, pubBrand(b))
	}
	httpx.WriteJSON(w, http.StatusOK, pub.BrandList{Items: items, NextCursor: next})
}

func (h *Handler) getPublicBrand(w http.ResponseWriter, r *http.Request) {
	b, err := h.Svc.GetPublicBrand(r.Context(), chi.URLParam(r, "handle"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, pubBrand(*b))
}

// ---------- 管理端品牌 ----------

func (h *Handler) adminListBrands(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	list, next, err := h.Svc.ListBrands(r.Context(), q.Get("status"), httpx.QueryInt(r, "limit", 20), q.Get("cursor"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	items := make([]adm.AdminBrand, 0, len(list))
	for _, b := range list {
		items = append(items, admBrand(b))
	}
	httpx.WriteJSON(w, http.StatusOK, adm.AdminBrandList{Items: items, NextCursor: next})
}

func (h *Handler) adminCreateBrand(w http.ResponseWriter, r *http.Request) {
	var req adm.BrandInput
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	b, err := h.Svc.CreateBrand(r.Context(), brandInputFromReq(req))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, admBrand(*b))
}

func (h *Handler) adminGetBrand(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.UUIDParam(r, "brandId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	b, err := h.Svc.GetBrand(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, admBrand(*b))
}

func (h *Handler) adminUpdateBrand(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.UUIDParam(r, "brandId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var req adm.BrandUpdateRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	b, err := h.Svc.UpdateBrand(r.Context(), id, brandUpdateInputFromReq(req))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, admBrand(*b))
}

func (h *Handler) adminDeleteBrand(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.UUIDParam(r, "brandId")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := h.Svc.DeleteBrand(r.Context(), id); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
