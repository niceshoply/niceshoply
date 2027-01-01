package domain

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"niceshoply/api/internal/platform/ids"
)

// WebhookSpec Manifest webhooks[] 声明（事件订阅）。
type WebhookSpec struct {
	Topic        string `json:"topic"`
	EventVersion string `json:"eventVersion"`
	Path         string `json:"path"`
}

// AdminUISpec Manifest adminUi[] 声明（后台 Slot iframe 入口）。
type AdminUISpec struct {
	Slot  string `json:"slot"`
	Entry string `json:"entry"`
}

// 事件订阅 / 后台 Slot 相关 capability（Manifest capabilities 与 OAuth scope 共用白名单）。
const (
	CapWebhooksSubscribe = "webhooks:subscribe"
	CapAdminSlot         = "admin:slot"
	CapThemeExtension    = "theme:extension"
)

// WebhookEventVersionV1 当前宿主唯一支持的订阅事件版本。
const WebhookEventVersionV1 = "1"

// WebhookSecretPrefix 扩展 Webhook 签名密钥前缀（仅用于识别；密钥只在服务端与订阅行保存，不经任何接口返回）。
const WebhookSecretPrefix = "whsec_"

// WebhookPathMaxLen 订阅 path 最大长度（与 plugin.schema.json 一致）。
const WebhookPathMaxLen = 500

// EventTopics 事件白名单（与 contracts/events/niceshoply-events-v1.yaml 一致）。
var EventTopics = map[string]bool{
	"order.created":             true,
	"order.paid":                true,
	"order.cancelled":           true,
	"order.completed":           true,
	"order.fulfillment_shipped": true,
	"payment.succeeded":         true,
	"payment.failed":            true,
	"refund.succeeded":          true,
	"product.changed":           true,
	"product.unpublished":       true,
	"slug.changed":              true,
	"plugin.installed":          true,
	"plugin.enabled":            true,
	"plugin.disabled":           true,
	"theme.activated":           true,
}

// WebhookPathPattern 扩展订阅 path：必须以 / 开头，仅允许 URL 安全字符（不允许查询串、片段、百分号编码或 ..）。
var WebhookPathPattern = regexp.MustCompile(`^/[A-Za-z0-9._~/-]*$`)

// ValidEventTopic 判断 topic 是否属于事件白名单。
func ValidEventTopic(topic string) bool { return EventTopics[topic] }

// ValidateWebhookPath 校验 Manifest webhooks[].path：绝对路径、安全字符、不含 .. 与 //。
func ValidateWebhookPath(path string) error {
	if path == "" {
		return fmt.Errorf("path is required")
	}
	if len(path) > WebhookPathMaxLen {
		return fmt.Errorf("path must be at most %d characters", WebhookPathMaxLen)
	}
	if !strings.HasPrefix(path, "/") {
		return fmt.Errorf("path must start with /")
	}
	if !WebhookPathPattern.MatchString(path) {
		return fmt.Errorf("path must contain only URL-safe path characters")
	}
	if strings.Contains(path, "..") {
		return fmt.Errorf("path must not contain '..'")
	}
	if strings.Contains(path, "//") {
		return fmt.Errorf("path must not contain '//'")
	}
	if path == "/" {
		return fmt.Errorf("path must not be the root path")
	}
	return nil
}

// ValidateAdminUIEntry 校验 Manifest adminUi[].entry：必须是绝对 https URL（不允许 userinfo）。
func ValidateAdminUIEntry(entry string) error {
	u, err := url.Parse(entry)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("entry must be an absolute https URL")
	}
	if u.User != nil {
		return fmt.Errorf("entry must not contain userinfo")
	}
	if u.Fragment != "" {
		return fmt.Errorf("entry must not contain a fragment")
	}
	return nil
}

