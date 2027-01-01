// spec: UC-CONN-006
package app

import (
	"testing"
	"time"

	"niceshoply/api/internal/networkconnector/domain"
	"niceshoply/api/internal/platform/config"
)

// TestNetworkConnectorBackoffFromConfig：退避基数/上限来自 Config（DEBT-M4-003 / UC-CONN-006）——
// 默认 5s / 5min；显式配置生效并作用于 domain.Backoff 计算；0 值回退默认。
func TestNetworkConnectorBackoffFromConfig(t *testing.T) {
	def := New(nil, config.Config{}, nil)
	if def.BackoffBase != 5*time.Second || def.BackoffMax != 5*time.Minute {
		t.Fatalf("默认退避 = base %v max %v, want 5s / 5min", def.BackoffBase, def.BackoffMax)
	}
	if def.backoffBase() != 5*time.Second || def.backoffMax() != 5*time.Minute {
		t.Fatalf("默认退避 accessor = %v / %v", def.backoffBase(), def.backoffMax())
	}
	if got := domain.Backoff(1, def.backoffBase(), def.backoffMax()); got != 5*time.Second {
		t.Fatalf("默认 Backoff(1) = %v, want 5s", got)
	}
	if got := domain.Backoff(20, def.backoffBase(), def.backoffMax()); got != 5*time.Minute {
		t.Fatalf("默认 Backoff(20) 应封顶 5min, got %v", got)
	}

	cfg := config.Config{
		NetworkConnectorEnabled:     true,
		NetworkConnectorBackoffBase: 2 * time.Second,
		NetworkConnectorBackoffMax:  30 * time.Second,
	}
	s := New(nil, cfg, nil)
	if s.BackoffBase != 2*time.Second || s.BackoffMax != 30*time.Second {
		t.Fatalf("显式退避未注入: base %v max %v", s.BackoffBase, s.BackoffMax)
	}
	want := []time.Duration{
		2 * time.Second,  // attempts=1: base
		4 * time.Second,  // attempts=2: base*2
		8 * time.Second,  // attempts=3
		16 * time.Second, // attempts=4
		30 * time.Second, // attempts=5: capped
		30 * time.Second, // attempts=100: capped
	}
	for i, w := range want {
		attempts := i + 1
		if i == len(want)-1 {
			attempts = 100
		}
		if got := domain.Backoff(attempts, s.backoffBase(), s.backoffMax()); got != w {
			t.Fatalf("Backoff(%d) = %v, want %v", attempts, got, w)
		}
	}

	// 仅配置 base（max 为 0 → 默认 300s）。
	onlyBase := config.Config{NetworkConnectorBackoffBase: 60 * time.Second}
	sb := New(nil, onlyBase, nil)
	if sb.backoffBase() != 60*time.Second || sb.backoffMax() != 5*time.Minute {
		t.Fatalf("仅配置 base 时 = %v / %v, want 60s / 5min", sb.backoffBase(), sb.backoffMax())
	}

	// 仅配置 max（base 为 0 → 默认 5s）。
	onlyMax := config.Config{NetworkConnectorBackoffMax: 90 * time.Second}
	sm := New(nil, onlyMax, nil)
	if sm.backoffBase() != 5*time.Second || sm.backoffMax() != 90*time.Second {
		t.Fatalf("仅配置 max 时 = %v / %v, want 5s / 90s", sm.backoffBase(), sm.backoffMax())
	}

	// 绕过 Validate 直接构造 max < base 时，New 归一化为 max = base（domain.Backoff 亦有同样兜底）。
	inverted := config.Config{NetworkConnectorBackoffBase: 20 * time.Second, NetworkConnectorBackoffMax: 5 * time.Second}
	si := New(nil, inverted, nil)
	if si.backoffMax() < si.backoffBase() {
		t.Fatalf("max < base 未归一化: base %v max %v", si.backoffBase(), si.backoffMax())
	}
	if got := domain.Backoff(3, si.backoffBase(), si.backoffMax()); got != 20*time.Second {
		t.Fatalf("归一化后退避应封顶 base，got %v", got)
	}

	// 零值 Service 字面量（测试/旧调用方）保持默认退避。
	var zero Service
	if zero.backoffBase() != 5*time.Second || zero.backoffMax() != 5*time.Minute {
		t.Fatalf("零值 Service 退避 = %v / %v", zero.backoffBase(), zero.backoffMax())
	}
}
