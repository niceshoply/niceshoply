// Package flags 实现特性开关（ADR-016）：默认安全、进程内缓存 TTL ≤ 30s、多租户覆盖、变更审计由调用方写入。
package flags

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/redisx"
)

// 常量清单：代码中禁止散落硬编码 key 字符串，必须引用此处常量并在 docs/spec/flags.md 登记。
const (
	// StorefrontNewNav 新版店铺导航（M1-11 示范 flag）。
	StorefrontNewNav = "niceshoply.storefront.new_nav"
	// CatalogSearchV2 新版搜索排序（M1-11 示范 flag）。
	CatalogSearchV2 = "niceshoply.catalog.search_v2"
	// CheckoutExpress 快捷结算入口。
	CheckoutExpress = "niceshoply.checkout.express"
)

// Definition 开关登记信息。
type Definition struct {
	Key           string
	Description   string
	Owner         string
	ClientVisible bool
	Default       bool
}

// Registry 已登记开关（与 docs/spec/flags.md 保持一致）。
var Registry = []Definition{
	{Key: StorefrontNewNav, Description: "店铺前台新版导航（默认关闭）", Owner: "storefront", ClientVisible: true, Default: false},
	{Key: CatalogSearchV2, Description: "商品搜索 v2 排序与同义词（默认关闭）", Owner: "catalog", ClientVisible: true, Default: false},
	{Key: CheckoutExpress, Description: "结算页快捷支付入口（默认关闭）", Owner: "checkout", ClientVisible: true, Default: false},
}

// IsRegistered 判断 key 是否已登记。
func IsRegistered(key string) bool {
	for _, d := range Registry {
		if d.Key == key {
			return true
		}
	}
	return false
}

// Default 返回登记默认值。
func Default(key string) bool {
	for _, d := range Registry {
		if d.Key == key {
			return d.Default
		}
	}
	return false
}

// Flag 管理端视角的开关。
type Flag struct {
	Key           string
	Description   string
	Enabled       bool
	Variant       map[string]any
	ClientVisible bool
	Owner         string
	ExpiresAt     *time.Time
	UpdatedAt     time.Time
	UpdatedBy     *string
}

// Value 评估结果。
type Value struct {
	Enabled bool
	Variant map[string]any
}

// State 用于纯函数评估的输入。
type State struct {
	GlobalEnabled bool
	GlobalVariant map[string]any
	Override      *Override
	ExpiresAt     *time.Time
}

// Override 租户覆盖。
type Override struct {
	Enabled bool
	Variant map[string]any
}

// Resolve 纯函数评估：租户覆盖优先；过期开关回落默认关闭（安全值）。
func Resolve(state State, now time.Time) Value {
	if state.ExpiresAt != nil && !state.ExpiresAt.After(now) {
		return Value{Enabled: false}
	}
	if state.Override != nil {
		v := Value{Enabled: state.Override.Enabled, Variant: state.Override.Variant}
		if v.Variant == nil {
			v.Variant = state.GlobalVariant
		}
		return v
	}
	return Value{Enabled: state.GlobalEnabled, Variant: state.GlobalVariant}
}

type cached struct {
	val Value
	at  time.Time
}

// InvalidationMessage Flag 缓存失效广播消息（频道 <keyPrefix>:flags:invalidate，JSON）。
// TenantID 为空表示全局失效（清空全部缓存）；Key 为空表示该范围下全部开关。
type InvalidationMessage struct {
	Type     string `json:"type"`
	TenantID string `json:"tenant_id,omitempty"`
	Key      string `json:"key,omitempty"`
	Origin   string `json:"origin,omitempty"`
	At       string `json:"at,omitempty"`
}

const (
	invalidateMsgType = "flags.invalidate"
	// 失效消息幂等（只清缓存）：队列满时丢弃不影响正确性，最坏由 30s TTL 兜底。
	publishQueueSize  = 32
	publishTimeout    = 500 * time.Millisecond
	redisWarnInterval = 30 * time.Second
	// 写路径（Update/SetTenantOverride）常位于调用方事务内：Update 返回后调用方才提交，
	// 稍延迟广播可避免其他实例在提交前回源读到旧值并重新缓存（消息幂等，延迟不影响正确性）。
	writeBroadcastDelay = 50 * time.Millisecond
	subscribeBackoffMin = 200 * time.Millisecond
	subscribeBackoffMax = 5 * time.Second
)