// JoinWebhookURL 拼接扩展 Webhook 订阅投递地址：url = strings.TrimRight(entry, "/") + path。
// entry 必须是绝对 https URL（可带路径前缀），path 必须通过 ValidateWebhookPath。
func JoinWebhookURL(entry, path string) (string, error) {
	u, err := url.Parse(entry)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", fmt.Errorf("runtime.entry must be an absolute https URL")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("runtime.entry must not contain query or fragment")
	}
	if err := ValidateWebhookPath(path); err != nil {
		return "", err
	}
	base := strings.TrimRight(entry, "/")
	out := base + path
	final, err := url.Parse(out)
	if err != nil || final.Scheme != "https" || final.Host == "" {
		return "", fmt.Errorf("resulting webhook url is invalid")
	}
	return out, nil
}

// GenerateWebhookSecret 生成扩展 Webhook 订阅签名密钥（32 字节随机 hex，前缀 whsec_）。
func GenerateWebhookSecret() string { return WebhookSecretPrefix + ids.RandomToken(32) }

// AdminSlotEntry 返回 Manifest 中指定 slot 的 adminUi 声明；未声明返回 false。
func (m *Manifest) AdminSlotEntry(slot string) (AdminUISpec, bool) {
	if m == nil {
		return AdminUISpec{}, false
	}
	for _, a := range m.AdminUI {
		if a.Slot == slot {
			return a, true
		}
	}
	return AdminUISpec{}, false
}

// validateWebhooksAndAdminUI 校验 Manifest webhooks[] 与 adminUi[] 的语义规则：
//   - 仅 remote runtime 可声明 webhooks / adminUi；
//   - webhooks[].topic 必须在事件白名单内且不重复；eventVersion 必须为 "1"；path 必须为安全绝对路径；
//   - 声明 webhooks 必须同时声明 capabilities 含 webhooks:subscribe；
//   - adminUi[].slot 必须在契约枚举内且不重复；entry 必须为 https URL；
//   - 声明 adminUi 必须同时声明 capabilities 含 admin:slot。
func validateWebhooksAndAdminUI(m *Manifest) []FieldError {
	var errs []FieldError
	add := func(field, reason string) {
		errs = append(errs, FieldError{Field: field, Reason: reason})
	}
	if len(m.Webhooks) > 0 {
		if m.Runtime.Type != "remote" {
			add("webhooks", "only remote runtime can declare webhooks")
		}
		if !HasScope(m.Capabilities, CapWebhooksSubscribe) {
			add("webhooks", "webhooks require capability webhooks:subscribe")
		}
		seenTopics := map[string]bool{}
		for i, w := range m.Webhooks {
			if !ValidEventTopic(w.Topic) {
				add(fmt.Sprintf("webhooks[%d].topic", i), "unknown event topic: "+w.Topic)
			}
			if seenTopics[w.Topic] {
				add(fmt.Sprintf("webhooks[%d].topic", i), "duplicate webhook topic: "+w.Topic)
			}
			seenTopics[w.Topic] = true
			if w.EventVersion != WebhookEventVersionV1 {
				add(fmt.Sprintf("webhooks[%d].eventVersion", i), "must be \"1\"")
			}
			if err := ValidateWebhookPath(w.Path); err != nil {
				add(fmt.Sprintf("webhooks[%d].path", i), err.Error())
			}
		}
	}
	if len(m.AdminUI) > 0 {
		if m.Runtime.Type != "remote" {
			add("adminUi", "only remote runtime can declare adminUi")
		}
		if !HasScope(m.Capabilities, CapAdminSlot) {
			add("adminUi", "adminUi requires capability admin:slot")
		}
		seenSlots := map[string]bool{}
		for i, a := range m.AdminUI {
			if !ValidAdminSlot(a.Slot) {
				add(fmt.Sprintf("adminUi[%d].slot", i), "unknown slot: "+a.Slot)
			}
			if seenSlots[a.Slot] {
				add(fmt.Sprintf("adminUi[%d].slot", i), "duplicate slot: "+a.Slot)
			}
			seenSlots[a.Slot] = true
			if err := ValidateAdminUIEntry(a.Entry); err != nil {
				add(fmt.Sprintf("adminUi[%d].entry", i), err.Error())
			}
		}
	}
	return errs
}
