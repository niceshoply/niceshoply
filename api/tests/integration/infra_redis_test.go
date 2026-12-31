//go:build integration

// spec: UC-INFRA-001, UC-INFRA-002, UC-INFRA-003, UC-INFRA-004, UC-INFRA-005
package integration

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	identityapp "niceshoply/api/internal/identity/app"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/flags"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/ratelimit"
	"niceshoply/api/internal/platform/redisx"
	"niceshoply/api/internal/platform/tenant"
)

func w8Suffix() string {
	return strings.ReplaceAll(ids.New(), "-", "")[20:]
}

func w8RedisURL(t *testing.T) string {
	t.Helper()
	u := strings.TrimSpace(os.Getenv("TEST_REDIS_URL"))
	if u == "" {
		t.Fatalf("TEST_REDIS_URL is required for infra redis integration tests (must not skip)")
	}
	return u
}

// w8NewRedis 创建指向测试 Redis 的客户端并确认可达（不可达直接失败，不 skip）。
func w8NewRedis(t *testing.T) *redis.Client {
	t.Helper()
	u := w8RedisURL(t)
	rdb, err := redisx.New(u, "niceshoply_w8_test")
	if err != nil || rdb == nil {
		t.Fatalf("create redis client: client=%v err=%v", rdb, err)
	}
	t.Cleanup(func() { _ = rdb.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := rdb.Ping(ctx).Err(); err != nil {
		t.Fatalf("TEST_REDIS_URL unreachable: %v", err)
	}
	return rdb
}

func w8ScanKeys(t *testing.T, rdb *redis.Client, pattern string) []string {
	t.Helper()
	ctx := context.Background()
	cursor := uint64(0)
	var out []string
	for {
		keys, next, err := rdb.Scan(ctx, cursor, pattern, 100).Result()
		if err != nil {
			t.Fatalf("redis scan %q: %v", pattern, err)
		}
		out = append(out, keys...)
		cursor = next
		if cursor == 0 {
			break
		}
	}
	return out
}

// w8DeleteKeysByPattern 只删除本测试前缀下的 key（禁止 FLUSHDB/FLUSHALL，Redis 与其它测试共用）。
func w8DeleteKeysByPattern(t *testing.T, rdb *redis.Client, pattern string) {
	t.Helper()
	keys := w8ScanKeys(t, rdb, pattern)
	if len(keys) == 0 {
		return
	}
	if err := rdb.Del(context.Background(), keys...).Err(); err != nil {
		t.Fatalf("redis del keys %v: %v", keys, err)
	}
}

func w8WaitReady(t *testing.T, name string, s *flags.Service) {
	t.Helper()
	select {
	case <-s.SubscriptionReady():
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: flag invalidation subscription not ready within 5s", name)
	}
}

// UC-INFRA-001：多实例部署时，实例 A 更新开关后实例 B 的本地缓存经 Redis pub/sub 立即失效（远小于 30s TTL）。
func TestFlagInvalidationBroadcastAcrossInstances(t *testing.T) {
	rdb := w8NewRedis(t)
	prefix := "niceshoply_w8_" + w8Suffix()
	key := flags.CheckoutExpress
	ctx := tenant.WithTenant(context.Background(), tid())

	// 归位为关闭，避免受其它用例残留影响；结束时同样恢复。
	sqlExec(t, `UPDATE platform.feature_flags SET enabled = FALSE, expires_at = NULL WHERE key = $1`, key)
	t.Cleanup(func() {
		_, _ = env.db.Pool.Exec(context.Background(), `UPDATE platform.feature_flags SET enabled = FALSE, expires_at = NULL WHERE key = $1`, key)
	})

	svcA := flags.NewServiceWithRedis(env.db, rdb, prefix)
	svcB := flags.NewServiceWithRedis(env.db, rdb, prefix)
	t.Cleanup(svcA.Close)
	t.Cleanup(svcB.Close)
	w8WaitReady(t, "svcA", svcA)
	w8WaitReady(t, "svcB", svcB)

	// 预热两个实例缓存（相同租户+开关）
	for i := 0; i < 2; i++ {
		if v := svcA.Evaluate(ctx, tid(), key); v.Enabled {
			t.Fatal("flag should start disabled")
		}
		if v := svcB.Evaluate(ctx, tid(), key); v.Enabled {
			t.Fatal("flag should start disabled for instance B")
		}
	}
	// 绕过应用层直接改库：B 仍命中本地缓存（旧值），证明缓存已预热且 TTL（30s）未过期。
	sqlExec(t, `UPDATE platform.feature_flags SET enabled = TRUE WHERE key = $1`, key)
	if v := svcB.Evaluate(ctx, tid(), key); v.Enabled {
		t.Fatal("svcB served DB value instead of warm cache before invalidation broadcast")
	}

	// 实例 A 走真实更新方法：写库 + 清本地缓存 + 广播失效。
	start := time.Now()
	if _, err := svcA.Update(ctx, tid(), key, flags.UpdateInput{Enabled: true}); err != nil {
		t.Fatalf("svcA.Update: %v", err)
	}
	deadline := start.Add(2 * time.Second)
	for {
		if v := svcB.Evaluate(ctx, tid(), key); v.Enabled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("svcB did not observe updated flag within 2s (TTL is 30s, so broadcast invalidation failed)")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if elapsed := time.Since(start); elapsed >= 2*time.Second {
		t.Fatalf("broadcast invalidation took %v, want <2s", elapsed)
	}

	// 再次验证 Invalidate() 广播路径：直接改库关闭 → A.Invalidate() → B 缓存失效并读到新值。
	sqlExec(t, `UPDATE platform.feature_flags SET enabled = FALSE WHERE key = $1`, key)
	start = time.Now()
	svcA.Invalidate()
	deadline = start.Add(2 * time.Second)
	for {
		if v := svcB.Evaluate(ctx, tid(), key); !v.Enabled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("svcB did not observe Invalidate() broadcast within 2s")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// UC-INFRA-002：两个 RedisLimiter 实例共享固定窗口计数：A 失败达上限后 B 被阻止，A Reset 后解除，窗口过期自动恢复。
func TestRedisRateLimitSharedAcrossInstances(t *testing.T) {
	rdb := w8NewRedis(t)
	tenantID := ids.New()
	key := redisx.Key(tenantID, "ratelimit", "login", "customer", "203.0.113.10", w8Suffix())
	if key == "" || !strings.HasPrefix(key, "t:"+tenantID+":") {
		t.Fatalf("unexpected key %q", key)
	}
	t.Cleanup(func() { w8DeleteKeysByPattern(t, rdb, redisx.Key(tenantID, "ratelimit", "*")) })

	a := ratelimit.NewRedisLimiter(rdb, 3, time.Minute)
	b := ratelimit.NewRedisLimiter(rdb, 3, time.Minute)
	now := time.Now()
	for i := 0; i < 3; i++ {
		if blocked, _ := b.Blocked(key, now); blocked {
			t.Fatalf("blocked too early at attempt %d", i)
		}
		a.Fail(key, now)
	}
	blocked, retry := b.Blocked(key, now)
	if !blocked || retry <= 0 {
		t.Fatalf("shared limiter should block instance B after max failures on A: blocked=%v retry=%v", blocked, retry)
	}
	if blocked, _ := b.Blocked(key+"-other", now); blocked {
		t.Fatal("other key must not be affected")
	}
	// A Reset → B 立即解除
	a.Reset(key)
	if blocked, _ := b.Blocked(key, now); blocked {
		t.Fatal("reset on instance A must unblock instance B")
	}

	// 短窗口（200ms）验证窗口过期自动解除
	shortKey := redisx.Key(tenantID, "ratelimit", "short", w8Suffix())
	c := ratelimit.NewRedisLimiter(rdb, 2, 200*time.Millisecond)
	d := ratelimit.NewRedisLimiter(rdb, 2, 200*time.Millisecond)
	now2 := time.Now()
	c.Fail(shortKey, now2)
	c.Fail(shortKey, now2)
	if blocked, retry := d.Blocked(shortKey, now2); !blocked || retry <= 0 {
		t.Fatalf("short window should block before expiry: blocked=%v retry=%v", blocked, retry)
	}
	time.Sleep(300 * time.Millisecond)
	if blocked, _ := d.Blocked(shortKey, time.Now()); blocked {
		t.Fatal("fixed window should expire automatically after TTL")
	}
}

// UC-INFRA-003：租户级 Redis key 实际以 t:{tenant_id}: 开头；租户 A 被限流不影响租户 B。
func TestRedisRateLimitKeyPrefixAndTenantIsolation(t *testing.T) {
	rdb := w8NewRedis(t)
	tenantA, tenantB := ids.New(), ids.New()
	runID := w8Suffix()
	keyA := redisx.Key(tenantA, "ratelimit", "login", "customer", "203.0.113.20", runID)
	keyB := redisx.Key(tenantB, "ratelimit", "login", "customer", "203.0.113.20", runID)
	if !strings.HasPrefix(keyA, "t:"+tenantA+":") || !strings.HasPrefix(keyB, "t:"+tenantB+":") {
		t.Fatalf("tenant key naming mismatch: %q / %q", keyA, keyB)
	}
	t.Cleanup(func() {
		w8DeleteKeysByPattern(t, rdb, redisx.Key(tenantA, "ratelimit", "*"))
		w8DeleteKeysByPattern(t, rdb, redisx.Key(tenantB, "ratelimit", "*"))
	})

	la := ratelimit.NewRedisLimiter(rdb, 2, time.Minute)
	lb := ratelimit.NewRedisLimiter(rdb, 2, time.Minute)
	now := time.Now()
	la.Fail(keyA, now)
	la.Fail(keyA, now)
	if blocked, _ := la.Blocked(keyA, now); !blocked {
		t.Fatal("tenant A should be blocked after max failures")
	}
	if blocked, _ := lb.Blocked(keyB, now); blocked {
		t.Fatal("tenant A rate limit must not affect tenant B")
	}

	// 扫描实际写入的 Redis key：必须位于 t:{tenantA}:ratelimit: 前缀下，且包含预期 key。
	keysA := w8ScanKeys(t, rdb, "t:"+tenantA+":ratelimit:*")
	if len(keysA) == 0 {
		t.Fatalf("expected rate limit key under t:%s:ratelimit:* in redis", tenantA)
	}
	found := false
	for _, k := range keysA {
		if !strings.HasPrefix(k, "t:"+tenantA+":") {
			t.Fatalf("redis key %q lacks tenant prefix t:%s:", k, tenantA)
		}
		if k == keyA {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected written key %q, scanned %v", keyA, keysA)
	}
	// 窗口必须带过期时间（第一次 Fail 设置 PEXPIRE），避免永久封禁。
	ttl, err := rdb.PTTL(context.Background(), keyA).Result()
	if err != nil {
		t.Fatalf("pttl %s: %v", keyA, err)
	}
	if ttl <= 0 {
		t.Fatalf("rate limit key %s should have positive TTL, got %v", keyA, ttl)
	}
	// 租户 B 未发生失败，Redis 中没有其限流 key。
	if keysB := w8ScanKeys(t, rdb, "t:"+tenantB+":ratelimit:*"); len(keysB) != 0 {
		t.Fatalf("tenant B should have no rate limit keys, got %v", keysB)
	}
}

// UC-INFRA-002/UC-INFRA-003：identity 在 Redis 可用时走分布式限流，key 按当前租户加 t:{tenant_id}: 前缀且跨租户隔离。
func TestRedisLoginRateLimitTenantScoped(t *testing.T) {
	url := w8RedisURL(t)
	rdb := w8NewRedis(t)
	tenantA, tenantB := ids.New(), ids.New()
	cfg := env.cfg
	cfg.RedisURL = url
	cfg.RedisKeyPrefix = "niceshoply_w8_" + w8Suffix()
	svc := identityapp.New(env.db, cfg)
	t.Cleanup(func() {
		w8DeleteKeysByPattern(t, rdb, redisx.Key(tenantA, "ratelimit", "*"))
		w8DeleteKeysByPattern(t, rdb, redisx.Key(tenantB, "ratelimit", "*"))
	})
	ctxA := tenant.WithTenant(context.Background(), tenantA)
	ctxB := tenant.WithTenant(context.Background(), tenantB)
	email := "w8-rl-" + w8Suffix() + "@example.test"
	ip := "203.0.113.40"

	for i := 0; i < 5; i++ {
		_, err := svc.LoginCustomer(ctxA, ip, email, "wrong-password-1")
		ae := apperr.As(err)
		if ae == nil || ae.Code != apperr.CodeUnauthenticated {
			t.Fatalf("attempt %d: expected AUTH_UNAUTHENTICATED, got %v", i+1, err)
		}
	}
	_, err := svc.LoginCustomer(ctxA, ip, email, "wrong-password-1")
	if ae := apperr.As(err); ae == nil || ae.Code != apperr.CodeRateLimited {
		t.Fatalf("6th attempt for tenant A should be RATE_LIMITED, got %v", err)
	}

	keysA := w8ScanKeys(t, rdb, redisx.Key(tenantA, "ratelimit", "*"))
	if len(keysA) == 0 {
		t.Fatalf("expected login rate limit key in redis for tenant %s", tenantA)
	}
	for _, k := range keysA {
		if !strings.HasPrefix(k, "t:"+tenantA+":ratelimit:login:customer:") {
			t.Fatalf("unexpected login rate limit key %q", k)
		}
	}
	// 租户 B 同 IP、同邮箱不受租户 A 限流影响（仍返回普通认证失败而非 429）。
	_, err = svc.LoginCustomer(ctxB, ip, email, "wrong-password-1")
	if ae := apperr.As(err); ae == nil || ae.Code != apperr.CodeUnauthenticated {
		t.Fatalf("tenant B must not be rate limited by tenant A, got %v", err)
	}
	keysB := w8ScanKeys(t, rdb, redisx.Key(tenantB, "ratelimit", "*"))
	if len(keysB) == 0 {
		t.Fatalf("expected tenant B's own rate limit key after failed login")
	}
	for _, k := range keysB {
		if !strings.HasPrefix(k, "t:"+tenantB+":ratelimit:login:customer:") {
			t.Fatalf("unexpected tenant B login rate limit key %q", k)
		}
	}
}

// UC-INFRA-004：Redis 不可达时 RedisLimiter 与 identity 登录限流自动回退进程内实现，单次调用不长时间阻塞。
func TestRedisLimiterFallbackWhenRedisUnreachable(t *testing.T) {
	const badURL = "redis://127.0.0.1:1/0"
	rdb, err := redisx.New(badURL, "niceshoply_w8_bad")
	if err != nil || rdb == nil {
		t.Fatalf("build unreachable redis client: client=%v err=%v", rdb, err)
	}
	t.Cleanup(func() { _ = rdb.Close() })

	key := redisx.Key(ids.New(), "ratelimit", "login", "customer", "203.0.113.50", w8Suffix())
	lim := ratelimit.NewRedisLimiter(rdb, 2, time.Minute)
	now := time.Now()
	start := time.Now()
	if blocked, _ := lim.Blocked(key, now); blocked {
		t.Fatal("fresh key should not be blocked")
	}
	lim.Fail(key, now)
	lim.Fail(key, now)
	blocked, retry := lim.Blocked(key, now)
	if !blocked || retry <= 0 {
		t.Fatalf("fallback limiter should block after max failures: blocked=%v retry=%v", blocked, retry)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("unreachable redis made limiter block too long: %v", elapsed)
	}
	lim.Reset(key)
	if blocked, _ := lim.Blocked(key, now); blocked {
		t.Fatal("reset should clear fallback failures")
	}

	// identity 服务指向不可达 Redis：登录限流仍生效（进程内回退），总耗时 < 2s。
	cfg := env.cfg
	cfg.RedisURL = badURL
	cfg.RedisKeyPrefix = "niceshoply_w8_bad"
	svc := identityapp.New(env.db, cfg)
	ctx := tenant.WithTenant(context.Background(), ids.New())
	badEmail := "not-an-email-" + w8Suffix()
	ip := "203.0.113.51"
	start = time.Now()
	for i := 0; i < 5; i++ {
		_, err := svc.LoginCustomer(ctx, ip, badEmail, "wrong-password-1")
		if ae := apperr.As(err); ae == nil || ae.Code != apperr.CodeUnauthenticated {
			t.Fatalf("attempt %d: expected AUTH_UNAUTHENTICATED, got %v", i+1, err)
		}
	}
	_, err = svc.LoginCustomer(ctx, ip, badEmail, "wrong-password-1")
	if ae := apperr.As(err); ae == nil || ae.Code != apperr.CodeRateLimited {
		t.Fatalf("6th attempt should be RATE_LIMITED via in-process fallback, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("fallback login rate limiting took too long: %v", elapsed)
	}
}

// UC-INFRA-005：Flag 服务在 Redis 不可达时 Evaluate/Invalidate 仍正常（回退 DB + 本地缓存，不阻塞、不 panic）。
func TestFlagServiceEvaluateWithUnavailableRedis(t *testing.T) {
	rdb, err := redisx.New("redis://127.0.0.1:1/0", "niceshoply_w8_bad")
	if err != nil || rdb == nil {
		t.Fatalf("build unreachable redis client: client=%v err=%v", rdb, err)
	}
	t.Cleanup(func() { _ = rdb.Close() })
	svc := flags.NewServiceWithRedis(env.db, rdb, "niceshoply_w8_"+w8Suffix())
	t.Cleanup(svc.Close)
	ctx := tenant.WithTenant(context.Background(), tid())

	start := time.Now()
	if v := svc.Evaluate(ctx, tid(), flags.CatalogSearchV2); v.Enabled {
		t.Fatal("catalog.search_v2 should default to disabled")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Evaluate blocked by unavailable redis: %v", elapsed)
	}
	start = time.Now()
	svc.Invalidate() // 广播异步执行，不得阻塞
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Invalidate blocked by unavailable redis: %v", elapsed)
	}
	if v := svc.Evaluate(ctx, tid(), flags.CatalogSearchV2); v.Enabled {
		t.Fatal("Evaluate after Invalidate should still read DB default (disabled)")
	}
	svc.Close()
	svc.Close() // 幂等且不 panic
}
