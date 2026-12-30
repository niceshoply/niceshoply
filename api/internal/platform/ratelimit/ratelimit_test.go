// spec: UC-AUTH-005
package ratelimit

import (
	"testing"
	"time"
)

func TestLimiterBlocksAfterMaxFailures(t *testing.T) {
	now := time.Now()
	l := New(3, time.Minute)
	key := "login:127.0.0.1:abc"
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
	// 其他键不受影响
	if blocked, _ := l.Blocked("login:127.0.0.1:other", now); blocked {
		t.Fatal("limiter must be scoped per key")
	}
	// 窗口过后恢复
	if blocked, _ := l.Blocked(key, now.Add(2*time.Minute)); blocked {
		t.Fatal("limiter should reset after window")
	}
	// Reset 立即解除
	l.Reset(key)
	if blocked, _ := l.Blocked(key, now); blocked {
		t.Fatal("reset should clear failures")
	}
}
