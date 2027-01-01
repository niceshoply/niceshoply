package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"niceshoply/api/internal/catalog/domain"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/ids"
)

/*
SearchPort 抽象公开商品检索（RFC-2027-001 / REQ-NICESHOPLY-016 / DEBT-M1-008）。

应用层负责解析与校验查询参数（价格区间、attributes 语法、sort、游标格式），
SearchPort 只接收结构化条件并返回命中商品 ID 与下一页游标；当前实现为 PostgreSQL
（search_pg.go：FTS + ILIKE 回退、SKU 价格、属性值表与 SKU 选项快照），后续可替换为外部搜索引擎。
*/

// SearchSort 公开商品列表/搜索的排序方式（取值与契约 sort 枚举一致）。
type SearchSort string

const (
	// SortNewest 默认排序：created_at DESC, id DESC（游标格式与原实现兼容）。
	SortNewest SearchSort = "newest"
	// SortPriceAsc 按商品最低 SKU 价升序（同价按 id 升序）。
	SortPriceAsc SearchSort = "price_asc"
	// SortPriceDesc 按商品最低 SKU 价降序（同价按 id 降序）。
	SortPriceDesc SearchSort = "price_desc"
	// SortNameAsc 按当前语言本地化名称升序（回退链与 domain.PickTranslation 一致）。
	SortNameAsc SearchSort = "name_asc"
	// SortRelevance 关键词相关度（PostgreSQL ts_rank）降序，同分按最新；仅在有关键词时有意义。
	SortRelevance SearchSort = "relevance"
	// SortNamePage 仅供 catalog.search_v2 开关使用：按最新取一页后由应用层按本地化名称升序，且不输出游标。
	SortNamePage SearchSort = "name_page"
)

// AttributeFilterKind 属性/选项过滤类型。
type AttributeFilterKind string

const (
	// FilterAttributeExact 属性定义值精确匹配（catalog.product_attributes.value）。
	FilterAttributeExact AttributeFilterKind = "attribute_exact"
	// FilterAttributeRange number 类型属性的数值区间（闭区间，任一侧可省略）。
	FilterAttributeRange AttributeFilterKind = "attribute_range"
	// FilterOptionExact 商品选项值精确匹配（按 SKU option_values 快照，含自由文本选项）。
	FilterOptionExact AttributeFilterKind = "option_exact"
)

// AttributeFilter 已解析的过滤条件；同 key 的多个精确值合并为一个 OR 条件，不同 key 之间 AND。
type AttributeFilter struct {
	Kind   AttributeFilterKind
	DefID  string   // 属性定义 ID（FilterAttribute* 使用）
	Key    string   // 规范化 key：属性 code 小写 / 选项名称小写
	Values []string // 精确匹配值（OR）
	Min    *string  // 数值区间下界（数值文本）
	Max    *string  // 数值区间上界（数值文本）
}

// SearchQuery 结构化检索条件；零值字段表示不过滤。
type SearchQuery struct {
	TenantID   string
	Locale     string
	Keyword    string            // 关键词（FTS + 名称子串回退）
	Collection string            // 分类 handle
	Handle     string            // 商品 handle（别名）精确过滤（RFC-2027-011）
	MinPrice   *int64            // 最小货币单位（含）
	MaxPrice   *int64            // 最小货币单位（含）
	Attributes []AttributeFilter // 已解析的属性/选项过滤
	Sort       SearchSort
	Limit      int
	Cursor     string
}

// SearchPage 检索结果页：命中商品 ID（有序）与下一页游标（空串表示没有更多）。
type SearchPage struct {
	IDs  []string
	Next string
}

// SearchPort 公开商品检索端口；实现必须对全部查询带 tenant_id，且只返回 published 商品。
type SearchPort interface {
	Search(ctx context.Context, q SearchQuery) (SearchPage, error)
}

const (
	maxAttributeFilters   = 50  // 与契约 maxItems 一致
	maxAttributeItemRunes = 200 // 与契约 maxLength 一致
	maxAttributeKeyRunes  = 100
)

