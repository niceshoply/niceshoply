// Package domain 定义商品目录域纯规则：选项解析（含自由文本选项）、SKU 组合校验、属性值校验、slug 规则。
package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/money"
)

var (
	handleRE  = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
	skuCodeRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{1,63}$`)
	codeRE    = regexp.MustCompile(`^[a-z][a-z0-9_]{1,49}$`)
	localeRE  = regexp.MustCompile(`^[a-z]{2}(?:-[A-Za-z]{2,8})?$`)
	dateRE    = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
)

// ValidHandle 校验 slug/handle（小写字母数字与连字符）。
func ValidHandle(h string) bool { return len(h) >= 1 && len(h) <= 120 && handleRE.MatchString(h) }

// ValidSKUCode 校验 SKU 编码。
func ValidSKUCode(c string) bool { return skuCodeRE.MatchString(c) }

// ValidCode 校验属性定义 code。
func ValidCode(c string) bool { return codeRE.MatchString(c) }

// ValidLocale 校验语言标签（BCP47 简化）。
func ValidLocale(l string) bool { return localeRE.MatchString(l) }

// ---------- 实体 ----------

// OptionValueDef 选项值。
type OptionValueDef struct {
	ID       string `json:"id"`
	Value    string `json:"value"`
	Position int    `json:"position"`
}

// OptionDef 选项定义。
type OptionDef struct {
	ID       string           `json:"id"`
	Name     string           `json:"name"`
	Type     string           `json:"type"` // select | input | textarea
	Position int              `json:"position"`
	Values   []OptionValueDef `json:"values"`
}

// Selection 已解析的选项选择（进入购物车/订单快照）。ValueID 仅 select 选项有值。
type Selection struct {
	OptionID   string  `json:"option_id"`
	OptionName string  `json:"option_name"`
	Value      string  `json:"value"`
	ValueID    *string `json:"value_id,omitempty"`
}

// OptionInput 选项选择输入（ID 或 Name 定位选项；ValueID 或 Value 定位取值）。
type OptionInput struct {
	OptionID   string
	OptionName string
	ValueID    string
	Value      string
}

// ResolveSelections 按商品选项定义解析输入：
//   - select：必须命中已定义值（ValueID 优先，否则按 Value 精确匹配），禁止自由输入；
//   - input/textarea：自由文本，去首尾空白后非空且不超长（500/2000 字符）；
//   - 未知选项或缺失必选选项返回 VALIDATION_FAILED。
func ResolveSelections(defs []OptionDef, inputs []OptionInput) ([]Selection, error) {
	if len(defs) == 0 {
		if len(inputs) > 0 {
			return nil, apperr.Validation("options", "product has no options")
		}
		return []Selection{}, nil
	}
	used := make([]bool, len(inputs))
	out := make([]Selection, 0, len(defs))
	for _, def := range defs {
		idx := -1
		for i, in := range inputs {
			if used[i] {
				continue
			}
			if in.OptionID != "" && in.OptionID == def.ID {
				idx = i
				break
			}
			if in.OptionID == "" && in.OptionName != "" && strings.EqualFold(in.OptionName, def.Name) {
				idx = i
				break
			}
		}
		if idx < 0 {
			return nil, apperr.Validation("options", fmt.Sprintf("missing option %q", def.Name))
		}
		used[idx] = true
		in := inputs[idx]
		switch def.Type {
		case "select":
			var matched *OptionValueDef
			if in.ValueID != "" {
				for k := range def.Values {
					if def.Values[k].ID == in.ValueID {
						matched = &def.Values[k]
						break
					}
				}
			} else if v := strings.TrimSpace(in.Value); v != "" {
				for k := range def.Values {
					if def.Values[k].Value == v {
						matched = &def.Values[k]
						break
					}
				}
			}
			if matched == nil {
				return nil, apperr.Validation("options", fmt.Sprintf("invalid value for option %q", def.Name))
			}
			id := matched.ID
			out = append(out, Selection{OptionID: def.ID, OptionName: def.Name, Value: matched.Value, ValueID: &id})
		case "input", "textarea":
			if in.ValueID != "" {
				return nil, apperr.Validation("options", fmt.Sprintf("option %q is free text and does not accept value_id", def.Name))
			}
			v := strings.TrimSpace(in.Value)
			maxLen := 500
			if def.Type == "textarea" {
				maxLen = 2000
			}
			if v == "" {
				return nil, apperr.Validation("options", fmt.Sprintf("option %q requires a value", def.Name))
			}
			if len([]rune(v)) > maxLen {
				return nil, apperr.Validation("options", fmt.Sprintf("option %q exceeds %d characters", def.Name, maxLen))
			}
			out = append(out, Selection{OptionID: def.ID, OptionName: def.Name, Value: v})
		default:
			return nil, apperr.Validation("options", "unsupported option type")
		}
	}
	for i, u := range used {
		if !u {
			return nil, apperr.Validation("options", fmt.Sprintf("unknown option %q", inputs[i].OptionID+inputs[i].OptionName))
		}
	}
	return out, nil
}

// SelectionsKey 计算选项选择的规范化幂等键（按 option_id 排序后 SHA-256）。
func SelectionsKey(sel []Selection) string {
	type pair struct {
		O string `json:"o"`
		V string `json:"v"`
		I string `json:"i,omitempty"`
	}
	pairs := make([]pair, 0, len(sel))
	for _, s := range sel {
		id := ""
		if s.ValueID != nil {
			id = *s.ValueID
		}
		pairs = append(pairs, pair{O: s.OptionID, V: s.Value, I: id})
	}
	sort.Slice(pairs, func(i, j int) bool { return pairs[i].O < pairs[j].O })
	b, _ := json.Marshal(pairs)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// AttrOption 属性下拉选项。
type AttrOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// ValidateAttributeValue 校验属性值并返回展示值。
func ValidateAttributeValue(defType string, options []AttrOption, value string) (string, error) {
	v := strings.TrimSpace(value)
	if v == "" {
		return "", apperr.Validation("attributes", "attribute value must not be empty")
	}
	switch defType {
	case "select":
		for _, o := range options {
			if o.Value == v {
				if o.Label != "" {
					return o.Label, nil
				}
				return o.Value, nil
			}
		}
		return "", apperr.Validation("attributes", fmt.Sprintf("value %q is not an allowed option", v))
	case "number":
		if _, err := strconv.ParseFloat(v, 64); err != nil {
			return "", apperr.Validation("attributes", fmt.Sprintf("value %q is not a number", v))
		}
		return v, nil
	case "date":
		if !dateRE.MatchString(v) {
			return "", apperr.Validation("attributes", "date must be YYYY-MM-DD")
		}
		if _, err := time.Parse("2006-01-02", v); err != nil {
			return "", apperr.Validation("attributes", "invalid date")
		}
		return v, nil
	case "textarea":
		if len([]rune(v)) > 5000 {
			return "", apperr.Validation("attributes", "textarea exceeds 5000 characters")
		}
		return v, nil
	default: // input
		if len([]rune(v)) > 500 {
			return "", apperr.Validation("attributes", "input exceeds 500 characters")
		}
		return v, nil
	}
}

// ValidAttributeType 属性类型是否受支持。
func ValidAttributeType(t string) bool {
	switch t {
	case "input", "textarea", "number", "select", "date":
		return true
	}
	return false
}

// ValidOptionType 选项类型是否受支持。
func ValidOptionType(t string) bool {
	return t == "select" || t == "input" || t == "textarea"
}

// ValidCurrency 包装金额包币种校验。
func ValidCurrency(c string) bool { return money.ValidCurrency(c) }

// TruncateSummary 生成列表摘要（按 rune 截断）。
func TruncateSummary(desc string, max int) string {
	r := []rune(strings.TrimSpace(desc))
	if len(r) <= max {
		return string(r)
	}
	return string(r[:max]) + "…"
}

// ---------- 实体结构 ----------

type Translation struct {
	Locale         string
	Name           string
	Description    string
	SeoTitle       *string
	SeoDescription *string
}

type Image struct {
	URL      string
	Alt      *string
	Position int
}

type AttrValue struct {
	DefinitionID string
	Value        string
	DisplayValue *string
	Position     int
}

type SKU struct {
	ID                  string
	ProductID           string
	SKUCode             string
	Name                *string
	PriceMinor          int64
	CompareAtPriceMinor *int64
	Currency            string
	OptionValues        []Selection
	ImageURL            *string
	Position            int
	Version             int64
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

type Product struct {
	ID           string
	Handle       string
	Brand        *string
	BrandID      *string
	BrandHandle  *string
	BrandVisible bool
	Status       string
	Version      int64
	PublishedAt  *time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
	Translations []Translation
	Images       []Image
	Options      []OptionDef
	Attributes   []AttrValue
	CategoryIDs  []string
	SKUs         []SKU
}

type Category struct {
	ID             string
	Handle         string
	Name           string
	Description    *string
	ParentID       *string
	Position       int
	IsPublished    bool
	ImageURL       *string
	SeoTitle       *string
	SeoDescription *string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

type AttrDefinition struct {
	ID         string
	Code       string
	Name       string
	Type       string
	Filterable bool
	IsLongText bool
	Unit       *string
	Options    []AttrOption
}

type Redirect struct {
	ID         string
	EntityType string
	EntityID   *string
	Locale     string
	FromPath   string
	ToPath     string
	StatusCode int
	CreatedAt  time.Time
}

// PickTranslation 选择语言翻译：精确匹配 → 语言主标签匹配 → en → 第一条。
func PickTranslation(ts []Translation, locale string) Translation {
	if len(ts) == 0 {
		return Translation{Locale: "en"}
	}
	base := strings.ToLower(strings.Split(locale, "-")[0])
	for _, t := range ts {
		if strings.EqualFold(t.Locale, locale) {
			return t
		}
	}
	for _, t := range ts {
		if strings.EqualFold(strings.Split(t.Locale, "-")[0], base) {
			return t
		}
	}
	for _, t := range ts {
		if strings.EqualFold(t.Locale, "en") {
			return t
		}
	}
	return ts[0]
}

// 管理端权限码（与 identity RBAC 权限表一致）。
const (
	PermCatalogWrite   = "catalog:product.write"
	PermCategoryWrite  = "catalog:category.write"
	PermAttributeWrite = "catalog:attribute.write"
	PermBrandWrite     = "catalog:brand.write"
)

// 品牌可见性状态。
const (
	BrandStatusActive = "active"
	BrandStatusHidden = "hidden"
)

// Brand 品牌实体（租户内 handle 唯一）。
type Brand struct {
	ID             string
	Handle         string
	Name           string
	Description    *string
	LogoURL        *string
	Status         string
	SeoTitle       *string
	SeoDescription *string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// ValidBrandStatus 校验品牌状态。
func ValidBrandStatus(s string) bool { return s == BrandStatusActive || s == BrandStatusHidden }

// ValidBrandName 校验品牌名称（去空白后 1~120 字符）。
func ValidBrandName(name string) bool {
	n := len([]rune(strings.TrimSpace(name)))
	return n >= 1 && n <= 120
}

// BrandHandleConflict 返回品牌 handle 唯一冲突的应用错误（409 CONFLICT_DUPLICATE）。
func BrandHandleConflict(handle string) *apperr.Error {
	return apperr.New(apperr.CodeConflictDuplicate, "brand handle already exists: "+handle,
		apperr.Detail{Field: "handle", Reason: "duplicate"})
}

// ResolveSKUSelections 解析 SKU 的选项组合（管理端）：
//   - select 选项必须命中已定义值（ValueID 或 Value）；
//   - 自由文本选项（input/textarea）可省略；如提供则校验长度并进入快照；
//   - 未知选项返回 VALIDATION_FAILED。
func ResolveSKUSelections(defs []OptionDef, inputs []OptionInput) ([]Selection, error) {
	if len(defs) == 0 {
		if len(inputs) > 0 {
			return nil, apperr.Validation("option_values", "product has no options")
		}
		return []Selection{}, nil
	}
	out := make([]Selection, 0, len(defs))
	for _, def := range defs {
		idx := -1
		for i, in := range inputs {
			if in.OptionID != "" && in.OptionID == def.ID {
				idx = i
				break
			}
			if in.OptionID == "" && in.OptionName != "" && strings.EqualFold(in.OptionName, def.Name) {
				idx = i
				break
			}
		}
		if def.Type == "select" {
			if idx < 0 {
				return nil, apperr.Validation("option_values", fmt.Sprintf("missing option %q", def.Name))
			}
			in := inputs[idx]
			var matched *OptionValueDef
			if in.ValueID != "" {
				for k := range def.Values {
					if def.Values[k].ID == in.ValueID {
						matched = &def.Values[k]
						break
					}
				}
			} else if v := strings.TrimSpace(in.Value); v != "" {
				for k := range def.Values {
					if def.Values[k].Value == v {
						matched = &def.Values[k]
						break
					}
				}
			}
			if matched == nil {
				return nil, apperr.Validation("option_values", fmt.Sprintf("invalid value for option %q", def.Name))
			}
			id := matched.ID
			out = append(out, Selection{OptionID: def.ID, OptionName: def.Name, Value: matched.Value, ValueID: &id})
			continue
		}
		// 自由文本：可选
		if idx < 0 {
			continue
		}
		v := strings.TrimSpace(inputs[idx].Value)
		if v == "" {
			continue
		}
		maxLen := 500
		if def.Type == "textarea" {
			maxLen = 2000
		}
		if len([]rune(v)) > maxLen {
			return nil, apperr.Validation("option_values", fmt.Sprintf("option %q exceeds %d characters", def.Name, maxLen))
		}
		out = append(out, Selection{OptionID: def.ID, OptionName: def.Name, Value: v})
	}
	return out, nil
}
