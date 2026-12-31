package http

import (
	"net/http"
	"strings"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"niceshoply/api/internal/catalog/app"
	"niceshoply/api/internal/catalog/domain"
	adm "niceshoply/api/internal/gen/contracts/adminapi"
	pub "niceshoply/api/internal/gen/contracts/publicapi"
	"niceshoply/api/internal/platform/httpx"
)

func localeFrom(r *http.Request) string {
	al := strings.TrimSpace(r.Header.Get("Accept-Language"))
	if al == "" {
		return "en"
	}
	first := strings.Split(al, ",")[0]
	first = strings.Split(first, ";")[0]
	first = strings.TrimSpace(first)
	if first == "" {
		return "en"
	}
	if len(first) > 35 {
		first = first[:35]
	}
	return first
}

func pubMoney(amount int64, currency string) pub.Money {
	return pub.Money{AmountMinor: amount, Currency: currency}
}

func uuidPtr(s string) *openapi_types.UUID {
	u := httpx.ToUUID(s)
	return &u
}

func optUUID(p *string) *openapi_types.UUID {
	if p == nil || *p == "" {
		return nil
	}
	return uuidPtr(*p)
}

func optUUIDVal(s string) *openapi_types.UUID {
	if s == "" {
		return nil
	}
	return uuidPtr(s)
}

func pubOptionSelections(sel []domain.Selection) []pub.OptionSelection {
	out := make([]pub.OptionSelection, 0, len(sel))
	for _, s := range sel {
		out = append(out, pub.OptionSelection{
			OptionId: httpx.ToUUID(s.OptionID), OptionName: s.OptionName, Value: s.Value, ValueId: optUUID(s.ValueID),
		})
	}
	return out
}

func admOptionRefs(sel []domain.Selection) []adm.OptionValueRef {
	out := make([]adm.OptionValueRef, 0, len(sel))
	for _, s := range sel {
		out = append(out, adm.OptionValueRef{
			OptionId: optUUIDVal(s.OptionID), OptionName: s.OptionName, Value: s.Value, ValueId: optUUID(s.ValueID),
		})
	}
	return out
}

func firstImage(p domain.Product) *string {
	if len(p.Images) > 0 {
		u := p.Images[0].URL
		return &u
	}
	for _, k := range p.SKUs {
		if k.ImageURL != nil && *k.ImageURL != "" {
			return k.ImageURL
		}
	}
	return nil
}

func priceRange(p domain.Product) (min, max int64, currency string) {
	if len(p.SKUs) == 0 {
		return 0, 0, "USD"
	}
	currency = p.SKUs[0].Currency
	min, max = p.SKUs[0].PriceMinor, p.SKUs[0].PriceMinor
	for _, k := range p.SKUs {
		if k.PriceMinor < min {
			min = k.PriceMinor
		}
		if k.PriceMinor > max {
			max = k.PriceMinor
		}
	}
	return
}

func pubProductSummary(p domain.Product, avail map[string]int64, locale string) pub.ProductSummary {
	t := domain.PickTranslation(p.Translations, locale)
	min, max, cur := priceRange(p)
	anyAvail := false
	for _, k := range p.SKUs {
		if avail[k.ID] > 0 {
			anyAvail = true
			break
		}
	}
	var summary *string
	if s := domain.TruncateSummary(t.Description, 160); s != "" {
		summary = &s
	}
	return pub.ProductSummary{
		Id: httpx.ToUUID(p.ID), Handle: p.Handle, Name: t.Name, Summary: summary, ImageUrl: firstImage(p),
		PriceRange: pub.PriceRange{Min: pubMoney(min, cur), Max: pubMoney(max, cur)},
		Available:  anyAvail, Status: pub.ProductSummaryStatusPublished, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
	}
}

