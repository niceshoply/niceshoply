// spec: UC-FLAG-001, UC-FLAG-002
package flags

import (
	"testing"
	"time"
)

func TestResolveDefaultsAndTenantOverride(t *testing.T) {
	now := time.Now().UTC()
	// 缺失/未启用 → 关闭（安全默认）
	if v := Resolve(State{}, now); v.Enabled {
		t.Fatal("missing flag must resolve to disabled default")
	}
	if IsRegistered("niceshoply.unknown") || !IsRegistered(StorefrontNewNav) {
		t.Fatal("registry mismatch")
	}
	if Default(StorefrontNewNav) || Default(CatalogSearchV2) || Default(CheckoutExpress) {
		t.Fatal("M1 flags must default to false (safe default)")
	}
	// 全局启用
	if v := Resolve(State{GlobalEnabled: true}, now); !v.Enabled {
		t.Fatal("global enabled flag not resolved")
	}
	// 租户覆盖优先于全局（无论开启或关闭）
	if v := Resolve(State{GlobalEnabled: true, Override: &Override{Enabled: false}}, now); v.Enabled {
		t.Fatal("tenant override (off) must win over global on")
	}
	if v := Resolve(State{GlobalEnabled: false, Override: &Override{Enabled: true}}, now); !v.Enabled {
		t.Fatal("tenant override (on) must win over global off")
	}
}

func TestResolveExpiredFallsBackToDefault(t *testing.T) {
	now := time.Now().UTC()
	past := now.Add(-time.Second)
	future := now.Add(time.Hour)
	if v := Resolve(State{GlobalEnabled: true, ExpiresAt: &past}, now); v.Enabled {
		t.Fatal("expired flag must fall back to disabled default")
	}
	if v := Resolve(State{GlobalEnabled: true, Override: &Override{Enabled: true}, ExpiresAt: &past}, now); v.Enabled {
		t.Fatal("expired flag must ignore override and fall back to default")
	}
	if v := Resolve(State{GlobalEnabled: true, ExpiresAt: &future}, now); !v.Enabled {
		t.Fatal("non-expired flag should stay enabled")
	}
}
