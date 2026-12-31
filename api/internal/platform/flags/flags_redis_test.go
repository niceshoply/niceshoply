// spec: UC-INFRA-001, UC-INFRA-005
package flags

import (
	"testing"
	"time"
)

func TestInvalidationChannelNaming(t *testing.T) {
	if got, want := InvalidationChannel("niceshoply"), "niceshoply:flags:invalidate"; got != want {
		t.Fatalf("InvalidationChannel=%q want %q", got, want)
	}
	if got, want := InvalidationChannel(""), "niceshoply:flags:invalidate"; got != want {
		t.Fatalf("InvalidationChannel empty prefix=%q want %q", got, want)
	}
	if got, want := InvalidationChannel("custom"), "custom:flags:invalidate"; got != want {
		t.Fatalf("InvalidationChannel custom=%q want %q", got, want)
	}
}

func TestInvalidationMessageScopedCacheClear(t *testing.T) {
	s := NewServiceWithRedis(nil, nil, "niceshoply")
	now := time.Now()
	seed := func() {
		s.cache = map[string]cached{
			"tenant-a|" + CatalogSearchV2:  {val: Value{Enabled: true}, at: now},
			"tenant-a|" + StorefrontNewNav: {val: Value{Enabled: true}, at: now},
			"tenant-b|" + CatalogSearchV2:  {val: Value{Enabled: true}, at: now},
		}
	}
	has := func(tenantID, key string) bool {
		_, ok := s.cache[tenantID+"|"+key]
		return ok
	}
	// 未知类型消息忽略，不清缓存
	seed()
	s.handleMessage([]byte(`{"type":"other.event","tenant_id":"tenant-a"}`))
	if len(s.cache) != 3 {
		t.Fatalf("unknown message type must not clear cache: %v", s.cache)
	}
	// 租户 + 单 key 失效：只删对应条目
	seed()
	s.handleMessage([]byte(`{"type":"flags.invalidate","tenant_id":"tenant-a","key":"` + CatalogSearchV2 + `"}`))
	if has("tenant-a", CatalogSearchV2) {
		t.Fatal("scoped message must clear matching tenant+key")
	}
	if !has("tenant-a", StorefrontNewNav) || !has("tenant-b", CatalogSearchV2) {
		t.Fatal("scoped message must not clear unrelated entries")
	}
	// 租户级失效（无 key）：清理该租户全部开关，不影响其它租户
	seed()
	s.handleMessage([]byte(`{"type":"flags.invalidate","tenant_id":"tenant-a"}`))
	if has("tenant-a", CatalogSearchV2) || has("tenant-a", StorefrontNewNav) {
		t.Fatal("tenant-scoped message must clear all keys of that tenant")
	}
	if !has("tenant-b", CatalogSearchV2) {
		t.Fatal("tenant-scoped message must not clear other tenants")
	}
	// 全局失效（无 tenant_id）：清空全部
	seed()
	s.handleMessage([]byte(`{"type":"flags.invalidate"}`))
	if len(s.cache) != 0 {
		t.Fatalf("global invalidation must clear all cache, left %v", s.cache)
	}
	// 无法解析的消息保守清空全部
	seed()
	s.handleMessage([]byte(`not-json`))
	if len(s.cache) != 0 {
		t.Fatalf("malformed message must conservatively clear all cache, left %v", s.cache)
	}
}

func TestServiceWithNilRedisIsSafe(t *testing.T) {
	s := NewServiceWithRedis(nil, nil, "niceshoply")
	select {
	case <-s.SubscriptionReady():
	case <-time.After(time.Second):
		t.Fatal("SubscriptionReady should be closed when Redis is disabled")
	}
	s.Invalidate() // 不应 panic
	s.Close()
	s.Close() // 幂等
	if s.cache == nil {
		t.Fatal("cache map must remain initialized")
	}
}