type publishRequest struct {
	msg   InvalidationMessage
	delay time.Duration
}

// Service 开关服务。
type Service struct {
	d     *db.DB
	ttl   time.Duration
	mu    sync.RWMutex
	cache map[string]cached
	now   func() time.Time

	// Redis 失效广播（可选；rdb 为 nil 时行为与 0.1.0 进程内缓存完全一致）。
	rdb        redis.UniversalClient
	channel    string
	origin     string
	ctx        context.Context
	cancel     context.CancelFunc
	ready      chan struct{}
	readyOnce  sync.Once
	publishCh  chan publishRequest
	pubMu      sync.Mutex
	pubsub     *redis.PubSub
	warnMu     sync.Mutex
	lastWarn   time.Time
	suppressed int
	closeOnce  sync.Once
}

// NewService 创建开关服务（缓存 TTL 30s，仅进程内缓存）。
func NewService(d *db.DB) *Service {
	return &Service{d: d, ttl: 30 * time.Second, cache: map[string]cached{}, now: time.Now}
}

// NewServiceWithRedis 创建开关服务并启用 Redis 失效广播（ADR-021 b，DEBT-M1-001）。
// rdb 为 nil 时等价于 NewService；keyPrefix 为全局 key 前缀（频道 <keyPrefix>:flags:invalidate）。
// 订阅在后台 goroutine 中进行，Redis 不可达时退避重试，不阻塞 Evaluate/Update 的 DB 语义。
func NewServiceWithRedis(d *db.DB, rdb redis.UniversalClient, keyPrefix string) *Service {
	s := NewService(d)
	if rdb == nil {
		return s
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.rdb = rdb
	s.channel = InvalidationChannel(keyPrefix)
	s.origin = ids.RandomToken(6)
	s.ctx = ctx
	s.cancel = cancel
	s.ready = make(chan struct{})
	s.publishCh = make(chan publishRequest, publishQueueSize)
	go s.publishLoop()
	go s.subscribeLoop()
	return s
}

// InvalidationChannel 返回全局 flag 失效广播频道名：<keyPrefix>:flags:invalidate。
func InvalidationChannel(keyPrefix string) string {
	return redisx.GlobalKey(keyPrefix, "flags", "invalidate")
}

// SubscriptionReady 返回首次成功订阅失效频道后关闭的 channel；未启用 Redis 时返回已关闭 channel。
func (s *Service) SubscriptionReady() <-chan struct{} {
	if s.ready == nil {
		closed := make(chan struct{})
		close(closed)
		return closed
	}
	return s.ready
}

// Close 停止广播订阅与发布 goroutine（不关闭共享 Redis 客户端）；可重复调用。
func (s *Service) Close() {
	if s.cancel == nil {
		return
	}
	s.closeOnce.Do(func() {
		s.cancel()
		s.pubMu.Lock()
		ps := s.pubsub
		s.pubMu.Unlock()
		if ps != nil {
			_ = ps.Close()
		}
	})
}

// Invalidate 清空进程内缓存（开关更新后调用）；启用 Redis 时同时向其它实例广播失效消息。
// 本地清空同步完成；广播异步执行，Redis 故障不影响调用方。
func (s *Service) Invalidate() {
	s.invalidateAndBroadcast("", "", 0)
}

// invalidateAfterWrite 写路径后的失效：本地缓存立即清空，广播稍延迟（见 writeBroadcastDelay）。
func (s *Service) invalidateAfterWrite(tenantID, key string) {
	s.invalidateAndBroadcast(tenantID, key, writeBroadcastDelay)
}

func (s *Service) invalidateAndBroadcast(tenantID, key string, delay time.Duration) {
	s.clear("", "")
	if s.rdb == nil || s.publishCh == nil {
		return
	}
	req := publishRequest{msg: InvalidationMessage{TenantID: tenantID, Key: key}, delay: delay}
	select {
	case s.publishCh <- req:
	default:
		// 队列满：失效消息幂等且被 TTL 30s 兜底，非阻塞丢弃。
	}
}

// clear 清理本地缓存：tenantID 为空清空全部；key 为空清理该租户全部开关。
func (s *Service) clear(tenantID, key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if tenantID == "" {
		s.cache = map[string]cached{}
		return
	}
	if key != "" {
		delete(s.cache, tenantID+"|"+key)
		return
	}
	prefix := tenantID + "|"
	for k := range s.cache {
		if strings.HasPrefix(k, prefix) {
			delete(s.cache, k)
		}
	}
}

func (s *Service) publishLoop() {
	for {
		select {
		case <-s.ctx.Done():
			return
		case req := <-s.publishCh:
			if req.delay > 0 {
				timer := time.NewTimer(req.delay)
				select {
				case <-s.ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
			}
			s.publish(req.msg)
		}
	}
}

func (s *Service) publish(msg InvalidationMessage) {
	msg.Type = invalidateMsgType
	msg.Origin = s.origin
	msg.At = time.Now().UTC().Format(time.RFC3339Nano)
	payload, err := json.Marshal(msg)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), publishTimeout)
	defer cancel()
	if err := s.rdb.Publish(ctx, s.channel, payload).Err(); err != nil {
		s.warnThrottled("feature flag invalidation publish failed; peers rely on 30s TTL", err)
	}
}

