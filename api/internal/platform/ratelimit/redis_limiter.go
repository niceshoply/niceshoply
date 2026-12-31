package ratelimit

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	// redisOpTimeout 单次 Redis 限流操作超时（与 redisx 的短超时一致，避免 Redis 故障拖慢登录请求）。
	redisOpTimeout = 500 * time.Millisecond
	// redisFallbackCooldown Redis 出错后的熔断冷却期：期间直接走进程内限流器，不再尝试 Redis；
	// 冷却结束后的下一次调用会重新探测 Redis，成功即自动回到 Redis 路径。
	redisFallbackCooldown = 5 * time.Second
	// redisWarnInterval 降级 warn 日志的最小间隔（避免刷屏）。
	redisWarnInterval = 30 * time.Second
)

// 固定窗口原子脚本：读取计数并返回剩余 TTL；若计数已达 max 且 TTL 为正则阻止。
// 计数达到上限但 key 无过期时间（异常残留）时自愈删除，避免永久封禁。
var redisFixedWindowBlockedScript = redis.NewScript(`
local c = tonumber(redis.call('GET', KEYS[1]) or '0')
if c >= tonumber(ARGV[1]) then
  local ttl = redis.call('PTTL', KEYS[1])
  if ttl > 0 then
    return {1, ttl}
  end
  redis.call('DEL', KEYS[1])
end
return {0, 0}
`)

// 固定窗口原子脚本：INCR 并在首次计数（或缺失 TTL）时设置 PEXPIRE，保证无过期残留。
var redisFixedWindowFailScript = redis.NewScript(`
local c = redis.call('INCR', KEYS[1])
if c == 1 or redis.call('PTTL', KEYS[1]) < 0 then
  redis.call('PEXPIRE', KEYS[1], ARGV[1])
end
return c
`)

// RedisLimiter 基于 Redis 固定窗口计数的分布式限流器，语义与进程内 Limiter 一致：
// 窗口从首次 Fail 起算，窗口内失败次数达到 max 后 Blocked 返回 true 与剩余等待时间。
//
// key 由调用方传入完整 Redis key（租户级 key 经 redisx.Key 构造，以 t:{tenant_id}: 开头）。
// 降级：rdb 为 nil、key 为空或 Redis 操作失败/超时时回退到进程内 Limiter；Redis 恢复后自动切回。
type RedisLimiter struct {
	rdb      redis.UniversalClient
	max      int
	window   time.Duration
	fallback *Limiter

	downUntil atomic.Int64 // UnixNano；0 或已过期表示可尝试 Redis
	warnMu    sync.Mutex
	lastWarn  time.Time
}

var _ Store = (*RedisLimiter)(nil)

// NewRedisLimiter 创建 Redis 限流器；rdb 为 nil 时等价于进程内限流器。
func NewRedisLimiter(rdb redis.UniversalClient, max int, window time.Duration) *RedisLimiter {
	return &RedisLimiter{rdb: rdb, max: max, window: window, fallback: New(max, window)}
}

// Blocked 判断 key 是否被限流；返回剩余等待时间。
func (l *RedisLimiter) Blocked(key string, now time.Time) (bool, time.Duration) {
	if !l.useRedis(key) {
		return l.fallback.Blocked(key, now)
	}
	ctx, cancel := context.WithTimeout(context.Background(), redisOpTimeout)
	defer cancel()
	res, err := redisFixedWindowBlockedScript.Run(ctx, l.rdb, []string{key}, l.max).Int64Slice()
	if err != nil {
		l.markDown("blocked", err)
		return l.fallback.Blocked(key, now)
	}
	l.markHealthy()
	if len(res) >= 2 && res[0] == 1 {
		ttl := time.Duration(res[1]) * time.Millisecond
		if ttl <= 0 {
			ttl = time.Millisecond
		}
		return true, ttl
	}
	return false, 0
}

// Fail 记录一次失败（Redis INCR + 首次设置窗口过期；失败时回退进程内计数）。
func (l *RedisLimiter) Fail(key string, now time.Time) {
	if !l.useRedis(key) {
		l.fallback.Fail(key, now)
		return
	}
	windowMs := l.window.Milliseconds()
	if windowMs < 1 {
		windowMs = 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), redisOpTimeout)
	defer cancel()
	if err := redisFixedWindowFailScript.Run(ctx, l.rdb, []string{key}, windowMs).Err(); err != nil {
		l.markDown("fail", err)
		l.fallback.Fail(key, now)
		return
	}
	l.markHealthy()
}

// Reset 清除 key 的失败计数（成功后调用）。
func (l *RedisLimiter) Reset(key string) {
	// 同时清本地回退计数，避免 Redis 故障期间残留旧计数。
	l.fallback.Reset(key)
	if !l.useRedis(key) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), redisOpTimeout)
	defer cancel()
	if err := l.rdb.Del(ctx, key).Err(); err != nil {
		l.markDown("reset", err)
		return
	}
	l.markHealthy()
}

func (l *RedisLimiter) useRedis(key string) bool {
	if l == nil || l.rdb == nil || key == "" {
		return false
	}
	until := l.downUntil.Load()
	return until == 0 || time.Now().UnixNano() >= until
}

func (l *RedisLimiter) markHealthy() {
	l.downUntil.Store(0)
}

func (l *RedisLimiter) markDown(op string, err error) {
	now := time.Now()
	l.downUntil.Store(now.Add(redisFallbackCooldown).UnixNano())
	l.warnMu.Lock()
	if now.Sub(l.lastWarn) >= redisWarnInterval {
		l.lastWarn = now
		l.warnMu.Unlock()
		slog.Warn("rate limiter redis unavailable; falling back to in-process limiter", "op", op, "error", err)
		return
	}
	l.warnMu.Unlock()
}
