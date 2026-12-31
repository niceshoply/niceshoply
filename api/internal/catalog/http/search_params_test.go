// spec: UC-SRCH-002, UC-SRCH-006
package http

import (
	"net/http/httptest"
	"net/url"
	"testing"

	"niceshoply/api/internal/platform/apperr"
)

func TestSearchParamsFromRequestParsesFilters(t *testing.T) {
	req := httptest.NewRequest("GET", "/api/v1/catalog/products?query=tee&collection=shirts&min_price=100&max_price=500"+
		"&attributes=color:Black&attributes=size:M&attributes=weight:..500&sort=price_asc&limit=5&cursor=abc", nil)
	sp, err := searchParamsFromRequest(req, "query", false)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if sp.Keyword != "tee" || sp.Collection != "shirts" || sp.Limit != 5 || sp.Cursor != "abc" || sp.Sort != "price_asc" {
		t.Fatalf("basic params wrong: %+v", sp)
	}
	if sp.MinPrice == nil || *sp.MinPrice != 100 || sp.MaxPrice == nil || *sp.MaxPrice != 500 {
		t.Fatalf("price bounds wrong: %+v", sp)
	}
	if len(sp.Attributes) != 3 || sp.Attributes[0] != "color:Black" || sp.Attributes[1] != "size:M" || sp.Attributes[2] != "weight:..500" {
		t.Fatalf("attributes (form explode) wrong: %+v", sp.Attributes)
	}
	q := sp.toAppQuery("zh-CN")
	if q.Locale != "zh-CN" || q.Sort != "price_asc" || len(q.Attributes) != 3 || *q.MaxPrice != 500 {
		t.Fatalf("app query wrong: %+v", q)
	}

	// 默认值：limit 20、sort 空（服务层按 newest 处理）
	sp, err = searchParamsFromRequest(httptest.NewRequest("GET", "/api/v1/catalog/products", nil), "query", false)
	if err != nil || sp.Limit != 20 || sp.Sort != "" || sp.MinPrice != nil || sp.MaxPrice != nil || len(sp.Attributes) != 0 {
		t.Fatalf("defaults wrong: %+v %v", sp, err)
	}
	// 搜索接口使用 q 作为关键词且允许 relevance
	sp, err = searchParamsFromRequest(httptest.NewRequest("GET", "/api/v1/catalog/search?q=tee&sort=relevance", nil), "q", true)
	if err != nil || sp.Keyword != "tee" || sp.Sort != "relevance" {
		t.Fatalf("search params wrong: %+v %v", sp, err)
	}
}

func TestSearchParamsFromRequestRejectsInvalidValues(t *testing.T) {
	cases := []struct {
		name, target, field string
		allowRelevance      bool
		code                string
	}{
		{"negative min_price", "/x?min_price=-1", "query", false, apperr.CodeValidationFailed},
		{"non-integer max_price", "/x?max_price=1.5", "query", false, apperr.CodeInvalidFormat},
		{"price range reversed", "/x?min_price=2000&max_price=1000", "query", false, apperr.CodeValidationFailed},
		{"unknown sort", "/x?sort=bogus", "query", false, apperr.CodeValidationFailed},
		{"relevance on list endpoint", "/x?sort=relevance", "query", false, apperr.CodeValidationFailed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := searchParamsFromRequest(httptest.NewRequest("GET", c.target, nil), c.field, c.allowRelevance)
			if err == nil {
				t.Fatalf("expected %s, got nil", c.code)
			}
			if e := apperr.As(err); e == nil || e.Code != c.code || e.Status != 400 {
				t.Fatalf("expected %s (400), got %v", c.code, err)
			}
		})
	}
	// 畸形 attributes 在 HTTP 层原样透传，由应用层结合属性定义校验（见 app.ParseAttributeFilters）
	v := url.Values{"attributes": []string{"color"}}
	sp, err := searchParamsFromRequest(httptest.NewRequest("GET", "/x?"+v.Encode(), nil), "query", false)
	if err != nil || len(sp.Attributes) != 1 {
		t.Fatalf("attributes must pass through to app layer: %+v %v", sp, err)
	}
}
