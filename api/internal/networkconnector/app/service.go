// Package app 实现 Network Connector 客户端应用服务：连接/断开/手动同步状态机、Outbox 事件映射、
// 全量 Feed 批次与事件批次构建/发送、HMAC 签名、凭据 AES-256-GCM 加密、退避重试与心跳。
// 约束：默认关闭；事务内不调用外部 HTTP；网络不可用只影响 Connector 自身队列与退避，不影响商城交易。
package app

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	catalogapp "niceshoply/api/internal/catalog/app"
	"niceshoply/api/internal/networkconnector/domain"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/config"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/tenant"
)

// CatalogReader 是 catalog 模块提供的只读 Feed 投影能力（由组合根注入 *catalogapp.Service）。
type CatalogReader interface {
	ListNetworkFeedProducts(ctx context.Context, tenantID, afterCursor string, limit int) ([]catalogapp.NetworkFeedProduct, string, error)
	GetNetworkFeedProduct(ctx context.Context, tenantID, productID string) (*catalogapp.NetworkFeedProduct, error)
}

// 幂等 scope（与 admin API 端点一一对应）。
const (
	ScopeConnect    = "admin.network_connector.connect"
	ScopeDisconnect = "admin.network_connector.disconnect"
	ScopeSync       = "admin.network_connector.sync"
)

// 审计 action。
const (
	AuditActionConnected    = "network_connector.connected"
	AuditActionDisconnected = "network_connector.disconnected"
	AuditActionSyncRequest  = "network_connector.sync_requested"
)

// Service Network Connector 客户端服务。
type Service struct {
	D       *db.DB
	Log     *slog.Logger
	Catalog CatalogReader

	Enabled             bool
	SecretKey           []byte
	BaseURL             string // 可选：配置后 connect 请求的 network_base_url 必须与之一致
	StorefrontPublicURL string
	NetworkAdminToken   string // 可选：配置后 disconnect 尽力调用 Network 管理端撤销节点端点

	HeartbeatInterval time.Duration
	SyncBatchSize     int
	MaxEventItems     int
	MaxAttempts       int
	// BackoffBase / BackoffMax 为失败批次指数退避的基数与上限（DEBT-M4-003，可经 env 配置；
	// 默认 5s / 5min，<=0 时回退默认值）。
	BackoffBase     time.Duration
	BackoffMax      time.Duration
	RegisterTimeout time.Duration

	HTTPClient *http.Client
	Now        func() time.Time

	mu sync.Mutex
}

// New 根据部署配置创建 Connector 服务（默认关闭：cfg.NetworkConnectorEnabled=false）。
func New(d *db.DB, cfg config.Config, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	s := &Service{
		D:                   d,
		Log:                 logger,
		Enabled:             cfg.NetworkConnectorEnabled,
		SecretKey:           append([]byte(nil), cfg.NetworkConnectorSecretKey...),
		BaseURL:             strings.TrimRight(strings.TrimSpace(cfg.NetworkConnectorBaseURL), "/"),
		StorefrontPublicURL: strings.TrimRight(strings.TrimSpace(cfg.StorefrontPublicURL), "/"),
		NetworkAdminToken:   strings.TrimSpace(cfg.NetworkConnectorNetworkAdminToken),
		HeartbeatInterval:   cfg.NetworkConnectorHeartbeatInterval,
		SyncBatchSize:       cfg.NetworkConnectorSyncBatchSize,
		MaxEventItems:       domain.DefaultMaxEvent,
		MaxAttempts:         8,
		// 退避基数/上限来自部署配置（DEBT-M4-003：NETWORK_CONNECTOR_BACKOFF_BASE_SECONDS 默认 5s、
		// NETWORK_CONNECTOR_BACKOFF_MAX_SECONDS 默认 300s）；0 值（直接构造 Config 字面量）回退默认。
		BackoffBase:     cfg.NetworkConnectorBackoffBase,
		BackoffMax:      cfg.NetworkConnectorBackoffMax,
		RegisterTimeout: 5 * time.Second,
		HTTPClient:      &http.Client{Timeout: 5 * time.Second},
		Now:             time.Now,
	}
	if s.HeartbeatInterval <= 0 {
		s.HeartbeatInterval = 60 * time.Second
	}
	if s.SyncBatchSize <= 0 || s.SyncBatchSize > domain.DefaultMaxBatch {
		s.SyncBatchSize = domain.DefaultMaxBatch
	}
	if s.MaxEventItems <= 0 || s.MaxEventItems > domain.DefaultMaxEvent {
		s.MaxEventItems = domain.DefaultMaxEvent
	}
	if s.BackoffBase <= 0 {
		s.BackoffBase = 5 * time.Second
	}
	if s.BackoffMax <= 0 {
		s.BackoffMax = 5 * time.Minute
	}
	if s.BackoffMax < s.BackoffBase {
		s.BackoffMax = s.BackoffBase
	}
	return s
}

