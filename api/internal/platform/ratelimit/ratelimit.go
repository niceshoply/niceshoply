// Package ratelimit 提供进程内固定窗口限流（用于登录/回调等高频失败防护）。
package ratelimit

import (
	"sync"
	"time"
)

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