func (s *Service) subscribeLoop() {
	backoff := subscribeBackoffMin
	for {
		if s.ctx.Err() != nil {
			return
		}
		pubsub := s.rdb.Subscribe(s.ctx, s.channel)
		s.pubMu.Lock()
		s.pubsub = pubsub
		s.pubMu.Unlock()
		// 等待订阅确认后再置就绪，确保之后发布的失效消息不会丢失。
		if _, err := pubsub.Receive(s.ctx); err != nil {
			s.clearPubsub(pubsub)
			if s.ctx.Err() != nil {
				return
			}
			s.warnThrottled("feature flag invalidation subscribe failed; retrying", err)
			if !sleepCtx(s.ctx, backoff) {
				return
			}
			if backoff *= 2; backoff > subscribeBackoffMax {
				backoff = subscribeBackoffMax
			}
			continue
		}
		backoff = subscribeBackoffMin
		s.readyOnce.Do(func() { close(s.ready) })
		for {
			msg, err := pubsub.ReceiveMessage(s.ctx)
			if err != nil {
				if s.ctx.Err() != nil {
					s.clearPubsub(pubsub)
					return
				}
				s.warnThrottled("feature flag invalidation subscription interrupted; resubscribing", err)
				break
			}
			s.handleMessage([]byte(msg.Payload))
		}
		s.clearPubsub(pubsub)
		if !sleepCtx(s.ctx, backoff) {
			return
		}
	}
}

func (s *Service) clearPubsub(pubsub *redis.PubSub) {
	s.pubMu.Lock()
	if s.pubsub == pubsub {
		s.pubsub = nil
	}
	s.pubMu.Unlock()
	_ = pubsub.Close()
}

// handleMessage 处理收到的失效消息：只清本地缓存，绝不再次发布（无自触发循环）。
// 无法解析的消息保守地视为全局失效；未知类型忽略。
func (s *Service) handleMessage(payload []byte) {
	var msg InvalidationMessage
	if err := json.Unmarshal(payload, &msg); err != nil {
		s.clear("", "")
		return
	}
	if msg.Type != invalidateMsgType {
		return
	}
	s.clear(msg.TenantID, msg.Key)
}

