// Package domain 定义 Network Connector 客户端领域模型、协议类型、HMAC 签名与校验规则。
// 契约来源：RFC-2027-007 / contracts/connector/v1/openapi.yaml（v1 冻结）。
package domain

import "encoding/json"

// PermNetworkConnectorManage 管理端权限码（与 identity/domain.PermNetworkConnectorManage 保持一致）。
const PermNetworkConnectorManage = "network-connector:manage"

// 协议与状态常量。
const (
	ProtocolVersion = "v1"

	StateDisabled     = "disabled"
	StateDisconnected = "disconnected"
	StateConnected    = "connected"
	StateError        = "error"

	StatusActive       = "active"
	StatusDisconnected = "disconnected"
	StatusError        = "error"

	KindFeed   = "feed"
	KindEvents = "events"

	BatchPending = "pending"
	BatchSent    = "sent"
	BatchFailed  = "failed"
	BatchDead    = "dead"

	EventPending = "pending"
	EventBatched = "batched"
	EventSent    = "sent"
	EventDead    = "dead"

	EventTypeProductChanged     = "product.changed"
	EventTypeProductUnpublished = "product.unpublished"
	EventTypeProductDeleted     = "product.deleted"

	AvailabilityInStock    = "in_stock"
	AvailabilityOutOfStock = "out_of_stock"

	ReasonProductUnpublished = "product_unpublished"
	ReasonProductDeleted     = "product_deleted"
)

// 协议请求/响应类型（字段与 contracts/connector/v1/openapi.yaml 逐字段一致）。

// NodeRegisterRequest 节点绑定注册请求（不签名）。
type NodeRegisterRequest struct {
	BindingCode     string `json:"binding_code"`
	NodeName        string `json:"node_name"`
	OfficialDomain  string `json:"official_domain"`
	ProtocolVersion string `json:"protocol_version"`
	NodeURL         string `json:"node_url,omitempty"`
}

// NodeRegisterResponse 节点绑定注册响应（node_secret 仅本次返回一次）。
type NodeRegisterResponse struct {
	NodeID                   string `json:"node_id"`
	NodeSecret               string `json:"node_secret"`
	Status                   string `json:"status"`
	HeartbeatIntervalSeconds int    `json:"heartbeat_interval_seconds"`
	NetworkTime              string `json:"network_time"`
}

// ConnectorConfigRequest 配置拉取请求（已签名）。
type ConnectorConfigRequest struct {
	ProtocolVersion string `json:"protocol_version"`
	SentAt          string `json:"sent_at"`
}

// ConnectorConfig 节点配置（已签名响应）。
type ConnectorConfig struct {
	ServerTime               string   `json:"server_time"`
	MinSupportedProtocol     string   `json:"min_supported_protocol"`
	HeartbeatIntervalSeconds int      `json:"heartbeat_interval_seconds"`
	MaxBatchItems            int      `json:"max_batch_items"`
	MaxEventItems            int      `json:"max_event_items"`
	EnabledTopics            []string `json:"enabled_topics"`
	ConfigVersion            string   `json:"config_version"`
}

// HeartbeatRequest 心跳请求（已签名）。
type HeartbeatRequest struct {
	ProtocolVersion string `json:"protocol_version"`
	NodeID          string `json:"node_id"`
	SentAt          string `json:"sent_at"`
	PendingOutbox   int    `json:"pending_outbox"`
}

// HeartbeatResponse 心跳响应。
type HeartbeatResponse struct {
	ServerTime           string `json:"server_time"`
	Accepted             bool   `json:"accepted"`
	MinSupportedProtocol string `json:"min_supported_protocol,omitempty"`
}

// FeedItem 最小商品 Feed 项（不含客户 PII 与跨商家比价字段）。
type FeedItem struct {
	ItemID        string   `json:"item_id"`
	NodeProductID string   `json:"node_product_id"`
	Title         string   `json:"title"`
	Description   string   `json:"description,omitempty"`
	Category      string   `json:"category,omitempty"`
	Tags          []string `json:"tags,omitempty"`
	PriceMinor    *int64   `json:"price_minor,omitempty"`
	Currency      string   `json:"currency,omitempty"`
	Availability  string   `json:"availability,omitempty"`
	OfficialURL   string   `json:"official_url,omitempty"`
	Status        string   `json:"status"`
	UpdatedAt     string   `json:"updated_at"`
	Sequence      int64    `json:"sequence"`
}

// FeedBatch 全量同步 Feed 批次。
type FeedBatch struct {
	BatchID    string     `json:"batch_id"`
	FullSyncID string     `json:"full_sync_id"`
	Generation int64      `json:"generation"`
	Items      []FeedItem `json:"items"`
}

// EventItem 事件项（payload 为按类型约定的最小 JSON 载荷）。
type EventItem struct {
	EventID    string          `json:"event_id"`
	Type       string          `json:"type"`
	OccurredAt string          `json:"occurred_at"`
	Payload    json.RawMessage `json:"payload"`
}

// EventBatch 事件批次。
type EventBatch struct {
	BatchID string      `json:"batch_id"`
	Events  []EventItem `json:"events"`
}

// BatchAck FeedBatchAck / EventBatchAck 共用的幂等确认结构。
type BatchAck struct {
	BatchID       string `json:"batch_id"`
	AcceptedCount int    `json:"accepted_count"`
	Duplicate     bool   `json:"duplicate"`
}

// ProductChangedPayload 为 product.changed 事件载荷（与 FeedItem 同构的更新字段子集，不含 item_id）。
type ProductChangedPayload struct {
	NodeProductID string `json:"node_product_id"`
	Title         string `json:"title"`
	Description   string `json:"description,omitempty"`
	Category      string `json:"category,omitempty"`
	PriceMinor    *int64 `json:"price_minor,omitempty"`
	Currency      string `json:"currency,omitempty"`
	Availability  string `json:"availability,omitempty"`
	OfficialURL   string `json:"official_url,omitempty"`
	Status        string `json:"status"`
	UpdatedAt     string `json:"updated_at"`
	Sequence      int64  `json:"sequence"`
}

// TombstonePayload 为 product.unpublished / product.deleted 的失效载荷（schemas/tombstone.schema.json）。
type TombstonePayload struct {
	OfferID       string `json:"offer_id"`
	NodeProductID string `json:"node_product_id"`
	Reason        string `json:"reason,omitempty"`
	OccurredAt    string `json:"occurred_at"`
	Sequence      int64  `json:"sequence"`
}

// ErrorResponse Network 统一错误结构。
type ErrorResponse struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id"`
}
