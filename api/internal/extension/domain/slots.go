package domain

import (
	"fmt"
	"strings"
	"time"
	"unicode"

	"niceshoply/api/internal/platform/ids"
)

// Admin Slot 枚举（与 niceshoply-extension-api-v1.yaml SlotSessionRequest.slot 一致）。
const (
	SlotOrderDetailsCard   = "order.details.card"
	SlotProductDetailsCard = "product.details.card"
	SlotOrdersIndexBulk    = "orders.index.bulk"
	SlotSettingsPage       = "settings.page"
)

// AdminSlots 允许的后台 Slot 白名单。
var AdminSlots = map[string]bool{
	SlotOrderDetailsCard:   true,
	SlotProductDetailsCard: true,
	SlotOrdersIndexBulk:    true,
	SlotSettingsPage:       true,
}

// Admin Slot session 常量。
const (
	SlotSessionScope      = "admin:slot"
	SlotSessionTTL        = 5 * time.Minute
	SlotSessionTTLSeconds = 300
	PrefixSlotSession     = "nsss_"
	SlotResourceIDMaxLen  = 200
)

// ValidAdminSlot 判断 slot 是否属于契约枚举。
func ValidAdminSlot(slot string) bool { return AdminSlots[slot] }

// GenerateSlotSessionToken 生成 Admin Slot 短期 session token（32 字节随机，前缀 nsss_）。
// 数据库只保存 domain.HashToken(token)，明文只在签发响应中返回一次。
func GenerateSlotSessionToken() string { return PrefixSlotSession + ids.RandomToken(32) }

// ValidateSlotResourceID 校验 slot session 的 resource_id：1..200 字符、非空、无空白/控制字符。
func ValidateSlotResourceID(id string) error {
	if id == "" {
		return fmt.Errorf("resource_id is required")
	}
	if len(id) > SlotResourceIDMaxLen {
		return fmt.Errorf("resource_id must be at most %d characters", SlotResourceIDMaxLen)
	}
	if strings.TrimSpace(id) != id {
		return fmt.Errorf("resource_id must not contain leading or trailing whitespace")
	}
	for _, r := range id {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return fmt.Errorf("resource_id must not contain whitespace or control characters")
		}
	}
	return nil
}

// ValidateSlotSessionInput 校验 POST /api/ext/v1/slot-session 的输入（plugin_id、slot、resource_id）。
func ValidateSlotSessionInput(pluginID, slot, resourceID string) []FieldError {
	var errs []FieldError
	if pluginID == "" {
		errs = append(errs, FieldError{Field: "plugin_id", Reason: "is required"})
	} else if !PluginIDPattern.MatchString(pluginID) {
		errs = append(errs, FieldError{Field: "plugin_id", Reason: "must be a reverse-domain lowercase identifier"})
	}
	if slot == "" {
		errs = append(errs, FieldError{Field: "slot", Reason: "is required"})
	} else if !ValidAdminSlot(slot) {
		errs = append(errs, FieldError{Field: "slot", Reason: "invalid slot: " + slot})
	}
	if err := ValidateSlotResourceID(resourceID); err != nil {
		errs = append(errs, FieldError{Field: "resource_id", Reason: err.Error()})
	}
	return errs
}
