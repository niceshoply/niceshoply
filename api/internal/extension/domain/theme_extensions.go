package domain

import (
	"fmt"
	"regexp"
	"time"

	"niceshoply/api/internal/platform/ids"
)

// Theme App Extension（Manifest themeExtensions[]，见 01-产品与领域/05-主题模板DSL与主题包规范 §11）。
// 仅 Remote 扩展可声明 themeExtensions[]；主题通过 app-block 引用区块，Storefront 服务端渲染
// iframe 时调用 POST /api/ext/v1/theme-block-session 为单个区块签发短期 theme_ext session token。

// ThemeBlockSessionScope 主题区块 session 的 scope（与 niceshoply-extension-api-v1.yaml ThemeBlockSession.scope 一致）。
const ThemeBlockSessionScope = "theme_ext"

// 主题区块 session TTL（300 秒，与 Admin Slot session 保持一致）。
const (
	ThemeBlockSessionTTL        = 5 * time.Minute
	ThemeBlockSessionTTLSeconds = 300
)

// PrefixThemeBlockSession 主题区块 session token 前缀（与 Admin Slot 的 nsss_ 区分）。
const PrefixThemeBlockSession = "nstb_"

// ThemeBlockIDMaxLen themeExtensions[].blockId 最大长度（与 plugin.schema.json 一致）。
const ThemeBlockIDMaxLen = 64

// ThemeBlockIDPattern themeExtensions[].blockId 格式（与 plugin.schema.json 一致）。
var ThemeBlockIDPattern = regexp.MustCompile(`^[a-z0-9-]+$`)

// 主题页面模板枚举（与 niceshoply-extension-api-v1.yaml ThemeBlockSessionRequest.template 一致，共 11 个）。
const (
	ThemeBlockTemplateIndex       = "index"
	ThemeBlockTemplateProduct     = "product"
	ThemeBlockTemplateCollection  = "collection"
	ThemeBlockTemplateSearch      = "search"
	ThemeBlockTemplateCart        = "cart"
	ThemeBlockTemplatePage        = "page"
	ThemeBlockTemplateBlog        = "blog"
	ThemeBlockTemplateArticle     = "article"
	ThemeBlockTemplateNotFound    = "404"
	ThemeBlockTemplateOrderLookup = "order-lookup"
	ThemeBlockTemplateOrderStatus = "order-status"
)

// ThemeBlockTemplates 允许的主题页面模板白名单（契约 ThemeBlockSessionRequest.template 枚举）。
var ThemeBlockTemplates = map[string]bool{
	ThemeBlockTemplateIndex:       true,
	ThemeBlockTemplateProduct:     true,
	ThemeBlockTemplateCollection:  true,
	ThemeBlockTemplateSearch:      true,
	ThemeBlockTemplateCart:        true,
	ThemeBlockTemplatePage:        true,
	ThemeBlockTemplateBlog:        true,
	ThemeBlockTemplateArticle:     true,
	ThemeBlockTemplateNotFound:    true,
	ThemeBlockTemplateOrderLookup: true,
	ThemeBlockTemplateOrderStatus: true,
}

// 主题预留槽位（v1，与 plugin.schema.json themeExtensions[].slots enum 一致）。
const (
	ThemeBlockSlotProductDetailBottom     = "product.detail.bottom"
	ThemeBlockSlotProductDetailAfterPrice = "product.detail.after_price"
	ThemeBlockSlotCartDrawerFooter        = "cart.drawer.footer"
	ThemeBlockSlotHeaderAfter             = "header.after"
	ThemeBlockSlotFooterBefore            = "footer.before"
)

// ThemeBlockSlots 允许的主题预留槽位白名单。
var ThemeBlockSlots = map[string]bool{
	ThemeBlockSlotProductDetailBottom:     true,
	ThemeBlockSlotProductDetailAfterPrice: true,
	ThemeBlockSlotCartDrawerFooter:        true,
	ThemeBlockSlotHeaderAfter:             true,
	ThemeBlockSlotFooterBefore:            true,
}

// ThemeExtensionSpec Manifest themeExtensions[] 声明（Theme App Extension 区块）。
// settingsSchema 为区块设置声明（可含主题 DSL 扩展类型，如 "range"，不按 JSON Schema 编译）。
type ThemeExtensionSpec struct {
	BlockID        string         `json:"blockId"`
	Name           string         `json:"name"`
	Slots          []string       `json:"slots"`
	Entry          string         `json:"entry"`
	SettingsSchema map[string]any `json:"settingsSchema,omitempty"`
}

// ValidThemeBlockTemplate 判断 template 是否属于契约枚举（11 个页面模板）。
func ValidThemeBlockTemplate(template string) bool { return ThemeBlockTemplates[template] }

// ValidThemeBlockSlot 判断 slot 是否属于 v1 预留槽位白名单。
func ValidThemeBlockSlot(slot string) bool { return ThemeBlockSlots[slot] }

// GenerateThemeBlockSessionToken 生成主题区块短期 session token（32 字节随机 hex，前缀 nstb_）。
// 数据库只保存 domain.HashToken(token)，明文只在签发响应中返回一次。
func GenerateThemeBlockSessionToken() string { return PrefixThemeBlockSession + ids.RandomToken(32) }