var (
	// rangeRE 匹配 `<min>..<max>`，任一侧可省略；数值允许符号、小数与科学计数法（PostgreSQL numeric 均可解析）。
	rangeRE = regexp.MustCompile(`^([+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?)?\.\.([+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?)?$`)
)

// ParseSearchSort 校验 sort 取值；空值返回 def。allowRelevance=false（列表接口）时拒绝 relevance。
func ParseSearchSort(raw string, allowRelevance bool, def SearchSort) (SearchSort, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return def, nil
	}
	switch SearchSort(raw) {
	case SortNewest, SortPriceAsc, SortPriceDesc, SortNameAsc:
		return SearchSort(raw), nil
	case SortRelevance:
		if allowRelevance {
			return SortRelevance, nil
		}
	}
	return "", apperr.Validation("sort", "unsupported sort value "+raw)
}

// ParsePriceBound 解析 min_price / max_price：非负整数，最小货币单位（与 Money.amount_minor 一致）。
// 空值返回 nil（不过滤）；非法值返回 400（VALIDATION_INVALID_FORMAT / VALIDATION_FAILED）。
func ParsePriceBound(field, raw string) (*int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		if errors.Is(err, strconv.ErrRange) {
			return nil, apperr.Validation(field, "out of range")
		}
		return nil, apperr.InvalidFormat(field, "must be a non-negative integer in minor units")
	}
	if v < 0 {
		return nil, apperr.Validation(field, "must be >= 0")
	}
	return &v, nil
}

// ValidatePriceRange 校验区间：同时给出时须 min_price <= max_price。
func ValidatePriceRange(min, max *int64) error {
	if min != nil && max != nil && *min > *max {
		return apperr.Validation("max_price", "must be >= min_price")
	}
	return nil
}

// ParseAttributeFilters 解析 attributes 查询参数（`<key>:<value>` 或 `<key>:<min>..<max>`）：
//   - key 不区分大小写；命中属性定义 code 时为属性过滤，否则按商品选项名称过滤（选项名由各商品自由定义，未知 key 不过滤失败而是命中为空）；
//   - 数值区间仅适用于 number 类型属性；同 key 不得混用精确值与区间，也不得重复给出区间；
//   - 同 key 多个精确值合并为 OR；不同 key 之间 AND；
//   - 语法错误返回 400 VALIDATION_FAILED。
func ParseAttributeFilters(raw []string, defs []domain.AttrDefinition) ([]AttributeFilter, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if len(raw) > maxAttributeFilters {
		return nil, apperr.Validation("attributes", "too many attribute filters (max 50)")
	}
	byCode := make(map[string]domain.AttrDefinition, len(defs))
	for _, d := range defs {
		byCode[strings.ToLower(d.Code)] = d
	}
	type slot struct {
		kind   AttributeFilterKind
		defID  string
		values []string
		seen   map[string]bool
		min    *string
		max    *string
	}
	slots := map[string]*slot{}
	var order []string
	for _, item := range raw {
		if n := len([]rune(strings.TrimSpace(item))); n < 3 || n > maxAttributeItemRunes {
			return nil, apperr.Validation("attributes", "each filter must be <key>:<value> with 3..200 characters")
		}
		key, val, ok := strings.Cut(item, ":")
		key, val = strings.TrimSpace(key), strings.TrimSpace(val)
		if !ok || key == "" || val == "" {
			return nil, apperr.Validation("attributes", "each filter must be <key>:<value>")
		}
		if len([]rune(key)) > maxAttributeKeyRunes {
			return nil, apperr.Validation("attributes", "attribute key too long")
		}
		lower := strings.ToLower(key)
		def, isAttr := byCode[lower]
		s, ok := slots[lower]
		if !ok {
			s = &slot{values: []string{}, seen: map[string]bool{}}
			slots[lower] = s
			order = append(order, lower)
		}
		m := rangeRE.FindStringSubmatch(val)
		switch {
		case m == nil && !strings.Contains(val, ".."):
			if s.kind == FilterAttributeRange {
				return nil, apperr.Validation("attributes", "cannot mix range and exact filters for key "+key)
			}
			if isAttr {
				s.kind, s.defID = FilterAttributeExact, def.ID
			} else {
				s.kind = FilterOptionExact
			}
			if !s.seen[val] {
				s.seen[val] = true
				s.values = append(s.values, val)
			}
		case m == nil:
			return nil, apperr.Validation("attributes", "malformed range for key "+key+": expected <min>..<max>")
		case !isAttr || def.Type != "number":
			return nil, apperr.Validation("attributes", "range filter requires a number attribute for key "+key)
		case s.kind != "" && s.kind != FilterAttributeRange:
			return nil, apperr.Validation("attributes", "cannot mix range and exact filters for key "+key)
		case s.min != nil || s.max != nil:
			return nil, apperr.Validation("attributes", "duplicate range filter for key "+key)
		case m[1] == "" && m[2] == "":
			return nil, apperr.Validation("attributes", "range must have at least one bound for key "+key)
		default:
			s.kind, s.defID = FilterAttributeRange, def.ID
			if m[1] != "" {
				s.min = ptr(m[1])
			}
			if m[2] != "" {
				s.max = ptr(m[2])
			}
			if s.min != nil && s.max != nil {
				lo, _ := strconv.ParseFloat(*s.min, 64)
				hi, _ := strconv.ParseFloat(*s.max, 64)
				if lo > hi {
					return nil, apperr.Validation("attributes", "range min must be <= max for key "+key)
				}
			}
		}
	}
	out := make([]AttributeFilter, 0, len(order))
	for _, k := range order {
		s := slots[k]
		out = append(out, AttributeFilter{Kind: s.kind, DefID: s.defID, Key: k, Values: s.values, Min: s.min, Max: s.max})
	}
	return out, nil
}

