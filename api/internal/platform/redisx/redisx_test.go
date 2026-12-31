// spec: UC-INFRA-003
package redisx

import (
	"strings"
	"testing"
	"time"
)

func TestNewDisabledAndTimeouts(t *testing.T) {
	for _, raw := range []string{"", "   ", "off", "OFF", " Off "} {
		c, err := New(raw, "niceshoply")
		if err != nil {
			t.Fatalf("New(%q) unexpected error: %v", raw, err)
		}
		if c != nil {
			t.Fatalf("New(%q) must return nil client when disabled", raw)
		}
		if !Disabled(raw) {
			t.Fatalf("Disabled(%q) should be true", raw)
		}
	}
	c, err := New("redis://127.0.0.1:6379/0", "niceshoply")
	if err != nil {
		t.Fatalf("New valid url: %v", err)
	}
	if c == nil {
		t.Fatal("New valid url returned nil client")
	}
	defer c.Close()
	opt := c.Options()
	if opt.DialTimeout != 300*time.Millisecond || opt.ReadTimeout != 300*time.Millisecond || opt.WriteTimeout != 300*time.Millisecond {
		t.Fatalf("unexpected timeouts: dial=%v read=%v write=%v", opt.DialTimeout, opt.ReadTimeout, opt.WriteTimeout)
	}
	if opt.MaxRetries != 1 {
		t.Fatalf("MaxRetries=%d want 1", opt.MaxRetries)
	}
	if opt.ClientName != "niceshoply:niceshoply-api" {
		t.Fatalf("ClientName=%q", opt.ClientName)
	}
	if _, err := New("not-a-redis-url", "x"); err == nil {
		t.Fatal("invalid url should return error")
	}
}

func TestKeyTenantPrefixAndGlobalKey(t *testing.T) {
	tid := "00000000-0000-7000-8000-000000000000"
	if got, want := Key(tid, "ratelimit", "login", "customer", "10.0.0.1", "abc"), "t:"+tid+":ratelimit:login:customer:10.0.0.1:abc"; got != want {
		t.Fatalf("Key=%q want %q", got, want)
	}
	if got, want := Key(tid), "t:"+tid; got != want {
		t.Fatalf("Key without parts=%q want %q", got, want)
	}
	// 不同租户前缀隔离
	if Key("tenant-a", "flags") == Key("tenant-b", "flags") {
		t.Fatal("tenant keys must be isolated by tenant prefix")
	}
	if !strings.HasPrefix(Key("tenant-a", "x"), "t:tenant-a:") {
		t.Fatal("tenant key must start with t:{tenant_id}:")
	}
	// 全局 key
	if got, want := GlobalKey("niceshoply", "flags", "invalidate"), "niceshoply:flags:invalidate"; got != want {
		t.Fatalf("GlobalKey=%q want %q", got, want)
	}
	if got, want := GlobalKey("", "flags", "invalidate"), "niceshoply:flags:invalidate"; got != want {
		t.Fatalf("GlobalKey empty prefix=%q want %q", got, want)
	}
	if got, want := GlobalKey(":custom:", "x"), "custom:x"; got != want {
		t.Fatalf("GlobalKey colon prefix=%q want %q", got, want)
	}
}

func TestKeyEmptyTenantReturnsEmpty(t *testing.T) {
	for _, tid := range []string{"", "   ", "\t"} {
		if got := Key(tid, "ratelimit", "login"); got != "" {
			t.Fatalf("Key(%q) = %q, want empty safe value", tid, got)
		}
	}
}
