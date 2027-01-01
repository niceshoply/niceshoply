package app

import (
	"context"
	"strings"

	"niceshoply/api/internal/catalog/domain"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/tenant"
)

// 类型别名：供其他模块通过 catalog/app 使用，避免跨模块直接导入 domain。
type OptionSelectionInput = domain.OptionInput

// AttrOption 属性定义可选值（供 cmd/seed 等装配层使用，不直接导入 domain）。
type AttrOption = domain.AttrOption
type Selection = domain.Selection
type OptionDef = domain.OptionDef

// Product / SKU 别名：供管理端 MCP（api/internal/mcp）等跨模块消费者通过 catalog/app 使用
// 管理端商品查询/上下架服务的返回类型，避免跨模块直接导入 catalog/domain。
type Product = domain.Product
type SKU = domain.SKU

// SelectionsKey 计算选项选择规范化键。
func SelectionsKey(sel []Selection) string { return domain.SelectionsKey(sel) }

// ResolvedSKU 已解析选项的 SKU（供购物车/结算使用）。
type ResolvedSKU struct {
	SKU          domain.SKU
	ProductID    string
	ProductName  string
	ProductImage *string
}

// ResolveSKU 读取已发布商品的 SKU 并按商品选项定义解析选择（含自由文本选项校验）。
func (s *Service) ResolveSKU(ctx context.Context, skuID string, inputs []OptionSelectionInput, locale string) (*ResolvedSKU, error) {
	tenantID := tenant.FromContext(ctx)
	sku, err := scanSKU(s.D.Q(ctx).QueryRow(ctx, `
		SELECT `+skuCols+` FROM catalog.skus WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, skuID))
	if err != nil {
		if db.IsNoRows(err) {
			return nil, apperr.NotFound("sku not found")
		}
		return nil, err
	}
	var status string
	if err := s.D.Q(ctx).QueryRow(ctx, `SELECT status FROM catalog.products WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, sku.ProductID).Scan(&status); err != nil {
		return nil, err
	}
	if status != "published" {
		return nil, apperr.NotFound("sku not found")
	}
	defs, err := s.loadOptions(ctx, sku.ProductID)
	if err != nil {
		return nil, err
	}
	// 选择型选项（select）由 SKU 决定：无需客户端传入；如传入则必须与该 SKU 一致。
	// 自由文本选项（input/textarea）必须由客户端显式提供。
	byOpt := map[string]domain.Selection{}
	for _, s := range sku.OptionValues {
		byOpt[s.OptionID] = s
	}
	sel := make([]domain.Selection, 0, len(defs))
	used := make([]bool, len(inputs))
	for _, def := range defs {
		idx := -1
		for i, in := range inputs {
			if in.OptionID == def.ID || (in.OptionID == "" && in.OptionName != "" && strings.EqualFold(in.OptionName, def.Name)) {
				idx = i
				break
			}
		}
		if def.Type == "select" {
			stored, ok := byOpt[def.ID]
			if !ok {
				return nil, apperr.New(apperr.CodeConflictState, "sku option data is incomplete")
			}
			if idx >= 0 {
				used[idx] = true
				in := inputs[idx]
				match := false
				if in.ValueID != "" && stored.ValueID != nil && in.ValueID == *stored.ValueID {
					match = true
				} else if in.ValueID == "" && in.Value != "" && in.Value == stored.Value {
					match = true
				}
				if !match {
					return nil, apperr.Validation("options", "option \""+def.Name+"\" is determined by the selected sku")
				}
			}
			sel = append(sel, stored)
			continue
		}
		if idx < 0 {
			return nil, apperr.Validation("options", "missing option \""+def.Name+"\"")
		}
		used[idx] = true
		in := inputs[idx]
		if in.ValueID != "" {
			return nil, apperr.Validation("options", "option \""+def.Name+"\" is free text and does not accept value_id")
		}
		v := strings.TrimSpace(in.Value)
		maxLen := 500
		if def.Type == "textarea" {
			maxLen = 2000
		}
		if v == "" {
			return nil, apperr.Validation("options", "option \""+def.Name+"\" requires a value")
		}
		if len([]rune(v)) > maxLen {
			return nil, apperr.Validation("options", "option \""+def.Name+"\" exceeds maximum length")
		}
		sel = append(sel, domain.Selection{OptionID: def.ID, OptionName: def.Name, Value: v})
	}
	for i, u := range used {
		if !u {
			return nil, apperr.Validation("options", "unknown option \""+inputs[i].OptionID+inputs[i].OptionName+"\"")
		}
	}
	sku.OptionValues = sel
	ts, err := s.loadTranslations(ctx, sku.ProductID)
	if err != nil {
		return nil, err
	}
	imgs, err := s.loadImages(ctx, sku.ProductID)
	if err != nil {
		return nil, err
	}
	var img *string
	if len(imgs) > 0 {
		u := imgs[0].URL
		img = &u
	}
	if sku.ImageURL != nil && *sku.ImageURL != "" {
		img = sku.ImageURL
	}
	return &ResolvedSKU{SKU: *sku, ProductID: sku.ProductID, ProductName: domain.PickTranslation(ts, locale).Name, ProductImage: img}, nil
}

// ProductHandle 返回商品 handle。
func (s *Service) ProductHandle(ctx context.Context, productID string) (string, error) {
	tenantID := tenant.FromContext(ctx)
	var h string
	if err := s.D.Q(ctx).QueryRow(ctx, `SELECT handle FROM catalog.products WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, productID).Scan(&h); err != nil {
		return "", err
	}
	return h, nil
}

// SKUOptionDefs 读取商品选项定义（供购物车解析可选值）。
func (s *Service) SKUOptionDefs(ctx context.Context, productID string) ([]domain.OptionDef, error) {
	return s.loadOptions(ctx, productID)
}
