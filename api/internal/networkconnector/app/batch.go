package app

import (
	catalogapp "niceshoply/api/internal/catalog/app"
	"niceshoply/api/internal/networkconnector/domain"
)

// clampBatchLimit 将批大小限制在 [1, max]，非法值回落默认值。
func clampBatchLimit(n, def, max int) int {
	if n <= 0 {
		n = def
	}
	if n > max {
		n = max
	}
	return n
}

// packFeedItems 按 max 条/批切分 FeedItem（不修改入参顺序）。
func packFeedItems(items []domain.FeedItem, max int) [][]domain.FeedItem {
	max = clampBatchLimit(max, domain.DefaultMaxBatch, domain.DefaultMaxBatch)
	if len(items) == 0 {
		return nil
	}
	out := make([][]domain.FeedItem, 0, (len(items)+max-1)/max)
	for start := 0; start < len(items); start += max {
		end := start + max
		if end > len(items) {
			end = len(items)
		}
		out = append(out, items[start:end])
	}
	return out
}

// packEventItems 按 max 条/批切分事件项。
func packEventItems(items []domain.EventItem, max int) [][]domain.EventItem {
	max = clampBatchLimit(max, domain.DefaultMaxEvent, domain.DefaultMaxEvent)
	if len(items) == 0 {
		return nil
	}
	out := make([][]domain.EventItem, 0, (len(items)+max-1)/max)
	for start := 0; start < len(items); start += max {
		end := start + max
		if end > len(items) {
			end = len(items)
		}
		out = append(out, items[start:end])
	}
	return out
}

// snapshotFromCatalog 将 catalog app 只读投影转换为 domain 快照。
func snapshotFromCatalog(p catalogapp.NetworkFeedProduct) domain.ProductSnapshot {
	return domain.ProductSnapshot{
		ID:          p.ID,
		Status:      p.Status,
		Title:       p.Title,
		Description: p.Description,
		Category:    p.Category,
		HasPrice:    p.HasPrice,
		PriceMinor:  p.PriceMinor,
		Currency:    p.Currency,
		InStock:     p.InStock,
		UpdatedAt:   p.UpdatedAt,
	}
}