func (s *Service) now() time.Time {
	if s.Now == nil {
		return time.Now().UTC()
	}
	return s.Now().UTC()
}

func (s *Service) logger() *slog.Logger {
	if s.Log == nil {
		return slog.Default()
	}
	return s.Log
}

func (s *Service) httpClient() *http.Client {
	if s.HTTPClient != nil {
		return s.HTTPClient
	}
	return &http.Client{Timeout: 5 * time.Second}
}

func (s *Service) registerTimeout() time.Duration {
	if s.RegisterTimeout <= 0 {
		return 5 * time.Second
	}
	return s.RegisterTimeout
}

func (s *Service) batchSize() int {
	n := s.SyncBatchSize
	if n <= 0 || n > domain.DefaultMaxBatch {
		return domain.DefaultMaxBatch
	}
	return n
}

func (s *Service) eventMaxItems() int {
	n := s.MaxEventItems
	if n <= 0 || n > domain.DefaultMaxEvent {
		return domain.DefaultMaxEvent
	}
	return n
}

func (s *Service) maxAttempts() int {
	if s.MaxAttempts <= 0 {
		return 8
	}
	return s.MaxAttempts
}

func (s *Service) backoffBase() time.Duration {
	if s.BackoffBase <= 0 {
		return 5 * time.Second
	}
	return s.BackoffBase
}

func (s *Service) backoffMax() time.Duration {
	if s.BackoffMax <= 0 {
		return 5 * time.Minute
	}
	return s.BackoffMax
}

// 对外错误构造（错误码与 admin 契约一致）。
const (
	ErrCodeDisabled           = "NETWORK_CONNECTOR_DISABLED"
	ErrCodeNetworkUnavailable = "NETWORK_UNAVAILABLE"
)

func errConnectorDisabled() *apperr.Error {
	return &apperr.Error{Code: ErrCodeDisabled, Message: "network connector is disabled", Status: http.StatusConflict}
}

func errNetworkUnavailable(message string) *apperr.Error {
	if message == "" {
		message = "network unavailable"
	}
	return &apperr.Error{Code: ErrCodeNetworkUnavailable, Message: message, Status: http.StatusServiceUnavailable}
}

func errConflictState(message string) *apperr.Error {
	if message == "" {
		message = "network connector state conflict"
	}
	return apperr.New(apperr.CodeConflictState, message)
}

// Status 是管理端 GET /api/admin/v1/network-connector 的领域状态。
// JSON 标签与 OpenAPI NetworkConnectorStatus 逐字段一致（显式输出 null；也用于幂等响应体的序列化）。
type Status struct {
	Enabled            bool       `json:"enabled"`
	State              string     `json:"state"`
	NodeID             *string    `json:"node_id"`
	NodeName           *string    `json:"node_name"`
	NetworkBaseURL     *string    `json:"network_base_url"`
	ConnectedAt        *time.Time `json:"connected_at"`
	LastHeartbeatAt    *time.Time `json:"last_heartbeat_at"`
	LastSyncAt         *time.Time `json:"last_sync_at"`
	PendingOutbox      int        `json:"pending_outbox"`
	LastError          *string    `json:"last_error"`
	FullSyncGeneration *int64     `json:"full_sync_generation"`
}

