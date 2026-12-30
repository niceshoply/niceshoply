// spec: UC-CAT-001, UC-CAT-002
package domain

import (
	"testing"

	"niceshoply/api/internal/platform/apperr"
)

func colorSizeEmbroideryDefs() []OptionDef {
	return []OptionDef{
		{ID: "opt-color", Name: "Color", Type: "select", Values: []OptionValueDef{{ID: "val-black", Value: "Black"}, {ID: "val-white", Value: "White"}}},
		{ID: "opt-size", Name: "Size", Type: "select", Values: []OptionValueDef{{ID: "val-m", Value: "M"}, {ID: "val-l", Value: "L"}}},
		{ID: "opt-emb", Name: "Embroidery", Type: "input"},
	}
}

func TestResolveSelectionsSelectAndFreeText(t *testing.T) {
	defs := colorSizeEmbroideryDefs()
	sel, err := ResolveSelections(defs, []OptionInput{
		{OptionName: "Color", Value: "Black"},
		{OptionName: "Size", Value: "M"},
		{OptionName: "Embroidery", Value: "  Happy Birthday  "},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(sel) != 3 || sel[0].Value != "Black" || sel[0].ValueID == nil || *sel[0].ValueID != "val-black" {
		t.Fatalf("unexpected selection: %+v", sel)
	}
	if sel[2].Value != "Happy Birthday" || sel[2].ValueID != nil {
		t.Fatalf("free-text option must keep trimmed value without value_id: %+v", sel[2])
	}
	// 顺序无关：输入顺序变化不改变结果，也不改变规范键
	selRev, err := ResolveSelections(defs, []OptionInput{
		{OptionName: "Embroidery", Value: "Happy Birthday"},
		{OptionName: "Size", Value: "M"},
		{OptionName: "Color", Value: "Black"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if SelectionsKey(sel) != SelectionsKey(selRev) {
		t.Fatal("selection key must be stable regardless of input order")
	}
}

func TestSelectionsKeyStableAndDistinct(t *testing.T) {
	defs := colorSizeEmbroideryDefs()
	a, _ := ResolveSelections(defs, []OptionInput{{OptionName: "Color", Value: "Black"}, {OptionName: "Size", Value: "M"}, {OptionName: "Embroidery", Value: "A"}})
	b, _ := ResolveSelections(defs, []OptionInput{{OptionName: "Color", Value: "Black"}, {OptionName: "Size", Value: "M"}, {OptionName: "Embroidery", Value: "B"}})
	if SelectionsKey(a) == SelectionsKey(b) {
		t.Fatal("different free-text values must produce different keys")
	}
	if len(SelectionsKey(a)) != 16 {
		t.Fatalf("unexpected key length: %q", SelectionsKey(a))
	}
}

func TestResolveSelectionsRejectsMissingOrInvalid(t *testing.T) {
	defs := colorSizeEmbroideryDefs()
	cases := []struct {
		name   string
		inputs []OptionInput
	}{
		{"missing select", []OptionInput{{OptionName: "Color", Value: "Black"}, {OptionName: "Embroidery", Value: "x"}}},
		{"missing free text", []OptionInput{{OptionName: "Color", Value: "Black"}, {OptionName: "Size", Value: "M"}}},
		{"blank free text", []OptionInput{{OptionName: "Color", Value: "Black"}, {OptionName: "Size", Value: "M"}, {OptionName: "Embroidery", Value: "   "}}},
		{"invalid select value", []OptionInput{{OptionName: "Color", Value: "Red"}, {OptionName: "Size", Value: "M"}, {OptionName: "Embroidery", Value: "x"}}},
		{"unknown option", []OptionInput{{OptionName: "Color", Value: "Black"}, {OptionName: "Size", Value: "M"}, {OptionName: "Embroidery", Value: "x"}, {OptionName: "Gift", Value: "y"}}},
		{"free text value_id", []OptionInput{{OptionName: "Color", Value: "Black"}, {OptionName: "Size", Value: "M"}, {OptionName: "Embroidery", ValueID: "val-black"}}},
	}
	for _, tc := range cases {
		if _, err := ResolveSelections(defs, tc.inputs); err == nil {
			t.Fatalf("%s: expected validation error", tc.name)
		} else if ae := apperr.As(err); ae == nil || ae.Code != apperr.CodeValidationFailed {
			t.Fatalf("%s: expected VALIDATION_FAILED, got %v", tc.name, err)
		}
	}
	// 超长自由文本（>500 字符）拒绝
	long := make([]rune, 501)
	for i := range long {
		long[i] = 'a'
	}
	if _, err := ResolveSelections(defs, []OptionInput{{OptionName: "Color", Value: "Black"}, {OptionName: "Size", Value: "M"}, {OptionName: "Embroidery", Value: string(long)}}); err == nil {
		t.Fatal("overlong free text accepted")
	}
}

func TestResolveSKUSelectionsFreeTextOptional(t *testing.T) {
	defs := colorSizeEmbroideryDefs()
	sel, err := ResolveSKUSelections(defs, []OptionInput{{OptionName: "Color", Value: "Black"}, {OptionName: "Size", Value: "M"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(sel) != 2 {
		t.Fatalf("free-text option should be optional for SKU selection: %+v", sel)
	}
	if _, err := ResolveSKUSelections(defs, []OptionInput{{OptionName: "Color", Value: "Black"}}); err == nil {
		t.Fatal("missing select option must fail for SKU selection")
	}
}

func TestValidHandleAndAttributeValue(t *testing.T) {
	if !ValidHandle("classic-tee") || !ValidHandle("tshirt-2026") {
		t.Fatal("valid handle rejected")
	}
	for _, bad := range []string{"", "Classic", "-leading", "trailing-", "with space", "under_score", "中文"} {
		if ValidHandle(bad) {
			t.Fatalf("invalid handle accepted: %q", bad)
		}
	}
	opts := []AttrOption{{Value: "cotton", Label: "Cotton"}, {Value: "wool", Label: "Wool"}}
	// select 类型返回展示标签（display value）用于订单/购物车快照
	if v, err := ValidateAttributeValue("select", opts, "cotton"); err != nil || v != "Cotton" {
		t.Fatalf("valid select value rejected: %v %q", err, v)
	}
	if _, err := ValidateAttributeValue("select", opts, "silk"); err == nil {
		t.Fatal("undefined select value accepted")
	}
	if _, err := ValidateAttributeValue("number", nil, "abc"); err == nil {
		t.Fatal("non-numeric number attribute accepted")
	}
	if _, err := ValidateAttributeValue("text", nil, ""); err == nil {
		t.Fatal("empty text attribute accepted")
	}
}
