// spec: UC-INFRA-002, UC-INFRA-004
package ratelimit

import (
	"testing"
	"time"

	"niceshoply/api/internal/platform/redisx"
)

func TestRedisLimiterNilClientUsesProcessLimiter(t *testing.T) {
	var _ Store = NewRedisLimiter(nil, 3, time.Minute)
	l := NewRedisLimiter(nil, 3, time.Minute)
	now := time.Now()
	key := "t:tenant-a:ratelimit:login:customer:127.0.0.1:abc"
	for i := 0; i < 3; i++ {
		if blocked, _ := l.Blocked(key, now); blocked {
			t.Fatalf("blocked too early at attempt %d", i)
		}
		l.Fail(key, now)
	}
	blocked, retry := l.Blocked(key, now)
	if !blocked || retry <= 0 {
		t.Fatalf("expected blocked after max failures, got blocked=%v retry=%v", blocked, retry)
	}
	if blocked, _ := l.Blocked("t:tenant-a:ratelimit:login:customer:127.0.0.1:other", now); blocked {
		t.Fatal("limiter must be scoped per key")
	}
	if blocked, _ := l.Blocked(key, now.Add(2*time.Minute)); blocked {
		t.Fatal("limiter should reset after window")
	}
	l.Reset(key)
	if blocked, _ := l.Blocked(key, now); blocked {
		t.Fatal("reset should clear failures")
	}
}

func TestRedisLimiterFallbackWhenRedisUnreachable(t *testing.T) {
	rdb, err := redisx.New("redis://127.0.0.1:1/0", "niceshoply_test")
	if err != nil || rdb == nil {
		t.Fatalf("build unreachable client: client=%v err=%v", rdb, err)
	}
	defer rdb.Close()
	l := NewRedisLimiter(rdb, 2, time.Minute)
	key := redisx.Key("00000000-0000-7000-8000-000000000001", "ratelimit", "login", "fallback")
	now := time.Now()
	start := time.Now()
	if blocked, _ := l.Blocked(key, now); blocked {
		t.Fatal("fresh key must not be blocked")
	}
	l.Fail(key, now)
	l.Fail(key, now)
	blocked, retry := l.Blocked(key, now)
	if !blocked || retry <= 0 {
		t.Fatalf("fallback limiter should block after max failures: blocked=%v retry=%v", blocked, retry)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("unreachable redis made limiter block too long: %v", elapsed)
	}
	l.Reset(key)
	if blocked, _ := l.Blocked(key, now); blocked {
		t.Fatal("reset should clear fallback failures")
	}
	// 空 key 属于调用方错误：不得访问 Redis，直接走进程内回退。
	if blocked, _ := l.Blocked("", now); blocked {
		t.Fatal("empty key should not be blocked")
	}
	l.Fail("", now)
	l.Fail("", now)
	if blocked, _ := l.Blocked("", now); !blocked {
		t.Fatal("empty key fallback should still rate limit")
	}
}

func TestRedisLimiterRetriesAfterCooldown(t *testing.T) {
	rdb, err := redisx.New("redis://127.0.0.1:1/0", "niceshoply_test")
	if err != nil || rdb == nil {
		t.Fatalf("build unreachable client: client=%v err=%v", rdb, err)
	}
	defer rdb.Close()
	l := NewRedisLimiter(rdb, 2, time.Minute)
	key := redisx.Key("00000000-0000-7000-8000-000000000002", "ratelimit", "login", "cooldown")
	// 首次调用触发 Redis 错误 → 进入熔断冷却期，期间直接走进程内回退。
	if blocked, _ := l.Blocked(key, time.Now()); blocked {
		t.Fatal("fresh key must not be blocked")
	}
	if l.useRedis(key) {
		t.Fatal("limiter should be in fallback cooldown after redis error")
	}
	// 冷却期结束：下一次调用重新尝试 Redis（恢复后自动回到 Redis 路径）。
	l.downUntil.Store(time.Now().Add(-time.Millisecond).UnixNano())
	if !l.useRedis(key) {
		t.Fatal("limiter should probe redis again after cooldown expires")
	}
}
