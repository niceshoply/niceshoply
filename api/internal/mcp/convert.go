package mcp

// 本文件为 MCP 工具输出转换：把各模块 app 服务返回的结构转换为生成契约模型
// gen/contracts/adminapi（与既有管理端 REST 响应 JSON 逐字段一致），避免跨模块导入各模块的 http 包。
// 转换逻辑与 orders/http、catalog/http、inventory/http、platform/httpapi 中的管理端输出转换保持一致。

import (
	"encoding/json"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	catalogapp "niceshoply/api/internal/catalog/app"
	adm "niceshoply/api/internal/gen/contracts/adminapi"
	inventoryapp "niceshoply/api/internal/inventory/app"
	ordersapp "niceshoply/api/internal/orders/app"
	paymentapp "niceshoply/api/internal/payment/app"
	"niceshoply/api/internal/platform/httpx"
)

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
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

// optSel 为订单项选项快照 JSONB 的元素（与 orders/http 的解析结构一致）。
type optSel struct {
	OptionID   string  `json:"option_id"`
	OptionName string  `json:"option_name"`
	Value      string  `json:"value"`
	ValueID    *string `json:"value_id,omitempty"`
}

func admOptions(raw []byte) []adm.OptionValueRef {
	var sel []optSel
	_ = json.Unmarshal(raw, &sel)
	out := make([]adm.OptionValueRef, 0, len(sel))
	for _, s := range sel {
		o := adm.OptionValueRef{OptionName: s.OptionName, Value: s.Value}
		if s.OptionID != "" {
			u := httpx.ToUUID(s.OptionID)
			o.OptionId = &u
		}
		if s.ValueID != nil && *s.ValueID != "" {
			u := httpx.ToUUID(*s.ValueID)
			o.ValueId = &u
		}
		out = append(out, o)
	}
	return out
}

func admAddress(a ordersapp.Address) adm.Address {
	return adm.Address{
		Id: openapi_types.UUID{}, RecipientName: a.RecipientName, Line1: a.Line1, Line2: strPtr(a.Line2),
		City: a.City, Province: strPtr(a.Province), PostalCode: strPtr(a.PostalCode), Phone: strPtr(a.Phone), CountryCode: a.CountryCode,
	}
}

// admRefund 转换退款单为管理端模型（与 orders/http.AdmRefund 一致）。
func admRefund(r *paymentapp.Refund) adm.Refund {
	out := adm.Refund{
		Id: httpx.ToUUID(r.ID), RefundNumber: r.RefundNumber, OrderId: httpx.ToUUID(r.OrderID), PaymentId: httpx.ToUUID(r.PaymentID),
		Status: adm.RefundRecordStatus(r.Status), Amount: adm.Money{AmountMinor: r.AmountMinor, Currency: r.Currency},
		Reason: r.Reason, FailureReason: r.FailureReason, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, SucceededAt: r.SucceededAt,
	}
	if len(r.Allocations) > 0 {
		allocs := make([]struct {
			Amount      adm.Money          `json:"amount"`
			OrderItemId openapi_types.UUID `json:"order_item_id"`
		}, 0, len(r.Allocations))
		for _, a := range r.Allocations {
			allocs = append(allocs, struct {
				Amount      adm.Money          `json:"amount"`
				OrderItemId openapi_types.UUID `json:"order_item_id"`
			}{Amount: adm.Money{AmountMinor: a.AmountMinor, Currency: r.Currency}, OrderItemId: httpx.ToUUID(a.OrderItemID)})
		}
		out.Allocations = &allocs
	}
	return out
}