func pubProduct(p domain.Product, avail map[string]int64, defs map[string]domain.AttrDefinition, locale string) pub.Product {
	t := domain.PickTranslation(p.Translations, locale)
	seo := pub.Seo{Title: t.SeoTitle, Description: t.SeoDescription}
	if seo.Title == nil {
		name := t.Name
		seo.Title = &name
	}
	imgs := make([]pub.ProductImage, 0, len(p.Images))
	for i, im := range p.Images {
		pos := im.Position
		if pos == 0 {
			pos = i
		}
		imgs = append(imgs, pub.ProductImage{Url: im.URL, Alt: im.Alt, Position: &pos})
	}
	opts := make([]pub.ProductOption, 0, len(p.Options))
	for _, o := range p.Options {
		vals := make([]pub.ProductOptionValue, 0, len(o.Values))
		for _, v := range o.Values {
			pos := v.Position
			vals = append(vals, pub.ProductOptionValue{Id: httpx.ToUUID(v.ID), Value: v.Value, Position: &pos})
		}
		opts = append(opts, pub.ProductOption{Id: httpx.ToUUID(o.ID), Name: o.Name, Type: pub.ProductOptionType(o.Type), Values: &vals})
	}
	skus := make([]pub.Sku, 0, len(p.SKUs))
	for _, k := range p.SKUs {
		sku := pub.Sku{
			Id: httpx.ToUUID(k.ID), SkuCode: k.SKUCode, Name: deref(k.Name, ""),
			Price: pubMoney(k.PriceMinor, k.Currency), OptionValues: pubOptionSelections(k.OptionValues),
			Available: avail[k.ID] > 0, ImageUrl: k.ImageURL,
		}
		if k.CompareAtPriceMinor != nil {
			c := pubMoney(*k.CompareAtPriceMinor, k.Currency)
			sku.CompareAtPrice = &c
		}
		skus = append(skus, sku)
	}
	attrs := make([]pub.ProductAttribute, 0, len(p.Attributes))
	for _, a := range p.Attributes {
		def, ok := defs[a.DefinitionID]
		name, typ := a.DefinitionID, "input"
		long := false
		if ok {
			name, typ = def.Name, def.Type
			long = def.IsLongText
		}
		attrs = append(attrs, pub.ProductAttribute{
			DefinitionId: httpx.ToUUID(a.DefinitionID), Name: name, Type: pub.ProductAttributeType(typ),
			Value: a.Value, DisplayValue: a.DisplayValue, IsLongText: &long,
		})
	}
	return pub.Product{
		Id: httpx.ToUUID(p.ID), Handle: p.Handle, Name: t.Name, Description: t.Description, Brand: p.Brand,
		Status: pub.ProductStatus(p.Status), Seo: seo, Images: imgs, Options: opts, Skus: skus, Attributes: attrs,
		CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
	}
}

// pubProductWithBrand 为公开商品补充关联品牌字段（仅关联且可见品牌时返回 brand_id / brand_slug）。
func pubProductWithBrand(p domain.Product, avail map[string]int64, defs map[string]domain.AttrDefinition, locale string) pub.Product {
	out := pubProduct(p, avail, defs, locale)
	if p.BrandID != nil && p.BrandVisible && p.BrandHandle != nil {
		out.BrandId = uuidPtr(*p.BrandID)
		slug := *p.BrandHandle
		out.BrandSlug = &slug
	}
	return out
}

func pubBrand(b domain.Brand) pub.Brand {
	out := pub.Brand{
		Id: httpx.ToUUID(b.ID), Handle: b.Handle, Name: b.Name, Description: b.Description, LogoUrl: b.LogoURL,
	}
	if b.SeoTitle != nil || b.SeoDescription != nil {
		out.Seo = &pub.Seo{Title: b.SeoTitle, Description: b.SeoDescription}
	}
	return out
}

func deref(p *string, def string) string {
	if p == nil {
		return def
	}
	return *p
}

func pubCollection(c domain.Category) pub.Collection {
	out := pub.Collection{
		Id: httpx.ToUUID(c.ID), Handle: c.Handle, Name: c.Name, Description: c.Description,
		ParentId: deref(c.ParentID, ""), Position: c.Position, ImageUrl: c.ImageURL,
	}
	if c.SeoTitle != nil || c.SeoDescription != nil {
		out.Seo = &pub.Seo{Title: c.SeoTitle, Description: c.SeoDescription}
	}
	return out
}

