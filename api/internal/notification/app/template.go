// 邮件模板渲染：主题用 text/template（纯文本头，仅做 CR/LF 防注入），正文用 html/template 转义用户数据。
package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	htmpl "html/template"
	txtpl "text/template"
)

// templateData 邮件渲染数据。
type templateData struct {
	Reference      string // 订单号；无订单号的事件回退为 order_id
	OrderID        string
	Amount         string // 已格式化的金额（最小单位 → 主币单位 + 币种）
	Carrier        string
	TrackingNumber string
	PaymentID      string
	RefundID       string
}

// mailTemplate 单类邮件的主题与正文模板。
type mailTemplate struct {
	key     string
	subject *txtpl.Template
	body    *htmpl.Template
}

var mailTemplates = map[string]*mailTemplate{
	"order_confirmation": {
		key:     "order_confirmation",
		subject: txtpl.Must(txtpl.New("order_confirmation_subject").Parse("Order confirmation {{.Reference}}")),
		body: htmpl.Must(htmpl.New("order_confirmation_body").Parse(
			"Thank you for your order {{.Reference}}.\n\nOrder total: {{.Amount}}\n")),
	},
	"payment_confirmation": {
		key:     "payment_confirmation",
		subject: txtpl.Must(txtpl.New("payment_confirmation_subject").Parse("Payment received for order {{.Reference}}")),
		body: htmpl.Must(htmpl.New("payment_confirmation_body").Parse(
			"We received your payment of {{.Amount}} for order {{.Reference}}.\n\nThank you for shopping with us.\n")),
	},
	"shipment_confirmation": {
		key:     "shipment_confirmation",
		subject: txtpl.Must(txtpl.New("shipment_confirmation_subject").Parse("Your order {{.Reference}} has shipped")),
		body: htmpl.Must(htmpl.New("shipment_confirmation_body").Parse(
			"Good news! Your order {{.Reference}} has shipped.\n\nCarrier: {{.Carrier}}\nTracking number: {{.TrackingNumber}}\n")),
	},
	"refund_confirmation": {
		key:     "refund_confirmation",
		subject: txtpl.Must(txtpl.New("refund_confirmation_subject").Parse("Refund processed for order {{.Reference}}")),
		body: htmpl.Must(htmpl.New("refund_confirmation_body").Parse(
			"We have processed a refund of {{.Amount}} for order {{.Reference}}.\n")),
	},
}

// templateForEvent 返回事件类型对应的邮件模板键；不消费的事件返回空串。
func templateForEvent(eventType string) string {
	switch eventType {
	case "order.created":
		return "order_confirmation"
	case "order.paid":
		return "payment_confirmation"
	case "order.fulfillment_shipped":
		return "shipment_confirmation"
	case "refund.succeeded":
		return "refund_confirmation"
	default:
		return ""
	}
}

// render 渲染指定事件的邮件主题与正文。模板固定，字段缺失时按空串容错。
func render(eventType string, payload map[string]any) (subject, body string, err error) {
	key := templateForEvent(eventType)
	tpl, ok := mailTemplates[key]
	if !ok {
		return "", "", fmt.Errorf("notification: unknown template for event %q", eventType)
	}
	data := buildTemplateData(eventType, payload)
	var sb bytes.Buffer
	if err := tpl.subject.Execute(&sb, data); err != nil {
		return "", "", err
	}
	subject = sanitizeHeader(sb.String())
	var bb bytes.Buffer
	if err := tpl.body.Execute(&bb, data); err != nil {
		return "", "", err
	}
	return subject, bb.String(), nil
}

// buildTemplateData 从事件 payload 提取渲染数据。
func buildTemplateData(eventType string, payload map[string]any) templateData {
	orderID := strVal(payload["order_id"])
	reference := strVal(payload["order_number"])
	if reference == "" {
		reference = orderID
	}
	d := templateData{Reference: reference, OrderID: orderID}
	switch eventType {
	case "order.created":
		d.Amount = formatMoneyFromMoney(payload["total"])
	case "order.paid":
		d.Amount = formatMoneyFromMoney(payload["paid_amount"])
		d.PaymentID = strVal(payload["payment_id"])
	case "order.fulfillment_shipped":
		d.Carrier = strVal(payload["carrier"])
		d.TrackingNumber = strVal(payload["tracking_number"])
	case "refund.succeeded":
		d.Amount = formatMoneyFromMoney(payload["amount"])
		d.RefundID = strVal(payload["refund_id"])
		d.PaymentID = strVal(payload["payment_id"])
	}
	return d
}

// formatMoneyFromMoney 从 payload 中的 money 对象（amount_minor + currency）格式化金额。
func formatMoneyFromMoney(v any) string {
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	return formatMoney(int64Val(m["amount_minor"]), strVal(m["currency"]))
}

// formatMoney 将最小货币单位整数格式化为可读金额（2 位小数，JPY 0 位）。
func formatMoney(amountMinor int64, currency string) string {
	currency = strings.ToUpper(strings.TrimSpace(currency))
	decimals := 2
	if currency == "JPY" {
		decimals = 0
	}
	negative := amountMinor < 0
	v := amountMinor
	if negative {
		v = -v
	}
	pow := int64(1)
	for i := 0; i < decimals; i++ {
		pow *= 10
	}
	out := strconv.FormatInt(v/pow, 10)
	if decimals > 0 {
		out += fmt.Sprintf(".%0*d", decimals, v%pow)
	}
	if negative {
		out = "-" + out
	}
	if currency != "" {
		out += " " + currency
	}
	return out
}

// sanitizeHeader 去除 CR/LF，防止邮件头注入。
func sanitizeHeader(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return s
}

// strVal 从容错地把 any 转为字符串。
func strVal(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case nil:
		return ""
	default:
		return fmt.Sprint(x)
	}
}

// int64Val 从容错地把 any 转为 int64（兼容 JSON 反序列化后的 float64 / json.Number）。
func int64Val(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case int64:
		return x
	case int:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	case string:
		n, _ := strconv.ParseInt(x, 10, 64)
		return n
	default:
		return 0
	}
}
