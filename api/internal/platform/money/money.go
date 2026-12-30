// Package money 提供最小货币单位整数（int64）金额运算；金额禁止使用浮点。
package money

import "fmt"

// Money 金额：最小单位整数 + ISO 4217 三位币种。
type Money struct {
	AmountMinor int64  `json:"amount_minor"`
	Currency    string `json:"currency"`
}

// ValidCurrency 校验 ISO 币种代码（仅三位大写字母，首期支持集见 SUPPORTED）。
func ValidCurrency(c string) bool {
	_, ok := Supported[c]
	return ok
}

// Supported 首期支持的币种。
var Supported = map[string]bool{"USD": true, "EUR": true, "GBP": true, "CNY": true, "JPY": true, "CAD": true, "AUD": true}

// New 创建金额。
func New(amount int64, currency string) Money { return Money{AmountMinor: amount, Currency: currency} }

// Add 同币种相加。
func (m Money) Add(o Money) (Money, error) {
	if m.Currency != o.Currency {
		return Money{}, fmt.Errorf("currency mismatch: %s vs %s", m.Currency, o.Currency)
	}
	return Money{AmountMinor: m.AmountMinor + o.AmountMinor, Currency: m.Currency}, nil
}

// Sub 同币种相减。
func (m Money) Sub(o Money) (Money, error) {
	if m.Currency != o.Currency {
		return Money{}, fmt.Errorf("currency mismatch: %s vs %s", m.Currency, o.Currency)
	}
	return Money{AmountMinor: m.AmountMinor - o.AmountMinor, Currency: m.Currency}, nil
}

// Mul 乘以整数数量（数量必须 ≥ 0）。
func (m Money) Mul(q int) Money {
	if q < 0 {
		q = 0
	}
	return Money{AmountMinor: m.AmountMinor * int64(q), Currency: m.Currency}
}

// PercentBps 按基点（万分之一）四舍五入取整计算税额。
func (m Money) PercentBps(bps int) Money {
	if bps <= 0 || m.AmountMinor <= 0 {
		return Money{AmountMinor: 0, Currency: m.Currency}
	}
	num := m.AmountMinor*int64(bps) + 5000
	return Money{AmountMinor: num / 10000, Currency: m.Currency}
}

// Zero 返回同币种零值。
func (m Money) Zero() Money { return Money{AmountMinor: 0, Currency: m.Currency} }