func admProduct(p domain.Product, avail map[string]int64) adm.AdminProduct {
	ts := make([]adm.LocalizedText, 0, len(p.Translations))
	for _, t := range p.Translations {
		name := t.Name
		desc := t.Description
		ts = append(ts, adm.LocalizedText{Locale: t.Locale, Name: &name, Description: &desc, SeoTitle: t.SeoTitle, SeoDescription: t.SeoDescription})
	}
	imgs := make([]adm.ProductImage, 0, len(p.Images))
	for i, im := range p.Images {
		pos := im.Position
		if pos == 0 {
			pos = i
		}
		imgs = append(imgs, adm.ProductImage{Url: im.URL, Alt: im.Alt, Position: &pos})
	}
	opts := make([]adm.AdminOption, 0, len(p.Options))
	for _, o := range p.Options {
		vals := make([]struct {
			Id       *openapi_types.UUID `json:"id,omitempty"`
			Position *int                `json:"position,omitempty"`
			Value    string              `json:"value"`
		}, 0, len(o.Values))
		for _, v := range o.Values {
			pos := v.Position
			vals = append(vals, struct {
				Id       *openapi_types.UUID `json:"id,omitempty"`
				Position *int                `json:"position,omitempty"`
				Value    string              `json:"value"`
			}{Id: uuidPtr(v.ID), Position: &pos, Value: v.Value})
		}
		opts = append(opts, adm.AdminOption{Id: uuidPtr(o.ID), Name: o.Name, Type: adm.AdminOptionType(o.Type), Values: &vals})
	}
	attrs := make([]adm.ProductAttributeValue, 0, len(p.Attributes))
	for _, a := range p.Attributes {
		pos := a.Position
		attrs = append(attrs, adm.ProductAttributeValue{DefinitionId: httpx.ToUUID(a.DefinitionID), Value: a.Value, DisplayValue: a.DisplayValue, Position: &pos})
	}
	skus := make([]adm.AdminSku, 0, len(p.SKUs))
	for _, k := range p.SKUs {
		sk := adm.AdminSku{
			Id: httpx.ToUUID(k.ID), SkuCode: k.SKUCode, Name: k.Name,
			Price: adm.Money{AmountMinor: k.PriceMinor, Currency: k.Currency}, OptionValues: admOptionRefs(k.OptionValues),
			Available: avail[k.ID] > 0,
		}
		if k.CompareAtPriceMinor != nil {
			sk.CompareAtPrice = &adm.Money{AmountMinor: *k.CompareAtPriceMinor, Currency: k.Currency}
		}
		v := k.Version
		sk.Version = &v
		skus = append(skus, sk)
	}
	return adm.AdminProduct{
		Id: httpx.ToUUID(p.ID), Handle: p.Handle, Brand: p.Brand, BrandId: optUUID(p.BrandID), Status: adm.AdminProductStatus(p.Status),
		Version: p.Version, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
		Translations: ts, Images: imgs, Options: opts, Attributes: attrs, Skus: skus,
	}
}

func admBrand(b domain.Brand) adm.AdminBrand {
	return adm.AdminBrand{
		Id: httpx.ToUUID(b.ID), Handle: b.Handle, Name: b.Name, Description: b.Description, LogoUrl: b.LogoURL,
		Status: adm.AdminBrandStatus(b.Status), SeoTitle: b.SeoTitle, SeoDescription: b.SeoDescription,
		CreatedAt: b.CreatedAt, UpdatedAt: b.UpdatedAt,
	}
}

func admCategory(c domain.Category) adm.AdminCategory {
	return adm.AdminCategory{
		Id: httpx.ToUUID(c.ID), Handle: c.Handle, Name: c.Name, Description: c.Description,
		ParentId: c.ParentID, Position: c.Position, IsPublished: c.IsPublished, ImageUrl: c.ImageURL,
	}
}

func admAttrDef(d domain.AttrDefinition) adm.AttributeDefinition {
	out := adm.AttributeDefinition{
		Id: httpx.ToUUID(d.ID), Code: d.Code, Name: d.Name, Type: adm.AttributeDefinitionType(d.Type),
		Filterable: d.Filterable, IsLongText: d.IsLongText, Unit: d.Unit,
	}
	if len(d.Options) > 0 {
		opts := make([]struct {
			Label string `json:"label"`
			Value string `json:"value"`
		}, 0, len(d.Options))
		for _, o := range d.Options {
			opts = append(opts, struct {
				Label string `json:"label"`
				Value string `json:"value"`
			}{Label: o.Label, Value: o.Value})
		}
		out.Options = &opts
	}
	return out
}

func admRedirect(r domain.Redirect) adm.Redirect {
	return adm.Redirect{
		Id: httpx.ToUUID(r.ID), EntityType: adm.RedirectEntityType(r.EntityType), EntityId: optUUID(r.EntityID),
		Locale: r.Locale, FromPath: r.FromPath, ToPath: r.ToPath, StatusCode: adm.RedirectStatusCode(r.StatusCode),
	}
}