// ConnectRequest 管理端 connect 请求（handler 从 JSON 解码）。
type ConnectRequest struct {
	NetworkBaseURL string
	BindingCode    string
	NodeName       string
	OfficialDomain string
}

// AuditMeta 管理端写操作的审计上下文。
type AuditMeta struct {
	ActorID   string
	RequestID string
	IP        string
}

// IdemResult 幂等写结果（handler 原样输出 Body 并按需加 Idempotency-Replayed 头）。
type IdemResult struct {
	Status   int
	Body     []byte
	Replayed bool
}

func (s *Service) jsonResult(status int, v any) (*IdemResult, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return &IdemResult{Status: status, Body: b}, nil
}

// Status 计算当前 Connector 状态：disabled / disconnected / connected / error。
func (s *Service) Status(ctx context.Context) (*Status, error) {
	tenantID := tenant.FromContext(ctx)
	if !s.Enabled {
		return &Status{Enabled: false, State: domain.StateDisabled}, nil
	}
	return s.computeStatus(ctx, tenantID)
}

func (s *Service) computeStatus(ctx context.Context, tenantID string) (*Status, error) {
	var st Status
	st.Enabled = s.Enabled
	if !s.Enabled {
		st.State = domain.StateDisabled
		return &st, nil
	}
	var connID, baseURL, nodeID, nodeName, connStatus string
	var generation int64
	var connectedAt, lastHeartbeat, lastSync *time.Time
	var lastError *string
	err := s.D.Q(ctx).QueryRow(ctx, `
		SELECT id::text, network_base_url, node_id::text, node_name, status, full_sync_generation,
		       connected_at, last_heartbeat_at, last_sync_at, last_error
		FROM networkconnector.connections
		WHERE tenant_id = $1::uuid AND status IN ('active', 'error')
		ORDER BY updated_at DESC
		LIMIT 1`, tenantID).Scan(&connID, &baseURL, &nodeID, &nodeName, &connStatus, &generation,
		&connectedAt, &lastHeartbeat, &lastSync, &lastError)
	if err == nil {
		if connStatus == domain.StatusError {
			st.State = domain.StateError
		} else {
			st.State = domain.StateConnected
		}
		st.NodeID = &nodeID
		st.NodeName = &nodeName
		st.NetworkBaseURL = &baseURL
		st.ConnectedAt = connectedAt
		st.LastHeartbeatAt = lastHeartbeat
		st.LastSyncAt = lastSync
		st.LastError = lastError
		if generation > 0 {
			g := generation
			st.FullSyncGeneration = &g
		}
		pending, err := pendingOutboxCount(ctx, s.D, tenantID)
		if err != nil {
			return nil, err
		}
		st.PendingOutbox = pending
		return &st, nil
	}
	if !db.IsNoRows(err) {
		return nil, err
	}
	// 未连接：读取最近一次 disconnected 行的 last_error（如远端撤销失败提示）；其余字段保持 null。
	st.State = domain.StateDisconnected
	var discErr *string
	err = s.D.Q(ctx).QueryRow(ctx, `
		SELECT last_error FROM networkconnector.connections
		WHERE tenant_id = $1::uuid AND status = 'disconnected'
		ORDER BY updated_at DESC
		LIMIT 1`, tenantID).Scan(&discErr)
	if err != nil && !db.IsNoRows(err) {
		return nil, err
	}
	if err == nil {
		st.LastError = discErr
	}
	return &st, nil
}

func pendingOutboxCount(ctx context.Context, d *db.DB, tenantID string) (int, error) {
	var n int
	err := d.Q(ctx).QueryRow(ctx, `
		SELECT count(*) FROM networkconnector.event_queue
		WHERE tenant_id = $1::uuid AND status IN ('pending', 'batched')`, tenantID).Scan(&n)
	return n, err
}

