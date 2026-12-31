// Package ratelimit 提供固定窗口限流（用于登录/回调等高频失败防护）：进程内实现 Limiter 与 Redis 分布式实现 RedisLimiter。
package ratelimit

import (
	"sync"
	"time"
)

// Store 限流器接口：进程内 Limiter 与分布式 RedisLimiter 均实现，供调用方按配置切换实现（ADR-021 a）。
type Store interface {
	Blocked(key string, now time.Time) (bool, time.Duration)
	Fail(key string, now time.Time)
	Reset(key string)
}

type entry struct {
	count int
	reset time.Time
}

// Limiter 固定窗口计数器。
type Limiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	hits   map[string]*entry
}

var _ Store = (*Limiter)(nil)

// New 创建限流器：窗口内最多 max 次。
func New(max int, window time.Duration) *Limiter {
	return &Limiter{max: max, window: window, hits: map[string]*entry{}}
}

// Blocked 判断 key 是否被限流；返回剩余等待时间。
func (l *Limiter) Blocked(key string, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.hits[key]
	if !ok || now.After(e.reset) {
		return false, 0
	}
	if e.count >= l.max {
		return true, e.reset.Sub(now)
	}
	return false, 0
}

// Fail 记录一次失败。
func (l *Limiter) Fail(key string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.hits[key]
	if !ok || now.After(e.reset) {
		l.hits[key] = &entry{count: 1, reset: now.Add(l.window)}
		return
	}
	e.count++
	if len(l.hits) > 50000 {
		for k, v := range l.hits {
			if now.After(v.reset) {
				delete(l.hits, k)
			}
		}
	}
}

// Reset 清除 key 的失败计数（成功后调用）。
func (l *Limiter) Reset(key string) {
	l.mu.Lock()
	delete(l.hits, key)
	l.mu.Unlock()
}