func (s *Service) warnThrottled(msg string, err error) {
	s.warnMu.Lock()
	now := time.Now()
	if now.Sub(s.lastWarn) < redisWarnInterval {
		s.suppressed++
		s.warnMu.Unlock()
		return
	}
	suppressed := s.suppressed
	s.suppressed = 0
	s.lastWarn = now
	s.warnMu.Unlock()
	if suppressed > 0 {
		slog.Warn(msg, "error", err, "suppressed", suppressed)
		return
	}
	slog.Warn(msg, "error", err)
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// Evaluate 评估开关（读缓存，未命中回源数据库；出错时返回默认安全值）。
func (s *Service) Evaluate(ctx context.Context, tenantID, key string) Value {
	ck := tenantID + "|" + key
	now := s.now()
	s.mu.RLock()
	c, ok := s.cache[ck]
	s.mu.RUnlock()
	if ok && now.Sub(c.at) < s.ttl {
		return c.val
	}
	val, err := s.load(ctx, tenantID, key, now)
	if err != nil {
		slog.Warn("feature flag load failed; using default", "key", key, "error", err)
		return Value{Enabled: Default(key)}
	}
	s.mu.Lock()
	s.cache[ck] = cached{val: val, at: now}
	s.mu.Unlock()
	return val
}

func (s *Service) load(ctx context.Context, tenantID, key string, now time.Time) (Value, error) {
	var globalEnabled bool
	var globalVariantRaw, overrideVariantRaw []byte
	var expiresAt *time.Time
	var overrideEnabled *bool
	err := s.d.Q(ctx).QueryRow(ctx, `
		SELECT f.enabled, f.variant, f.expires_at, o.enabled, o.variant
		FROM platform.feature_flags f
		LEFT JOIN platform.feature_flag_tenant_overrides o
		       ON o.key = f.key AND o.tenant_id = $1::uuid
		WHERE f.key = $2`, tenantID, key).Scan(&globalEnabled, &globalVariantRaw, &expiresAt, &overrideEnabled, &overrideVariantRaw)
	if err != nil {
		if db.IsNoRows(err) {
			return Value{Enabled: Default(key)}, nil
		}
		return Value{}, err
	}
	st := State{GlobalEnabled: globalEnabled, GlobalVariant: decodeVariant(globalVariantRaw), ExpiresAt: expiresAt}
	if overrideEnabled != nil {
		st.Override = &Override{Enabled: *overrideEnabled, Variant: decodeVariant(overrideVariantRaw)}
	}
	return Resolve(st, now), nil
}

func decodeVariant(raw []byte) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	return m
}

