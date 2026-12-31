// spec: UC-SRCH-001, UC-SRCH-002, UC-SRCH-003, UC-SRCH-004, UC-SRCH-006
package app

import (
	"testing"
	"time"

	"niceshoply/api/internal/catalog/domain"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/ids"
)

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error %s, got nil", code)
	}
	if apperr.As(err) == nil || apperr.As(err).Code != code {
		t.Fatalf("expected error code %s, got %v", code, err)
	}
	if apperr.As(err).Status != 400 {
		t.Fatalf("expected status 400, got %d", apperr.As(err).Status)
	}
}

var searchTestDefs = []domain.AttrDefinition{
	{ID: ids.New(), Code: "material", Type: "select"},
	{ID: ids.New(), Code: "weight", Type: "number"},
	{ID: ids.New(), Code: "care", Type: "long_text"},
}

func TestParseAttributeFiltersExactValues(t *testing.T) {
	got, err := ParseAttributeFilters([]string{"material:cotton", "Material:wool", "color:Black", " Embroidery : Happy Birthday "}, searchTestDefs)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("expected 3 filters, got %d: %+v", len(got), got)
	}
	if got[0].Kind != FilterAttributeExact || got[0].DefID != searchTestDefs[0].ID || got[0].Key != "material" {
		t.Fatalf("material filter wrong: %+v", got[0])
	}
	if len(got[0].Values) != 2 || got[0].Values[0] != "cotton" || got[0].Values[1] != "wool" {
		t.Fatalf("same key values must merge as OR: %+v", got[0])
	}
	if got[1].Kind != FilterOptionExact || got[1].Key != "color" || len(got[1].Values) != 1 || got[1].Values[0] != "Black" {
		t.Fatalf("option filter wrong: %+v", got[1])
	}
	if got[2].Kind != FilterOptionExact || got[2].Values[0] != "Happy Birthday" {
		t.Fatalf("free text option filter wrong: %+v", got[2])
	}
	// 同 key 重复值去重
	dup, _ := ParseAttributeFilters([]string{"color:Black", "color:Black"}, nil)
	if len(dup) != 1 || len(dup[0].Values) != 1 {
		t.Fatalf("duplicate values must dedupe: %+v", dup)
	}
	if none, _ := ParseAttributeFilters(nil, searchTestDefs); none != nil {
		t.Fatalf("no filters expected")
	}
}

func TestParseAttributeFiltersRanges(t *testing.T) {
	got, err := ParseAttributeFilters([]string{"weight:100..500", "weight_gram:x"}, searchTestDefs)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	r := got[0]
	if r.Kind != FilterAttributeRange || r.DefID != searchTestDefs[1].ID || *r.Min != "100" || *r.Max != "500" {
		t.Fatalf("range wrong: %+v", r)
	}
	if got[1].Kind != FilterOptionExact || got[1].Key != "weight_gram" {
		t.Fatalf("unknown key must fall back to option: %+v", got[1])
	}
	lo, _ := ParseAttributeFilters([]string{"weight:..500"}, searchTestDefs)
	if lo[0].Min != nil || *lo[0].Max != "500" {
		t.Fatalf("open lower bound wrong: %+v", lo[0])
	}
	hi, _ := ParseAttributeFilters([]string{"weight:100.."}, searchTestDefs)
	if *hi[0].Min != "100" || hi[0].Max != nil {
		t.Fatalf("open upper bound wrong: %+v", hi[0])
	}
	dec, _ := ParseAttributeFilters([]string{"weight:-1.5..2.25e1"}, searchTestDefs)
	if *dec[0].Min != "-1.5" || *dec[0].Max != "2.25e1" {
		t.Fatalf("decimal/negative bounds wrong: %+v", dec[0])
	}
}

func TestParseAttributeFiltersMalformed(t *testing.T) {
	cases := []struct {
		name string
		in   []string
	}{
		{"missing colon", []string{"color"}},
		{"empty value", []string{"color:"}},
		{"empty key", []string{":red"}},
		{"only dots", []string{"weight:.."}},
		{"non numeric range", []string{"weight:abc..def"}},
		{"range min > max", []string{"weight:500..100"}},
		{"duplicate range", []string{"weight:1..2", "weight:3..4"}},
		{"mixed exact and range", []string{"weight:1..2", "weight:5"}},
		{"range on select attribute", []string{"material:1..2"}},
		{"range on option", []string{"Color:1..2"}},
		{"too long", []string{"color:" + string(make([]byte, 200))}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := ParseAttributeFilters(c.in, searchTestDefs)
			wantCode(t, err, apperr.CodeValidationFailed)
		})
	}
	_, err := ParseAttributeFilters(make([]string, 51), searchTestDefs)
	wantCode(t, err, apperr.CodeValidationFailed)
}

