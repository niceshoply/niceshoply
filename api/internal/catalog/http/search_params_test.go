// spec: UC-SRCH-002, UC-SRCH-006, UC-SRCH-007
package http

import (
	"net/http/httptest"
	"net/url"
	"strings"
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

// TestParseHandleFilter 覆盖 listProducts `handle` 过滤参数解析（RFC-2027-011）：
// 空值不过滤；合法 handle 原样返回；大小写/下划线/超长/首尾空格/非法字符均返回 400 VALIDATION_FAILED（字段 handle）。
func TestParseHandleFilter(t *testing.T) {
	// 空值：未传或空串均不过滤
	for _, target := range []string{"/api/v1/catalog/products", "/api/v1/catalog/products?handle="} {
		got, err := parseHandleFilter(httptest.NewRequest("GET", target, nil))
		if err != nil || got != "" {
			t.Fatalf("%s: expected empty handle without error, got %q %v", target, got, err)
		}
	}
	// 合法：小写字母/数字/连字符，1..120 字符
	maxLen := strings.Repeat("ab-", 39) + "abc" // 39*3+3 = 120
	if len(maxLen) != 120 {
		t.Fatalf("maxLen must be 120, got %d", len(maxLen))
	}
	for _, h := range []string{"classic-tee", "tshirt-2026", "a", maxLen} {
		got, err := parseHandleFilter(httptest.NewRequest("GET", "/api/v1/catalog/products?handle="+url.QueryEscape(h), nil))
		if err != nil || got != h {
			t.Fatalf("handle %q: expected pass-through, got %q %v", h, got, err)
		}
	}
	// 非法：大写、下划线、首尾空格、空段/首尾连字符、超长（121）、路径/查询注入片段
	tooLong := maxLen + "x"
	for _, h := range []string{
		"Classic-Tee", "classic_tee", " classic-tee", "classic-tee ", "classic tee",
		"-classic", "classic-", "classic--tee", tooLong, "../x", "a/b", "tee?x=1", "tee#x",
	} {
		_, err := parseHandleFilter(httptest.NewRequest("GET", "/api/v1/catalog/products?handle="+url.QueryEscape(h), nil))
		e := apperr.As(err)
		if e == nil || e.Code != apperr.CodeValidationFailed || e.Status != 400 {
			t.Fatalf("handle %q: expected VALIDATION_FAILED (400), got %v", h, err)
		}
		if len(e.Details) == 0 || e.Details[0].Field != "handle" {
			t.Fatalf("handle %q: expected field=handle detail, got %+v", h, e.Details)
		}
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