// List 列出全部开关（管理端，合并当前租户覆盖）。
func (s *Service) List(ctx context.Context, tenantID string) ([]Flag, error) {
	rows, err := s.d.Q(ctx).Query(ctx, `
		SELECT f.key, f.description, f.owner, f.client_visible,
		       COALESCE(o.enabled, f.enabled), COALESCE(o.variant, f.variant),
		       f.expires_at,
		       GREATEST(f.updated_at, COALESCE(o.updated_at, f.updated_at)),
		       COALESCE(o.updated_by, f.updated_by)
		FROM platform.feature_flags f
		LEFT JOIN platform.feature_flag_tenant_overrides o
		       ON o.key = f.key AND o.tenant_id = $1::uuid
		ORDER BY f.key`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Flag{}
	for rows.Next() {
		var f Flag
		var variantRaw []byte
		var updatedBy *string
		if err := rows.Scan(&f.Key, &f.Description, &f.Owner, &f.ClientVisible, &f.Enabled, &variantRaw, &f.ExpiresAt, &f.UpdatedAt, &updatedBy); err != nil {
			return nil, err
		}
		f.Variant = decodeVariant(variantRaw)
		if updatedBy != nil {
			s := strings.ToLower(*updatedBy)
			f.UpdatedBy = &s
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// ClientFlag 下发给客户端的开关。
type ClientFlag struct {
	Enabled bool           `json:"enabled"`
	Variant map[string]any `json:"variant,omitempty"`
}

// ClientFlags 返回 client_visible 开关的评估结果（公开 API /api/v1/meta/flags）。
func (s *Service) ClientFlags(ctx context.Context, tenantID string) (map[string]ClientFlag, error) {
	rows, err := s.d.Q(ctx).Query(ctx, `
		SELECT f.key, f.enabled, f.variant, f.expires_at, o.enabled, o.variant
		FROM platform.feature_flags f
		LEFT JOIN platform.feature_flag_tenant_overrides o
		       ON o.key = f.key AND o.tenant_id = $1::uuid
		WHERE f.client_visible = TRUE
		ORDER BY f.key`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	now := s.now()
	out := map[string]ClientFlag{}
	for rows.Next() {
		var key string
		var globalEnabled bool
		var globalVariantRaw, overrideVariantRaw []byte
		var expiresAt *time.Time
		var overrideEnabled *bool
		if err := rows.Scan(&key, &globalEnabled, &globalVariantRaw, &expiresAt, &overrideEnabled, &overrideVariantRaw); err != nil {
			return nil, err
		}
		st := State{GlobalEnabled: globalEnabled, GlobalVariant: decodeVariant(globalVariantRaw), ExpiresAt: expiresAt}
		if overrideEnabled != nil {
			st.Override = &Override{Enabled: *overrideEnabled, Variant: decodeVariant(overrideVariantRaw)}
		}
		v := Resolve(st, now)
		out[key] = ClientFlag{Enabled: v.Enabled, Variant: v.Variant}
	}
	return out, rows.Err()
}

// UpdateInput 更新开关入参。
type UpdateInput struct {
	Enabled       bool
	Description   *string
	Owner         *string
	ClientVisible *bool
	Variant       map[string]any
	ClearVariant  bool
	ExpiresAt     *time.Time
	UpdatedBy     string
}

// Get 读取单个开关（管理端）。
func (s *Service) Get(ctx context.Context, tenantID, key string) (*Flag, error) {
	list, err := s.List(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].Key == key {
			return &list[i], nil
		}
	}
	return nil, apperr.NotFound("feature flag not found")
}

// Update 更新开关全局配置（不清除租户覆盖），返回更新后的开关；调用方负责写审计。
func (s *Service) Update(ctx context.Context, tenantID, key string, in UpdateInput) (*Flag, error) {
	if !IsRegistered(key) {
		return nil, apperr.NotFound("feature flag not registered")
	}
	var variant any
	if in.ClearVariant {
		variant = nil
	} else if in.Variant != nil {
		b, err := json.Marshal(in.Variant)
		if err != nil {
			return nil, apperr.InvalidFormat("variant", "invalid JSON")
		}
		variant = string(b)
	}
	var updatedBy any
	if in.UpdatedBy != "" {
		updatedBy = in.UpdatedBy
	}
	tag, err := s.d.Q(ctx).Exec(ctx, `
		UPDATE platform.feature_flags
		SET enabled = $2,
		    variant = CASE WHEN $3::text IS NULL THEN variant ELSE $3::jsonb END,
		    description = COALESCE($4, description),
		    owner = COALESCE($5, owner),
		    client_visible = COALESCE($6, client_visible),
		    expires_at = $7,
		    updated_at = now(),
		    updated_by = $8::uuid
		WHERE key = $1`,
		key, in.Enabled, variant, in.Description, in.Owner, in.ClientVisible, in.ExpiresAt, updatedBy)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, apperr.NotFound("feature flag not found")
	}
	// 租户覆盖优先于全局：修改全局默认值不清除租户覆盖（覆盖需通过 SetTenantOverride 显式调整）。
	s.invalidateAfterWrite("", key)
	return s.Get(ctx, tenantID, key)
}

// SetTenantOverride 设置租户级覆盖（供后续版本/运维使用）。
func (s *Service) SetTenantOverride(ctx context.Context, tenantID, key string, enabled bool, variant map[string]any, updatedBy string) error {
	if !IsRegistered(key) {
		return apperr.NotFound("feature flag not registered")
	}
	var vb any
	if variant != nil {
		b, err := json.Marshal(variant)
		if err != nil {
			return apperr.InvalidFormat("variant", "invalid JSON")
		}
		vb = string(b)
	}
	var by any
	if updatedBy != "" {
		by = updatedBy
	}
	_, err := s.d.Q(ctx).Exec(ctx, `
		INSERT INTO platform.feature_flag_tenant_overrides (tenant_id, key, enabled, variant, updated_at, updated_by)
		VALUES ($1::uuid, $2, $3, $4::jsonb, now(), $5::uuid)
		ON CONFLICT (tenant_id, key) DO UPDATE SET enabled = EXCLUDED.enabled, variant = EXCLUDED.variant, updated_at = now(), updated_by = EXCLUDED.updated_by`,
		tenantID, key, enabled, vb, by)
	if err != nil {
		return err
	}
	s.invalidateAfterWrite(tenantID, key)
	return nil
}
