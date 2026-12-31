package domain

import (
	"net/url"
	"regexp"
	"strings"
	"time"

	"niceshoply/api/internal/platform/ids"
)

var (
	// OfficialDomainPattern 与契约 NodeRegisterRequest.official_domain 一致。
	OfficialDomainPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)
	// offerIDPattern 与 Tombstone/Offer 的 UUIDv7 约束一致。
	offerIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
)

// ProductSnapshot 为构建 Feed/事件载荷所需的商品只读快照（由 catalog app 只读方法提供）。
type ProductSnapshot struct {
	ID          string
	Status      string
	Title       string
	Description string
	Category    string
	HasPrice    bool
	PriceMinor  int64
	Currency    string
	InStock     bool
	UpdatedAt   time.Time
}

// FormatTime 统一输出 RFC3339 UTC（带 Z，可含小数秒），与 Offer/Tombstone 的 date-time pattern 一致。
func FormatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

// OfficialProductURL 生成节点官方商品页 URL：{STOREFRONT_PUBLIC_URL}/products/{productId}。
func OfficialProductURL(storefrontPublicURL, productID string) string {
	base := strings.TrimRight(strings.TrimSpace(storefrontPublicURL), "/")
	if base == "" || productID == "" {
		return ""
	}
	return base + "/products/" + url.PathEscape(productID)
}

// SequenceFor 返回节点序列号：MVP 采用商品更新时间毫秒（同一商品随时间单调递增，用于乱序收敛）。
func SequenceFor(t time.Time) int64 {
	ms := t.UTC().UnixMilli()
	if ms < 0 {
		return 0
	}
	return ms
}

// BuildFeedItem 将商品快照映射为 Connector v1 FeedItem（status=active，无 PII）。
// 调用方只对已上架（published）商品调用；下架/删除走事件通道 Tombstone。
func BuildFeedItem(s ProductSnapshot, storefrontPublicURL string) FeedItem {
	availability := AvailabilityOutOfStock
	if s.InStock {
		availability = AvailabilityInStock
	}
	item := FeedItem{
		ItemID:        s.ID,
		NodeProductID: s.ID,
		Title:         truncateRunes(strings.TrimSpace(s.Title), 300),
		Description:   truncateRunes(strings.TrimSpace(s.Description), 5000),
		Category:      truncateRunes(strings.TrimSpace(s.Category), 120),
		Availability:  availability,
		OfficialURL:   OfficialProductURL(storefrontPublicURL, s.ID),
		Status:        "active",
		UpdatedAt:     FormatTime(s.UpdatedAt),
		Sequence:      SequenceFor(s.UpdatedAt),
	}
	if item.Title == "" {
		item.Title = s.ID
	}
	if s.HasPrice {
		price := s.PriceMinor
		item.PriceMinor = &price
		item.Currency = strings.ToUpper(strings.TrimSpace(s.Currency))
	}
	return item
}

// BuildProductChangedPayload 构造 product.changed 事件载荷（FeedItem 同构更新字段子集，去掉 item_id）。
func BuildProductChangedPayload(item FeedItem) ProductChangedPayload {
	var price *int64
	if item.PriceMinor != nil {
		v := *item.PriceMinor
		price = &v
	}
	currency := item.Currency
	if price == nil {
		currency = ""
	}
	return ProductChangedPayload{
		NodeProductID: item.NodeProductID,
		Title:         item.Title,
		Description:   item.Description,
		Category:      item.Category,
		PriceMinor:    price,
		Currency:      currency,
		Availability:  item.Availability,
		OfficialURL:   item.OfficialURL,
		Status:        item.Status,
		UpdatedAt:     item.UpdatedAt,
		Sequence:      item.Sequence,
	}
}

// ValidOfferID 判断是否为符合 Tombstone/Offer 约束的 UUIDv7 文本。
func ValidOfferID(s string) bool { return offerIDPattern.MatchString(s) }

// BuildTombstonePayload 构造下架/删除事件的 Tombstone 载荷。
// 约定：节点不知道 Network 生成的 Offer ID，MVP 用节点商品 ID（商品主键为 UUIDv7）作为 offer_id 关联，Network 以 node_product_id 归并；
// 若商品标识不是 UUIDv7，则生成新的 UUIDv7 以保证 schema 合法。
func BuildTombstonePayload(nodeProductID, reason string, occurredAt time.Time) TombstonePayload {
	offerID := nodeProductID
	if !ValidOfferID(offerID) {
		offerID = ids.New()
	}
	return TombstonePayload{
		OfferID:       offerID,
		NodeProductID: nodeProductID,
		Reason:        reason,
		OccurredAt:    FormatTime(occurredAt),
		Sequence:      SequenceFor(occurredAt),
	}
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}