// ---------- 请求转换 ----------

func toOptionRefInputs(refs []adm.OptionValueRef) []domain.OptionInput {
	out := make([]domain.OptionInput, 0, len(refs))
	for _, r := range refs {
		in := domain.OptionInput{OptionName: r.OptionName, Value: r.Value}
		if r.OptionId != nil {
			in.OptionID = r.OptionId.String()
		}
		if r.ValueId != nil {
			in.ValueID = r.ValueId.String()
		}
		out = append(out, in)
	}
	return out
}

func skuInputFromReq(req adm.SkuInput) app.SKUInput {
	in := app.SKUInput{
		SKUCode: req.SkuCode, Name: req.Name, PriceMinor: int64(req.PriceMinor), Currency: req.Currency,
		OptionValues: toOptionRefInputs(req.OptionValues),
	}
	if req.CompareAtPriceMinor != nil {
		v := int64(*req.CompareAtPriceMinor)
		in.CompareAtPriceMinor = &v
	}
	if req.InitialOnHand != nil {
		v := int64(*req.InitialOnHand)
		in.InitialOnHand = &v
	}
	return in
}

func translationsFromReq(ts []adm.LocalizedText) []app.TranslationInput {
	out := make([]app.TranslationInput, 0, len(ts))
	for _, t := range ts {
		out = append(out, app.TranslationInput{
			Locale: t.Locale, Name: deref(t.Name, ""), Description: deref(t.Description, ""),
			SeoTitle: t.SeoTitle, SeoDescription: t.SeoDescription,
		})
	}
	return out
}

func imagesFromReq(imgs []adm.ProductImage) []app.ImageInput {
	out := make([]app.ImageInput, 0, len(imgs))
	for _, im := range imgs {
		pos := 0
		if im.Position != nil {
			pos = *im.Position
		}
		out = append(out, app.ImageInput{URL: im.Url, Alt: im.Alt, Position: pos})
	}
	return out
}

func attrsFromReq(as []adm.ProductAttributeValue) []app.AttrValueInput {
	out := make([]app.AttrValueInput, 0, len(as))
	for _, a := range as {
		pos := 0
		if a.Position != nil {
			pos = *a.Position
		}
		out = append(out, app.AttrValueInput{DefinitionID: a.DefinitionId.String(), Value: a.Value, DisplayValue: a.DisplayValue, Position: pos})
	}
	return out
}

func optionsFromReq(os []adm.AdminOption) []app.OptionInput {
	out := make([]app.OptionInput, 0, len(os))
	for _, o := range os {
		in := app.OptionInput{Name: o.Name, Type: string(o.Type)}
		if o.Id != nil {
			in.ID = o.Id.String()
		}
		if o.Values != nil {
			for _, v := range *o.Values {
				vi := app.OptionValueInput{Value: v.Value}
				if v.Id != nil {
					vi.ID = v.Id.String()
				}
				if v.Position != nil {
					vi.Position = *v.Position
				}
				in.Values = append(in.Values, vi)
			}
		}
		out = append(out, in)
	}
	return out
}

func categoryInputFromReq(req adm.CategoryInput) app.CategoryInput {
	in := app.CategoryInput{
		Handle: req.Handle, Name: req.Name, Description: req.Description,
		Position: req.Position, IsPublished: req.IsPublished, ImageURL: req.ImageUrl,
	}
	if req.ParentId != nil {
		pid := req.ParentId.String()
		in.ParentID = &pid
	}
	return in
}

func brandInputFromReq(req adm.BrandInput) app.BrandInput {
	in := app.BrandInput{
		Handle: req.Handle, Name: req.Name, Description: req.Description, LogoURL: req.LogoUrl,
		SeoTitle: req.SeoTitle, SeoDescription: req.SeoDescription,
	}
	if req.Status != nil {
		st := string(*req.Status)
		in.Status = &st
	}
	return in
}

func brandUpdateInputFromReq(req adm.BrandUpdateRequest) app.BrandUpdateInput {
	in := app.BrandUpdateInput{
		Handle: req.Handle, Name: req.Name, Description: req.Description, LogoURL: req.LogoUrl,
		SeoTitle: req.SeoTitle, SeoDescription: req.SeoDescription,
	}
	if req.Status != nil {
		st := string(*req.Status)
		in.Status = &st
	}
	return in
}