func ptr(s string) *string { return &s }

// ---------- 游标 ----------

// searchCursorPrefix 新版游标前缀：`v2.` + base64url(JSON)。无前缀的为旧版 created_at|id 游标（仅 newest 可用）。
const searchCursorPrefix = "v2."

type searchCursor struct {
	Sort string `json:"s"`
	Key  string `json:"k,omitempty"` // 排序键：价格（整数文本）/ 名称 / 相关度（real 文本）
	Ts   string `json:"t,omitempty"` // created_at（RFC3339Nano），newest/relevance 使用
	ID   string `json:"id"`
}

func encodeSearchCursor(c searchCursor) string {
	b, _ := json.Marshal(c)
	return searchCursorPrefix + base64.RawURLEncoding.EncodeToString(b)
}

// decodeSearchCursor 解码游标：旧版游标仅 newest/name_page 可用；v2 游标的排序必须与请求排序一致（防止换排序后续页重复/漏项）。
func decodeSearchCursor(raw string, sort SearchSort) (searchCursor, error) {
	invalid := apperr.InvalidFormat("cursor", "cursor does not match the requested sort")
	if !strings.HasPrefix(raw, searchCursorPrefix) {
		t, id, err := decodeCursor(raw)
		if err != nil {
			return searchCursor{}, err
		}
		if sort != SortNewest && sort != SortNamePage {
			return searchCursor{}, invalid
		}
		return searchCursor{Sort: string(SortNewest), Ts: t.UTC().Format(time.RFC3339Nano), ID: id}, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(raw, searchCursorPrefix))
	if err != nil {
		return searchCursor{}, invalid
	}
	var c searchCursor
	if json.Unmarshal(b, &c) != nil || !ids.Valid(c.ID) || c.Sort != string(sort) {
		return searchCursor{}, invalid
	}
	if c.Sort == string(SortRelevance) {
		if _, err := time.Parse(time.RFC3339Nano, c.Ts); err != nil {
			return searchCursor{}, invalid
		}
	}
	return c, nil
}
