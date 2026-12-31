// Package redisx 封装 Redis 客户端创建与 key 命名规范（ADR-021 a/b、ADR-012）。
//
// 命名约定：
//   - 租户级 key 统一为 t:{tenant_id}:<业务段...>（Key），禁止裸 key 跨租户共享；
//   - 非租户级（全局）key 为 <prefix>:<业务段...>（GlobalKey），prefix 取配置 RedisKeyPrefix（默认 niceshoply）。
package redisx

import (
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	// DisabledValue REDIS_URL 取该值（不区分大小写）表示禁用 Redis 适配。
	DisabledValue = "off"
	// DefaultKeyPrefix 未配置全局 key 前缀时的默认值。
	DefaultKeyPrefix = "niceshoply"

	// 短超时与有限重试：Redis 不可达时快速失败，由调用方回退到进程内/DB 行为，避免拖慢请求。
	DefaultDialTimeout  = 300 * time.Millisecond
	DefaultReadTimeout  = 300 * time.Millisecond
	DefaultWriteTimeout = 300 * time.Millisecond
	DefaultMaxRetries   = 1
)

// Disabled 判断 rawURL 是否表示禁用 Redis（空或 "off"）。
func Disabled(rawURL string) bool {
	s := strings.TrimSpace(rawURL)
	return s == "" || strings.EqualFold(s, DisabledValue)
}

// New 根据 rawURL 创建 Redis 客户端。
//
// rawURL 为空或 "off" 时返回 (nil, nil)，调用方必须回退到进程内/DB 行为。
// 客户端为惰性连接（首次命令才建连），带短超时与有限重试；keyPrefix 仅用于设置连接名便于在
// Redis CLIENT LIST 中识别来源，key 的构造统一走 Key/GlobalKey。
func New(rawURL, keyPrefix string) (*redis.Client, error) {
	if Disabled(rawURL) {
		return nil, nil
	}
	opts, err := redis.ParseURL(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, err
	}
	opts.DialTimeout = DefaultDialTimeout
	opts.ReadTimeout = DefaultReadTimeout
	opts.WriteTimeout = DefaultWriteTimeout
	opts.MaxRetries = DefaultMaxRetries
	opts.DialerRetries = 1
	opts.ClientName = normalizePrefix(keyPrefix) + ":niceshoply-api"
	return redis.NewClient(opts), nil
}

// Key 构造租户级 key：t:{tenantID}:<parts 用 : 连接>。
// tenantID 为空或全空白时返回空串：调用方必须视为不可用，禁止以空租户共享 key（ADR-012）。
func Key(tenantID string, parts ...string) string {
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		return ""
	}
	segs := make([]string, 0, len(parts)+2)
	segs = append(segs, "t", tenantID)
	segs = append(segs, parts...)
	return strings.Join(segs, ":")
}

// GlobalKey 构造非租户级全局 key：<prefix>:<parts 用 : 连接>。
// prefix 为空时回落 DefaultKeyPrefix；两端多余冒号会被去除。
func GlobalKey(prefix string, parts ...string) string {
	segs := make([]string, 0, len(parts)+1)
	segs = append(segs, normalizePrefix(prefix))
	segs = append(segs, parts...)
	return strings.Join(segs, ":")
}

func normalizePrefix(prefix string) string {
	p := strings.Trim(strings.TrimSpace(prefix), ":")
	if p == "" {
		return DefaultKeyPrefix
	}
	return p
}
