package domain

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestBuildFeedItemMapsSnapshot(t *testing.T) {
	updated := time.Date(2027, 1, 1, 0, 0, 10, 0, time.UTC)
	item := BuildFeedItem(ProductSnapshot{
		ID:          "0192f1a0-0000-7000-8000-000000000201",
		Title:       "Organic Cotton Tee",
		Description: "Soft tee",
		Category:    "apparel/tops",
		HasPrice:    true,
		PriceMinor:  1299,
		Currency:    "usd",
		InStock:     true,
		UpdatedAt:   updated,
	}, "https://shop.example.test/")
	if item.ItemID != item.NodeProductID || item.Status != "active" {
		t.Fatalf("unexpected identity/status: %+v", item)
	}
	if item.Title != "Organic Cotton Tee" || item.Description != "Soft tee" || item.Category != "apparel/tops" {
		t.Fatalf("unexpected text fields: %+v", item)
	}
	if item.PriceMinor == nil || *item.PriceMinor != 1299 || item.Currency != "USD" {
		t.Fatalf("unexpected price: %+v", item)
	}
	if item.Availability != AvailabilityInStock {
		t.Fatalf("availability = %q", item.Availability)
	}
	if item.OfficialURL != "https://shop.example.test/products/0192f1a0-0000-7000-8000-000000000201" {
		t.Fatalf("official_url = %q", item.OfficialURL)
	}
	if item.UpdatedAt != "2027-01-01T00:00:10Z" || item.Sequence != updated.UnixMilli() {
		t.Fatalf("updated_at/sequence = %q/%d", item.UpdatedAt, item.Sequence)
	}
	// 序列化结果不包含 PII / 比价字段，且可选字段按契约命名。
	b, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, unwanted := range []string{"email", "customer", "compare_at", "rank", "advertis"} {
		if strings.Contains(strings.ToLower(string(b)), unwanted) {
			t.Fatalf("feed item leaks forbidden field %q: %s", unwanted, b)
		}
	}
	var decoded map[string]any
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded["price_minor"].(float64) != 1299 || decoded["currency"] != "USD" {
		t.Fatalf("unexpected json: %s", b)
	}
}

func TestBuildFeedItemOmitsAbsentOptionalFields(t *testing.T) {
	updated := time.Date(2027, 1, 1, 0, 0, 20, 0, time.UTC)
	item := BuildFeedItem(ProductSnapshot{
		ID:        "0192f1a0-0000-7000-8000-000000000202",
		Title:     "   ",
		InStock:   false,
		UpdatedAt: updated,
	}, "https://shop.example.test")
	if item.Title != item.NodeProductID {
		t.Fatalf("empty title should fall back to product id, got %q", item.Title)
	}
	if item.PriceMinor != nil || item.Currency != "" {
		t.Fatalf("price should be omitted when HasPrice=false: %+v", item)
	}
	if item.Description != "" || item.Category != "" {
		t.Fatalf("empty optional text should be omitted: %+v", item)
	}
	if item.Availability != AvailabilityOutOfStock {
		t.Fatalf("availability = %q, want out_of_stock", item.Availability)
	}
	b, _ := json.Marshal(item)
	for _, key := range []string{`"price_minor"`, `"currency"`, `"description"`, `"category"`} {
		if strings.Contains(string(b), key) {
			t.Fatalf("json should omit %s: %s", key, b)
		}
	}
}

func TestBuildFeedItemTruncatesToOfferLimits(t *testing.T) {
	item := BuildFeedItem(ProductSnapshot{
		ID:          "0192f1a0-0000-7000-8000-000000000203",
		Title:       strings.Repeat("题", 305),
		Description: strings.Repeat("d", 5005),
		Category:    strings.Repeat("c", 125),
		UpdatedAt:   time.Unix(0, 0).UTC(),
	}, "https://shop.example.test")
	if len([]rune(item.Title)) != 300 || len([]rune(item.Description)) != 5000 || len([]rune(item.Category)) != 120 {
		t.Fatalf("limits not applied: title=%d desc=%d category=%d",
			len([]rune(item.Title)), len([]rune(item.Description)), len([]rune(item.Category)))
	}
}

func TestBuildProductChangedPayloadAndTombstone(t *testing.T) {
	updated := time.Date(2027, 1, 1, 0, 0, 30, 0, time.UTC)
	item := BuildFeedItem(ProductSnapshot{
		ID: "0192f1a0-0000-7000-8000-000000000201", Title: "Tee", HasPrice: true,
		PriceMinor: 1299, Currency: "USD", InStock: true, UpdatedAt: updated,
	}, "https://shop.example.test")
	payload := BuildProductChangedPayload(item)
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if _, has := m["item_id"]; has {
		t.Fatalf("product.changed payload should not contain item_id: %s", b)
	}
	if m["node_product_id"] != item.NodeProductID || m["status"] != "active" || m["availability"] != "in_stock" {
		t.Fatalf("unexpected changed payload: %s", b)
	}
	if m["price_minor"].(float64) != 1299 || m["currency"] != "USD" || m["official_url"] == "" {
		t.Fatalf("unexpected changed payload price/url: %s", b)
	}

	ts := time.Date(2027, 1, 1, 0, 0, 20, 0, time.UTC)
	tomb := BuildTombstonePayload("0192f1a0-0000-7000-8000-000000000202", ReasonProductDeleted, ts)
	if !ValidOfferID(tomb.OfferID) {
		t.Fatalf("tombstone offer_id not UUIDv7: %q", tomb.OfferID)
	}
	if tomb.OfferID != "0192f1a0-0000-7000-8000-000000000202" || tomb.NodeProductID != tomb.OfferID {
		t.Fatalf("unexpected tombstone ids: %+v", tomb)
	}
	if tomb.Reason != ReasonProductDeleted || tomb.OccurredAt != "2027-01-01T00:00:20Z" || tomb.Sequence != ts.UnixMilli() {
		t.Fatalf("unexpected tombstone: %+v", tomb)
	}
	// 非 UUIDv7 节点商品标识回退生成合法 UUIDv7，仍保留 node_product_id。
	fallback := BuildTombstonePayload("SKU-LEGACY", ReasonProductUnpublished, ts)
	if !ValidOfferID(fallback.OfferID) || fallback.NodeProductID != "SKU-LEGACY" {
		t.Fatalf("unexpected fallback tombstone: %+v", fallback)
	}
}