func TestParseSearchSortValidation(t *testing.T) {
	if s, _ := ParseSearchSort("", true, SortNewest); s != SortNewest {
		t.Fatalf("empty sort must default")
	}
	if s, _ := ParseSearchSort(" price_desc ", false, SortNewest); s != SortPriceDesc {
		t.Fatalf("sort must be trimmed and accepted")
	}
	if _, err := ParseSearchSort("relevance", true, SortNewest); err != nil {
		t.Fatalf("search endpoint must accept relevance: %v", err)
	}
	wantCode(t, func() error { _, err := ParseSearchSort("relevance", false, SortNewest); return err }(), apperr.CodeValidationFailed)
	wantCode(t, func() error { _, err := ParseSearchSort("bogus", true, SortNewest); return err }(), apperr.CodeValidationFailed)
	wantCode(t, func() error { _, err := ParseSearchSort("name_page", true, SortNewest); return err }(), apperr.CodeValidationFailed)
}

func TestParsePriceBoundValidation(t *testing.T) {
	v, err := ParsePriceBound("min_price", " 1500 ")
	if err != nil || v == nil || *v != 1500 {
		t.Fatalf("valid bound wrong: %v %v", v, err)
	}
	if v, _ := ParsePriceBound("min_price", ""); v != nil {
		t.Fatalf("empty bound must be nil")
	}
	wantCode(t, func() error { _, err := ParsePriceBound("min_price", "-1"); return err }(), apperr.CodeValidationFailed)
	wantCode(t, func() error { _, err := ParsePriceBound("max_price", "abc"); return err }(), apperr.CodeInvalidFormat)
	wantCode(t, func() error { _, err := ParsePriceBound("max_price", "1.5"); return err }(), apperr.CodeInvalidFormat)
	wantCode(t, func() error { _, err := ParsePriceBound("min_price", "99999999999999999999"); return err }(), apperr.CodeValidationFailed)
	wantCode(t, ValidatePriceRange(ptrInt(2000), ptrInt(1000)), apperr.CodeValidationFailed)
	if err := ValidatePriceRange(ptrInt(1000), ptrInt(1000)); err != nil {
		t.Fatalf("equal bounds must be valid: %v", err)
	}
	if err := ValidatePriceRange(ptrInt(1000), nil); err != nil {
		t.Fatalf("one-sided range must be valid: %v", err)
	}
}

func ptrInt(v int64) *int64 { return &v }

func TestSearchCursorV2RoundTripAndLegacyCompat(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	id := ids.New()
	enc := encodeSearchCursor(searchCursor{Sort: string(SortRelevance), Key: "0.6079271", Ts: now.Format(time.RFC3339Nano), ID: id})
	c, err := decodeSearchCursor(enc, SortRelevance)
	if err != nil || c.Key != "0.6079271" || c.ID != id || c.Ts != now.Format(time.RFC3339Nano) {
		t.Fatalf("v2 round trip wrong: %+v %v", c, err)
	}
	wantCode(t, func() error { _, err := decodeSearchCursor(enc, SortPriceAsc); return err }(), apperr.CodeInvalidFormat)
	wantCode(t, func() error { _, err := decodeSearchCursor("v2.not-base64!", SortRelevance); return err }(), apperr.CodeInvalidFormat)

	// 旧版游标（created_at|id）仅 newest/name_page 可用
	legacy := encodeCursor(now, id)
	lc, err := decodeSearchCursor(legacy, SortNewest)
	if err != nil || lc.ID != id || lc.Sort != string(SortNewest) {
		t.Fatalf("legacy cursor must decode for newest: %+v %v", lc, err)
	}
	if _, err := decodeSearchCursor(legacy, SortNamePage); err != nil {
		t.Fatalf("legacy cursor must decode for name_page: %v", err)
	}
	wantCode(t, func() error { _, err := decodeSearchCursor(legacy, SortPriceAsc); return err }(), apperr.CodeInvalidFormat)
	wantCode(t, func() error { _, err := decodeSearchCursor("garbage", SortNewest); return err }(), apperr.CodeInvalidFormat)
}

func TestEscapeLike(t *testing.T) {
	if got := escapeLike(`50%_off\a`); got != `50\%\_off\\a` {
		t.Fatalf("escapeLike wrong: %s", got)
	}
}
