// spec: UC-OBJ-002, UC-OBJ-003
package objstore

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"niceshoply/api/internal/platform/config"
	"niceshoply/api/internal/platform/tenant"
)

func testCtx(tenantID string) context.Context {
	return tenant.WithTenant(context.Background(), tenantID)
}

func TestNewSelectsAdapterByConfig(t *testing.T) {
	cases := []struct {
		name string
		cfg  config.Config
	}{
		{"empty config", config.Config{}},
		{"media root only", config.Config{MediaRoot: t.TempDir()}},
		{"endpoint without bucket", config.Config{S3Endpoint: "http://127.0.0.1:59000", MediaRoot: t.TempDir()}},
		{"bucket without endpoint", config.Config{S3Bucket: "niceshoply-test", MediaRoot: t.TempDir()}},
	}
	for _, tc := range cases {
		st, err := New(tc.cfg)
		if err != nil {
			t.Fatalf("%s: New: %v", tc.name, err)
		}
		if _, ok := st.(*LocalStore); !ok {
			t.Fatalf("%s: New returned %T, want *LocalStore", tc.name, st)
		}
	}

	s3cfg := config.Config{
		S3Endpoint:     "http://127.0.0.1:59000",
		S3Region:       "us-east-1",
		S3Bucket:       "niceshoply-test",
		S3AccessKey:    "test-access-key",
		S3SecretKey:    "test-secret-key",
		S3UsePathStyle: true,
		MediaRoot:      t.TempDir(),
	}
	st, err := New(s3cfg)
	if err != nil {
		t.Fatalf("New s3: %v", err)
	}
	if _, ok := st.(*S3Store); !ok {
		t.Fatalf("New s3 returned %T, want *S3Store", st)
	}

	// https endpoint 可构造（不访问网络）
	httpsCfg := s3cfg
	httpsCfg.S3Endpoint = "https://s3.example.test:9000"
	if _, err := New(httpsCfg); err != nil {
		t.Fatalf("New https s3: %v", err)
	}
	// 非法 scheme
	badCfg := s3cfg
	badCfg.S3Endpoint = "ftp://s3.example.test"
	if _, err := New(badCfg); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("New bad scheme err = %v, want ErrInvalidArgument", err)
	}
}

func TestPresignTTLValidation(t *testing.T) {
	cfg := config.Config{
		S3Endpoint:     "http://127.0.0.1:59000",
		S3Region:       "us-east-1",
		S3Bucket:       "niceshoply-test",
		S3AccessKey:    "test-access-key",
		S3SecretKey:    "test-secret-key",
		S3UsePathStyle: true,
	}
	st, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := testCtx(testTenantID)
	key := TenantPrefix(testTenantID) + "extensions/com.test.w9/a.txt"

	for _, ttl := range []time.Duration{0, -time.Second, 999 * time.Millisecond, MaxPresignTTL + time.Second} {
		if _, err := st.PresignPut(ctx, key, "text/plain", ttl); !errors.Is(err, ErrInvalidTTL) {
			t.Fatalf("PresignPut ttl=%v err=%v, want ErrInvalidTTL", ttl, err)
		}
		if _, err := st.PresignGet(ctx, key, ttl); !errors.Is(err, ErrInvalidTTL) {
			t.Fatalf("PresignGet ttl=%v err=%v, want ErrInvalidTTL", ttl, err)
		}
	}

	// 合法 TTL 只做本地签名（Region 已配置，不访问网络）
	req, err := st.PresignPut(ctx, key, "text/plain", 5*time.Minute)
	if err != nil {
		t.Fatalf("PresignPut valid: %v", err)
	}
	if req.Method != "PUT" || req.URL == "" || req.Headers["Content-Type"] != "text/plain" {
		t.Fatalf("PresignPut = %+v", req)
	}
	if req.ExpiresIn != 300 {
		t.Fatalf("ExpiresIn = %d, want 300", req.ExpiresIn)
	}
	if !req.ExpiresAt.After(time.Now().UTC()) {
		t.Fatalf("ExpiresAt = %v, want future", req.ExpiresAt)
	}
	if !strings.HasPrefix(req.URL, "http://127.0.0.1:59000/niceshoply-test/") {
		t.Fatalf("PresignPut URL = %q, want path-style endpoint URL", req.URL)
	}
	getURL, err := st.PresignGet(ctx, key, 5*time.Minute)
	if err != nil || !strings.HasPrefix(getURL, "http://127.0.0.1:59000/niceshoply-test/") {
		t.Fatalf("PresignGet = (%q, %v)", getURL, err)
	}
	// 跨租户 key 先于 TTL 校验失败
	otherKey := TenantPrefix("0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5c") + "extensions/com.test.w9/a.txt"
	if _, err := st.PresignPut(ctx, otherKey, "text/plain", time.Minute); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("cross tenant PresignPut err = %v, want ErrInvalidKey", err)
	}
}

func TestLocalStorePresignUnsupported(t *testing.T) {
	st, err := NewLocal(filepath.Join(t.TempDir(), "objects"))
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	ctx := testCtx(testTenantID)
	key := TenantPrefix(testTenantID) + "extensions/com.test.w9/a.txt"

	if _, err := st.PresignPut(ctx, key, "text/plain", time.Minute); !errors.Is(err, ErrPresignUnsupported) {
		t.Fatalf("local PresignPut err = %v, want ErrPresignUnsupported", err)
	}
	if _, err := st.PresignGet(ctx, key, time.Minute); !errors.Is(err, ErrPresignUnsupported) {
		t.Fatalf("local PresignGet err = %v, want ErrPresignUnsupported", err)
	}
	// 参数校验优先于 Unsupported
	if _, err := st.PresignPut(ctx, key, "text/plain", 0); !errors.Is(err, ErrInvalidTTL) {
		t.Fatalf("local PresignPut bad ttl err = %v, want ErrInvalidTTL", err)
	}
	if _, err := st.PresignGet(ctx, key, MaxPresignTTL+time.Second); !errors.Is(err, ErrInvalidTTL) {
		t.Fatalf("local PresignGet bad ttl err = %v, want ErrInvalidTTL", err)
	}
	if _, err := st.PresignPut(ctx, key, "bad\r\nX-Injected: 1", time.Minute); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("local PresignPut bad content type err = %v, want ErrInvalidArgument", err)
	}
	if _, err := st.PresignPut(ctx, "t/0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5c/extensions/com.test.w9/a.txt", "text/plain", time.Minute); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("local PresignPut cross tenant err = %v, want ErrInvalidKey", err)
	}
}