// adminOrder 转换订单为管理端模型（与 orders/http.AdminOrder 一致；不返回 tenant_id）。
func adminOrder(o *ordersapp.Order) adm.AdminOrder {
	items := make([]adm.AdminOrderItem, 0, len(o.Items))
	for _, it := range o.Items {
		var attrs *[]struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		}
		if len(it.Attributes) > 0 {
			list := make([]struct {
				Name  string `json:"name"`
				Value string `json:"value"`
			}, 0, len(it.Attributes))
			for _, a := range it.Attributes {
				list = append(list, struct {
					Name  string `json:"name"`
					Value string `json:"value"`
				}{Name: a.Name, Value: a.Value})
			}
			attrs = &list
		}
		items = append(items, adm.AdminOrderItem{
			Id: httpx.ToUUID(it.ID), SkuId: httpx.ToUUID(it.SkuID), ProductId: httpx.ToUUID(it.ProductID),
			ProductName: it.ProductName, SkuCode: it.SkuCode, Quantity: it.Quantity,
			UnitPrice:     adm.Money{AmountMinor: it.UnitPriceMinor, Currency: it.Currency},
			LineSubtotal:  adm.Money{AmountMinor: it.LineSubtotalMinor, Currency: it.Currency},
			DiscountTotal: adm.Money{AmountMinor: it.DiscountMinor, Currency: it.Currency},
			TaxTotal:      adm.Money{AmountMinor: it.TaxMinor, Currency: it.Currency},
			LineTotal:     adm.Money{AmountMinor: it.LineTotalMinor, Currency: it.Currency},
			Options:       admOptions(it.OptionsJSON), Attributes: attrs,
		})
	}
	payments := make([]adm.PaymentSummary, 0, len(o.Payments))
	for _, p := range o.Payments {
		payments = append(payments, adm.PaymentSummary{
			Id: httpx.ToUUID(p.ID), Provider: p.Provider, Status: adm.PaymentSummaryStatus(p.Status),
			Amount: adm.Money{AmountMinor: p.AmountMinor, Currency: p.Currency}, ExternalTxnId: p.ExternalTxnID,
			SucceededAt: p.SucceededAt, CreatedAt: p.CreatedAt,
		})
	}
	refunds := make([]adm.Refund, 0, len(o.Refunds))
	for i := range o.Refunds {
		r := o.Refunds[i]
		ref := adm.Refund{
			Id: httpx.ToUUID(r.ID), RefundNumber: r.RefundNumber, OrderId: httpx.ToUUID(r.OrderID), PaymentId: httpx.ToUUID(r.PaymentID),
			Status: adm.RefundRecordStatus(r.Status), Amount: adm.Money{AmountMinor: r.AmountMinor, Currency: r.Currency},
			Reason: r.Reason, FailureReason: r.FailureReason, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, SucceededAt: r.SucceededAt,
		}
		if len(r.Allocations) > 0 {
			allocs := make([]struct {
				Amount      adm.Money          `json:"amount"`
				OrderItemId openapi_types.UUID `json:"order_item_id"`
			}, 0, len(r.Allocations))
			for _, a := range r.Allocations {
				allocs = append(allocs, struct {
					Amount      adm.Money          `json:"amount"`
					OrderItemId openapi_types.UUID `json:"order_item_id"`
				}{Amount: adm.Money{AmountMinor: a.AmountMinor, Currency: r.Currency}, OrderItemId: httpx.ToUUID(a.OrderItemID)})
			}
			ref.Allocations = &allocs
		}
		refunds = append(refunds, ref)
	}
	history := make([]adm.StatusHistoryEntry, 0, len(o.History))
	for _, h := range o.History {
		history = append(history, adm.StatusHistoryEntry{
			Field: adm.StatusHistoryField(h.Field), From: h.From, To: h.To, Reason: strPtr(h.Reason), ChangedBy: h.ChangedBy, ChangedAt: h.ChangedAt,
		})
	}
	shipments := make([]adm.Shipment, 0, len(o.Shipments))
	for _, sh := range o.Shipments {
		shipments = append(shipments, adm.Shipment{Id: httpx.ToUUID(sh.ID), Carrier: sh.Carrier, TrackingNumber: sh.TrackingNumber, ShippedAt: sh.ShippedAt})
	}
	out := adm.AdminOrder{
		Id: httpx.ToUUID(o.ID), OrderNumber: o.OrderNumber, Email: openapi_types.Email(o.Email),
		Status: adm.OrderStatus(o.Status), PaymentStatus: adm.PaymentStatus(o.PaymentStatus),
		FulfillmentStatus: adm.FulfillmentStatus(o.FulfillmentStatus), RefundStatus: adm.RefundStatus(o.RefundStatus),
		Currency: o.Currency, Subtotal: adm.Money{AmountMinor: o.SubtotalMinor, Currency: o.Currency},
		DiscountTotal:   adm.Money{AmountMinor: o.DiscountTotalMinor, Currency: o.Currency},
		TaxTotal:        adm.Money{AmountMinor: o.TaxTotalMinor, Currency: o.Currency},
		ShippingTotal:   adm.Money{AmountMinor: o.ShippingTotalMinor, Currency: o.Currency},
		GrandTotal:      adm.Money{AmountMinor: o.GrandTotalMinor, Currency: o.Currency},
		ShippingAddress: admAddress(o.ShippingAddress), ShippingMethodId: o.ShippingMethodID,
		Items: items, Payments: payments, Refunds: refunds, StatusHistory: history, Shipments: &shipments,
		PaidAt: o.PaidAt, FulfilledAt: o.FulfilledAt, CompletedAt: o.CompletedAt, CancelledAt: o.CancelledAt,
		CreatedAt: o.CreatedAt, UpdatedAt: o.UpdatedAt, Version: o.Version,
	}
	if o.CustomerID != nil && *o.CustomerID != "" {
		u := httpx.ToUUID(*o.CustomerID)
		out.CustomerId = &u
	}
	if o.BillingAddress != nil {
		b := admAddress(*o.BillingAddress)
		out.BillingAddress = &b
	}
	return out
}

// admOptionRefs 转换 SKU 选项选择为管理端选项引用（与 catalog/http.admOptionRefs 一致）。
func admOptionRefs(sel []catalogapp.Selection) []adm.OptionValueRef {
	out := make([]adm.OptionValueRef, 0, len(sel))
	for _, s := range sel {
		out = append(out, adm.OptionValueRef{
			OptionId: optUUIDVal(s.OptionID), OptionName: s.OptionName, Value: s.Value, ValueId: optUUID(s.ValueID),
		})
	}
	return out
}

// admProduct 转换商品为管理端模型（与 catalog/http.admProduct 一致）。
func admProduct(p catalogapp.Product, avail map[string]int64) adm.AdminProduct {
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

// admInventoryLevel 转换库存行为管理端模型（与 inventory/http.levelToAdmin 一致）。
func admInventoryLevel(r inventoryapp.LevelRow) adm.InventoryLevel {
	return adm.InventoryLevel{
		SkuId: httpx.ToUUID(r.SkuID), SkuCode: r.SkuCode, WarehouseId: r.WarehouseID,
		OnHand: r.OnHand, Reserved: r.Reserved, Available: r.OnHand - r.Reserved, UpdatedAt: r.UpdatedAt,
	}
}

// auditLogRow 为审计日志查询的一行（时间与模型一并保留，用于游标编码）。
type auditLogRow struct {
	item      adm.AuditLog
	createdAt time.Time
}
