// Package app 实现计价域：纯函数计算（行小计/折扣/税/运费/总计/计价版本）。
// 规则：金额全程使用最小单位 int64；混合币种拒绝；客户端传入的价格/优惠一律忽略（UC-CART-003/004）。
package app

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/money"
)

// LineInput 计价行输入。
type LineInput struct {
	SkuID          string `json:"sku_id"`
	SkuCode        string `json:"sku_code"`
	ProductName    string `json:"product_name"`
	Quantity       int    `json:"quantity"`
	UnitPriceMinor int64  `json:"unit_price_minor"`
	Currency       string `json:"currency"`
	OptionsKey     string `json:"options_key,omitempty"`
}

// ShippingOption 可选配送方式。
type ShippingOption struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	AmountMinor int64  `json:"amount_minor"`
}

// CalcInput 计价输入。
type CalcInput struct {
	Lines            []LineInput
	Currency         string
	ShippingOptions  []ShippingOption
	ShippingMethodID string
	TaxRateBps       int
}

// LineResult 计价行结果。
type LineResult struct {
	SkuID          string `json:"sku_id"`
	SkuCode        string `json:"sku_code"`
	ProductName    string `json:"product_name"`
	Quantity       int    `json:"quantity"`
	UnitPriceMinor int64  `json:"unit_price_minor"`
	LineSubtotal   int64  `json:"line_subtotal_minor"`
	DiscountMinor  int64  `json:"discount_minor"`
	TaxMinor       int64  `json:"tax_minor"`
	LineTotalMinor int64  `json:"line_total_minor"`
	Currency       string `json:"currency"`
	OptionsKey     string `json:"options_key,omitempty"`
}

// Result 计价结果。
type Result struct {
	Lines              []LineResult
	Currency           string
	SubtotalMinor      int64
	DiscountTotalMinor int64
	TaxTotalMinor      int64
	ShippingTotalMinor int64
	GrandTotalMinor    int64
	ShippingMethodID   string
	TaxRateBps         int
	PricingVersion     string
}

// Calculate 执行计价。所有金额由服务端根据 SKU 当前价格计算，输入中不包含任何客户端价格/优惠。
func Calculate(in CalcInput) (Result, error) {
	if !money.ValidCurrency(in.Currency) {
		return Result{}, apperr.New(apperr.CodeUnsupportedValue, "unsupported currency "+in.Currency)
	}
	if len(in.Lines) == 0 {
		return Result{}, apperr.Validation("items", "cart is empty")
	}
	if in.TaxRateBps < 0 || in.TaxRateBps > 10000 {
		return Result{}, apperr.New(apperr.CodeOutOfRange, "invalid tax rate")
	}
	res := Result{Currency: in.Currency, TaxRateBps: in.TaxRateBps, Lines: make([]LineResult, 0, len(in.Lines))}
	for _, l := range in.Lines {
		if l.Currency != in.Currency {
			return Result{}, apperr.New(apperr.CodePriceChanged, "cart contains mixed currencies")
		}
		if l.Quantity <= 0 {
			return Result{}, apperr.Validation("items", "quantity must be positive")
		}
		if l.UnitPriceMinor < 0 {
			return Result{}, apperr.Validation("items", "unit price must not be negative")
		}
		lineSubtotal := l.UnitPriceMinor * int64(l.Quantity)
		discount := int64(0)
		tax := money.Money{AmountMinor: lineSubtotal - discount, Currency: in.Currency}.PercentBps(in.TaxRateBps).AmountMinor
		lineTotal := lineSubtotal - discount + tax
		res.Lines = append(res.Lines, LineResult{
			SkuID: l.SkuID, SkuCode: l.SkuCode, ProductName: l.ProductName, Quantity: l.Quantity,
			UnitPriceMinor: l.UnitPriceMinor, LineSubtotal: lineSubtotal, DiscountMinor: discount,
			TaxMinor: tax, LineTotalMinor: lineTotal, Currency: in.Currency, OptionsKey: l.OptionsKey,
		})
		res.SubtotalMinor += lineSubtotal
		res.DiscountTotalMinor += discount
		res.TaxTotalMinor += tax
	}
	// 运费：仅从服务端配置的配送方式中选择
	if len(in.ShippingOptions) > 0 {
		selected := in.ShippingOptions[0]
		if in.ShippingMethodID != "" {
			found := false
			for _, o := range in.ShippingOptions {
				if o.ID == in.ShippingMethodID {
					selected = o
					found = true
					break
				}
			}
			if !found {
				return Result{}, apperr.New(apperr.CodeUnsupportedValue, "unsupported shipping_method_id")
			}
		}
		res.ShippingMethodID = selected.ID
		res.ShippingTotalMinor = selected.AmountMinor
	}
	res.GrandTotalMinor = res.SubtotalMinor - res.DiscountTotalMinor + res.TaxTotalMinor + res.ShippingTotalMinor
	res.PricingVersion = Version(res)
	return res, nil
}

// Version 计算计价版本（价格/数量/选项/运费/税率任一变化都会改变版本）。
func Version(res Result) string {
	lines := append([]LineResult(nil), res.Lines...)
	sort.Slice(lines, func(i, j int) bool {
		if lines[i].SkuID != lines[j].SkuID {
			return lines[i].SkuID < lines[j].SkuID
		}
		return lines[i].OptionsKey < lines[j].OptionsKey
	})
	var b strings.Builder
	fmt.Fprintf(&b, "v1|%s|tax=%d|ship=%s:%d|", res.Currency, res.TaxRateBps, res.ShippingMethodID, res.ShippingTotalMinor)
	for _, l := range lines {
		fmt.Fprintf(&b, "%s:%d:%d:%s;", l.SkuID, l.UnitPriceMinor, l.Quantity, l.OptionsKey)
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:12])
}

// PriceChanged 比较当前计价与参考行价格（购物车快照），返回是否发生变化。
func PriceChanged(res Result, refs map[string]int64) bool {
	for _, l := range res.Lines {
		key := l.SkuID + "|" + l.OptionsKey
		if ref, ok := refs[key]; ok && ref != l.UnitPriceMinor {
			return true
		}
	}
	return false
}