// ValidateThemeBlockEntry 校验 Manifest themeExtensions[].entry：必须是绝对 https URL，
// 不允许 userinfo / fragment（与 adminUi[].entry 相同约束，复用 ValidateAdminUIEntry 实现）。
func ValidateThemeBlockEntry(entry string) error { return ValidateAdminUIEntry(entry) }

// ThemeBlock 返回 Manifest 中指定 blockId 的 themeExtensions 声明；未声明返回 false。
func (m *Manifest) ThemeBlock(blockID string) (ThemeExtensionSpec, bool) {
	if m == nil {
		return ThemeExtensionSpec{}, false
	}
	for _, t := range m.ThemeExtensions {
		if t.BlockID == blockID {
			return t, true
		}
	}
	return ThemeExtensionSpec{}, false
}

// ValidateThemeBlockSessionInput 校验 POST /api/ext/v1/theme-block-session 的输入
// （plugin_id、block_id、template、resource_id）。
func ValidateThemeBlockSessionInput(pluginID, blockID, template, resourceID string) []FieldError {
	var errs []FieldError
	if pluginID == "" {
		errs = append(errs, FieldError{Field: "plugin_id", Reason: "is required"})
	} else if !PluginIDPattern.MatchString(pluginID) {
		errs = append(errs, FieldError{Field: "plugin_id", Reason: "must be a reverse-domain lowercase identifier"})
	}
	if blockID == "" {
		errs = append(errs, FieldError{Field: "block_id", Reason: "is required"})
	} else if len(blockID) > ThemeBlockIDMaxLen || !ThemeBlockIDPattern.MatchString(blockID) {
		errs = append(errs, FieldError{Field: "block_id", Reason: "must match ^[a-z0-9-]+$ and be at most 64 characters"})
	}
	if template == "" {
		errs = append(errs, FieldError{Field: "template", Reason: "is required"})
	} else if !ValidThemeBlockTemplate(template) {
		errs = append(errs, FieldError{Field: "template", Reason: "invalid template: " + template})
	}
	if err := ValidateSlotResourceID(resourceID); err != nil {
		errs = append(errs, FieldError{Field: "resource_id", Reason: err.Error()})
	}
	return errs
}

// validateThemeExtensions 校验 Manifest themeExtensions[] 的语义规则（防御性校验，schema 已约束的规则仍在此复核）：
//   - 仅 remote runtime 可声明 themeExtensions[]；
//   - blockId 必须匹配 ^[a-z0-9-]+$、≤64 字符且不重复；
//   - name 不得为空白；
//   - slots 必须非空、每项属于 v1 预留槽位白名单且不重复；
//   - entry 必须为绝对 https URL，不含 userinfo / fragment。
//
// 注意：不在 Manifest 校验阶段要求 capabilities 含 theme:extension（与共享契约 valid 夹具 remote.json 一致：
// 声明 themeExtensions 但 capabilities 未含 theme:extension 的合法 Manifest 仍可安装）；是否已授予
// theme:extension 在签发 theme-block-session 时校验（403 AUTH_FORBIDDEN）。
func validateThemeExtensions(m *Manifest) []FieldError {
	var errs []FieldError
	if len(m.ThemeExtensions) == 0 {
		return errs
	}
	add := func(field, reason string) {
		errs = append(errs, FieldError{Field: field, Reason: reason})
	}
	if m.Runtime.Type != "remote" {
		add("themeExtensions", "only remote runtime can declare themeExtensions")
	}
	seenBlocks := map[string]bool{}
	for i, t := range m.ThemeExtensions {
		if t.BlockID == "" || len(t.BlockID) > ThemeBlockIDMaxLen || !ThemeBlockIDPattern.MatchString(t.BlockID) {
			add(fmt.Sprintf("themeExtensions[%d].blockId", i), "must match ^[a-z0-9-]+$ and be at most 64 characters")
		}
		if seenBlocks[t.BlockID] {
			add(fmt.Sprintf("themeExtensions[%d].blockId", i), "duplicate blockId: "+t.BlockID)
		}
		seenBlocks[t.BlockID] = true
		if len([]rune(t.Name)) == 0 || len([]rune(t.Name)) > 100 {
			add(fmt.Sprintf("themeExtensions[%d].name", i), "must be 1..100 characters")
		}
		if len(t.Slots) == 0 {
			add(fmt.Sprintf("themeExtensions[%d].slots", i), "must declare at least one slot")
		}
		seenSlots := map[string]bool{}
		for j, slot := range t.Slots {
			if !ValidThemeBlockSlot(slot) {
				add(fmt.Sprintf("themeExtensions[%d].slots[%d]", i, j), "unknown slot: "+slot)
			}
			if seenSlots[slot] {
				add(fmt.Sprintf("themeExtensions[%d].slots[%d]", i, j), "duplicate slot: "+slot)
			}
			seenSlots[slot] = true
		}
		if err := ValidateThemeBlockEntry(t.Entry); err != nil {
			add(fmt.Sprintf("themeExtensions[%d].entry", i), err.Error())
		}
	}
	return errs
}
