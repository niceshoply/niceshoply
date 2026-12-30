// spec: UC-CART-002, UC-CART-003, UC-CART-004
package app

import (
	"testing"

	"niceshoply/api/internal/platform/apperr"
)

func baseCalcInput() CalcInput {
	return CalcInput{
		Currency:        "USD",
		ShippingOptions: []ShippingOption{{ID: "standard", Label: "Standard", AmountMinor: 500}, {ID: "express", Label: "Express", AmountMinor: 1500}},
		TaxRateBps:      0,
		Lines: []LineInput{
			{SkuID: "sku-1", SkuCode: "TEE-BLK-M", Quantity: 3, UnitPriceMinor: 1999, Currency: "USD", OptionsKey: "k1"},
		},
	}
}

func TestCalculateTotalsWithTaxAndShipping(t *testing.T) {
	in := baseCalcInput()
	in.ShippingMethodID = "standard"
	res, err := Calculate(in)
	if err != nil {
		t.Fatal(err)
	}
	if res.SubtotalMinor != 5997 || res.ShippingTotalMinor != 500 || res.GrandTotalMinor != 6497 {
		t.Fatalf("unexpected totals: %+v", res)
	}
	if res.PricingVersion == "" || res.Lines[0].LineTotalMinor != 5997 {
		t.Fatalf("missing pricing version or line total: %+v", res)
	}
	// 税率（10%）四舍五入：5997 * 1000bps = 599.7 → 600
	in.TaxRateBps = 1000
	res2, err := Calculate(in)
	if err != nil {
		t.Fatal(err)
	}
	if res2.TaxTotalMinor != 600 || res2.GrandTotalMinor != 7097 {
		t.Fatalf("tax totals wrong: %+v", res2)
	}
	if res2.PricingVersion == res.PricingVersion {
		t.Fatal("pricing version must change when tax rate changes")
	}
}

// 客户端篡改价格/运费不被采信：金额只能来自服务端 SKU 行输入，运费只能选服务端配置项。
func TestCalculateRejectsUnsupportedShippingMethod(t *testing.T) {
	in := baseCalcInput()
	in.ShippingMethodID = "free-hack"
	_, err := Calculate(in)
	if err == nil {
		t.Fatal("unsupported shipping method accepted")
	}
	ae := apperr.As(err)
	if ae == nil || ae.Code != apperr.CodeUnsupportedValue {
		t.Fatalf("expected VALIDATION_UNSUPPORTED_VALUE, got %v", err)
	}
	// 默认（未指定）选择服务端第一个选项，运费不可为客户端任意值
	in.ShippingMethodID = ""
	res, err := Calculate(in)
	if err != nil {
		t.Fatal(err)
	}
	if res.ShippingTotalMinor != 500 || res.ShippingMethodID != "standard" {
		t.Fatalf("default shipping not server-side: %+v", res)
	}
}

func TestCalculateRejectsMixedCurrencies(t *testing.T) {
	in := baseCalcInput()
	in.Lines = append(in.Lines, LineInput{SkuID: "sku-2", Quantity: 1, UnitPriceMinor: 1000, Currency: "EUR"})
	_, err := Calculate(in)
	ae := apperr.As(err)
	if ae == nil || ae.Code != apperr.CodePriceChanged {
		t.Fatalf("expected PRICE_CHANGED for mixed currencies, got %v", err)
	}
	// 不支持币种
	in2 := baseCalcInput()
	in2.Currency = "XYZ"
	if _, err := Calculate(in2); err == nil {
		t.Fatal("unsupported currency accepted")
	}
	// 空购物车
	in3 := baseCalcInput()
	in3.Lines = nil
	if _, err := Calculate(in3); err == nil {
		t.Fatal("empty cart accepted")
	}
}

func TestPriceChangedDetectsUnitPriceChange(t *testing.T) {
	in := baseCalcInput()
	res, err := Calculate(in)
	if err != nil {
		t.Fatal(err)
	}
	if PriceChanged(res, map[string]int64{"sku-1|k1": 1999}) {
		t.Fatal("unchanged price reported as changed")
	}
	if !PriceChanged(res, map[string]int64{"sku-1|k1": 1799}) {
		t.Fatal("price change not detected")
	}
	// 改价后版本号变化（下单时用于冲突检测）
	in.Lines[0].UnitPriceMinor = 2199
	res2, _ := Calculate(in)
	if res2.PricingVersion == res.PricingVersion {
		t.Fatal("pricing version must change when unit price changes")
	}
}