// connectionRow 是连接行的内部读取结构（secret 仅以密文形式载入，不入日志）。
type connectionRow struct {
	ID                          string
	NetworkBaseURL              string
	NodeID                      string
	NodeName                    string
	OfficialDomain              string
	SecretEncrypted             []byte
	Status                      string
	HeartbeatIntervalSeconds    int
	MaxBatchItems               int
	MaxEventItems               int
	ConfigVersion               string
	FullSyncGeneration          int64
	FullSyncID                  *string
	FullSyncGeneratedGeneration int64
	OutboxCursorAt              time.Time
	OutboxCursorID              string
	ConnectedAt                 *time.Time
	LastHeartbeatAt             *time.Time
	LastSyncAt                  *time.Time
	LastError                   *string
}

const connectionCols = `id::text, network_base_url, node_id::text, node_name, official_domain, node_secret_encrypted,
	status, heartbeat_interval_seconds, max_batch_items, max_event_items, config_version,
	full_sync_generation, full_sync_id::text, full_sync_generated_generation,
	outbox_cursor_at, outbox_cursor_id::text, connected_at, last_heartbeat_at, last_sync_at, last_error`

func scanConnection(row interface{ Scan(...any) error }) (*connectionRow, error) {
	var c connectionRow
	var fullSyncID *string
	err := row.Scan(&c.ID, &c.NetworkBaseURL, &c.NodeID, &c.NodeName, &c.OfficialDomain, &c.SecretEncrypted,
		&c.Status, &c.HeartbeatIntervalSeconds, &c.MaxBatchItems, &c.MaxEventItems, &c.ConfigVersion,
		&c.FullSyncGeneration, &fullSyncID, &c.FullSyncGeneratedGeneration,
		&c.OutboxCursorAt, &c.OutboxCursorID, &c.ConnectedAt, &c.LastHeartbeatAt, &c.LastSyncAt, &c.LastError)
	if err != nil {
		return nil, err
	}
	if fullSyncID != nil {
		v := *fullSyncID
		c.FullSyncID = &v
	}
	return &c, nil
}

// loadActiveConnection 读取当前 active/error 连接；forUpdate=true 时加行锁（需在事务内）。
func (s *Service) loadActiveConnection(ctx context.Context, tenantID string, forUpdate bool) (*connectionRow, error) {
	q := `SELECT ` + connectionCols + `
		FROM networkconnector.connections
		WHERE tenant_id = $1::uuid AND status IN ('active', 'error')
		ORDER BY updated_at DESC
		LIMIT 1`
	if forUpdate {
		q += " FOR UPDATE"
	}
	c, err := scanConnection(s.D.Q(ctx).QueryRow(ctx, q, tenantID))
	if err != nil {
		if db.IsNoRows(err) {
			return nil, nil
		}
		return nil, err
	}
	return c, nil
}

func isNoRowsErr(err error) bool { return db.IsNoRows(err) }

func truncateText(s string, max int) string {
	if len(s) <= max {
		return s
	}
	if max <= 0 {
		return ""
	}
	return s[:max]
}

func mapConnectRegisterErr(err error) error {
	if err == nil {
		return nil
	}
	var re *remoteError
	if errors.As(err, &re) {
		switch {
		case re.Status == 401 && re.Code == "BINDING_CODE_INVALID":
			return apperr.Validation("binding_code", "binding code is invalid, expired, or already used")
		case re.Status == 400 && (re.Code == "VALIDATION_FAILED" || re.Code == ""):
			msg := truncateText(strings.TrimSpace(re.Message), 200)
			if msg == "" {
				msg = "network rejected node registration"
			}
			return apperr.Validation("node_registration", msg)
		default:
			slog.Debug("network register failed", "status", re.Status, "code", re.Code)
		}
	}
	return errNetworkUnavailable("network register failed")
}
