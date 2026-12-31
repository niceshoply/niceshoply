package http

import (
	"net/http"
	"strings"

	"niceshoply/api/internal/catalog/app"
	"niceshoply/api/internal/platform/httpx"
)

// searchParams 公开商品列表/搜索的查询参数（RFC-2027-001）。参数错误统一返回 400。
type searchParams struct {
	Keyword    string
	Collection string
	MinPrice   *int64
	MaxPrice   *int64
	Attributes []string
	Sort       string
	Limit      int
	Cursor     string
}

// searchParamsFromRequest 读取并校验查询参数；keywordField 为 listProducts 的 `query` 或 searchProducts 的 `q`，
// allowRelevance=false（列表接口）时拒绝 sort=relevance。attributes 的 `key:value` 语法由应用层结合属性定义校验。
func searchParamsFromRequest(r *http.Request, keywordField string, allowRelevance bool) (searchParams, error) {
	q := r.URL.Query()
	sp := searchParams{
		Keyword:    q.Get(keywordField),
		Collection: strings.TrimSpace(q.Get("collection")),
		Attributes: q["attributes"],
		Sort:       strings.TrimSpace(q.Get("sort")),
		Limit:      httpx.QueryInt(r, "limit", 20),
		Cursor:     q.Get("cursor"),
	}
	var err error
	if sp.MinPrice, err = app.ParsePriceBound("min_price", q.Get("min_price")); err != nil {
		return sp, err
	}
	if sp.MaxPrice, err = app.ParsePriceBound("max_price", q.Get("max_price")); err != nil {
		return sp, err
	}
	if err := app.ValidatePriceRange(sp.MinPrice, sp.MaxPrice); err != nil {
		return sp, err
	}
	if _, err := app.ParseSearchSort(sp.Sort, allowRelevance, app.SortNewest); err != nil {
		return sp, err
	}
	return sp, nil
}

// toAppQuery 转为应用层查询。
func (sp searchParams) toAppQuery(locale string) app.PublicProductQuery {
	return app.PublicProductQuery{
		Locale: locale, Keyword: sp.Keyword, Collection: sp.Collection,
		MinPrice: sp.MinPrice, MaxPrice: sp.MaxPrice, Attributes: sp.Attributes,
		Sort: sp.Sort, Limit: sp.Limit, Cursor: sp.Cursor,
	}
}
