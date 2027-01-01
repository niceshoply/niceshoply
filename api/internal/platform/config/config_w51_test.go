// spec: UC-MKT-005, UC-CONN-006, UC-NOTIF-006
package config

import (
	"strings"
	"testing"
	"time"
)

// w51ClearEnv 清空与 Validate()/Load() 相关的外部 env，保证测试不受宿主环境影响。
func w51ClearEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"APP_ENV", "S3_ENDPOINT", "S3_BUCKET",
		"MARKET_BASE_URL", "MARKET_HTTP_TIMEOUT_SECONDS", "MARKET_DOWNLOAD_TIMEOUT_SECONDS",
		"NETWORK_CONNECTOR_BACKOFF_BASE_SECONDS", "NETWORK_CONNECTOR_BACKOFF_MAX_SECONDS",
		"NOTIFICATION_RETENTION_DAYS",
	} {
		t.Setenv(k, "")
	}
}

// TestConfigValidateMarketBaseURLWhitelist：MARKET_BASE_URL 协议白名单（DEBT-M5-006 / UC-MKT-005）——
// 空 = 未配置（允许）；https:// 允许；http:// 仅非生产环境允许；其它协议/无协议/缺主机名拒绝；生产环境必须 https://。
func TestConfigValidateMarketBaseURLWhitelist(t *testing.T) {
	cases := []struct {
		name    string
		cfg     Config
		wantErr bool
	}{
		{"empty dev", Config{Env: "development"}, false},
		{"empty production", Config{Env: "production"}, false},
		{"zero value config stays valid", Config{}, false},
		{"https production", Config{Env: "production", MarketBaseURL: "https://market.example.test/api"}, false},
		{"https development", Config{Env: "development", MarketBaseURL: "https://market.example.test"}, false},
		{"https uppercase scheme production", Config{Env: "production", MarketBaseURL: "HTTPS://market.example.test"}, false},
		{"http development allowed", Config{Env: "development", MarketBaseURL: "http://127.0.0.1:18080"}, false},
		{"http staging allowed", Config{Env: "staging", MarketBaseURL: "http://market.internal:8080"}, false},
		{"http empty env allowed (non-production)", Config{MarketBaseURL: "http://market.example.test"}, false},
		{"http production rejected", Config{Env: "production", MarketBaseURL: "http://market.example.test"}, true},
		{"ftp rejected", Config{Env: "development", MarketBaseURL: "ftp://market.example.test"}, true},
		{"file rejected", Config{Env: "development", MarketBaseURL: "file:///etc/market"}, true},
		{"file production rejected", Config{Env: "production", MarketBaseURL: "file:///tmp/market"}, true},
		{"ws rejected", Config{Env: "development", MarketBaseURL: "ws://market.example.test"}, true},
		{"no scheme rejected", Config{Env: "development", MarketBaseURL: "market.example.test/api"}, true},
		{"https missing host rejected", Config{Env: "development", MarketBaseURL: "https://"}, true},
		{"http missing host rejected", Config{Env: "development", MarketBaseURL: "http://"}, true},
		{"malformed url rejected", Config{Env: "development", MarketBaseURL: "://bad"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate()
			if tc.wantErr {
				if err == nil {
					t.Fatalf("Validate() = nil, want error for %+v", tc.cfg)
				}
				if !strings.Contains(err.Error(), "MARKET_BASE_URL") {
					t.Fatalf("Validate() error %q 应明确指出 MARKET_BASE_URL", err.Error())
				}
				return
			}
			if err != nil {
				t.Fatalf("Validate() = %v, want nil", err)
			}
		})
	}
}

// TestLoadMarketBaseURLWhitelist：经 env 加载后的协议白名单校验（生产 http 拒绝、非生产 http 允许、file 拒绝、空允许）。
func TestLoadMarketBaseURLWhitelist(t *testing.T) {
	w51ClearEnv(t)
	t.Setenv("APP_ENV", "production")
	t.Setenv("MARKET_BASE_URL", "http://market.example.test")
	if err := Load().Validate(); err == nil {
		t.Fatal("生产环境 http:// MARKET_BASE_URL 应被 Validate() 拒绝")
	}

	t.Setenv("MARKET_BASE_URL", "https://market.example.test")
	if err := Load().Validate(); err != nil {
		t.Fatalf("生产环境 https:// MARKET_BASE_URL 应通过: %v", err)
	}

	t.Setenv("MARKET_BASE_URL", "file:///tmp/market")
	if err := Load().Validate(); err == nil {
		t.Fatal("file:// MARKET_BASE_URL 应被 Validate() 拒绝")
	}

	t.Setenv("MARKET_BASE_URL", "")
	if err := Load().Validate(); err != nil {
		t.Fatalf("空 MARKET_BASE_URL（未配置）应通过: %v", err)
	}

	t.Setenv("APP_ENV", "development")
	t.Setenv("MARKET_BASE_URL", "http://127.0.0.1:18080")
	if err := Load().Validate(); err != nil {
		t.Fatalf("非生产环境 http:// MARKET_BASE_URL 应通过: %v", err)
	}
}

// TestLoadMarketDownloadTimeout：MARKET_DOWNLOAD_TIMEOUT_SECONDS 默认 max(30, MARKET_HTTP_TIMEOUT_SECONDS)，
// 显式正整数生效；显式非法/非正值由 Validate() 拒绝（UC-MKT-005 / DEBT-M5-006）。
func TestLoadMarketDownloadTimeout(t *testing.T) {
	w51ClearEnv(t)

	cfg := Load()
	if cfg.MarketHTTPTimeout != 5*time.Second || cfg.MarketDownloadTimeout != 30*time.Second {
		t.Fatalf("默认超时 = http %v download %v, want 5s / 30s", cfg.MarketHTTPTimeout, cfg.MarketDownloadTimeout)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("默认配置 Validate() = %v", err)
	}

	t.Setenv("MARKET_HTTP_TIMEOUT_SECONDS", "45")
	if got := Load().MarketDownloadTimeout; got != 45*time.Second {
		t.Fatalf("HTTP 超时 45s 时默认下载超时 = %v, want 45s", got)
	}
	t.Setenv("MARKET_HTTP_TIMEOUT_SECONDS", "10")
	if got := Load().MarketDownloadTimeout; got != 30*time.Second {
		t.Fatalf("HTTP 超时 10s 时默认下载超时 = %v, want 30s", got)
	}

	t.Setenv("MARKET_DOWNLOAD_TIMEOUT_SECONDS", "120")
	if got := Load().MarketDownloadTimeout; got != 120*time.Second {
		t.Fatalf("显式下载超时 = %v, want 120s", got)
	}
	t.Setenv("MARKET_DOWNLOAD_TIMEOUT_SECONDS", "2")
	if got := Load().MarketDownloadTimeout; got != 2*time.Second {
		t.Fatalf("显式下载超时（小于 HTTP 超时）= %v, want 2s", got)
	}

	for _, bad := range []string{"0", "-1", "abc", "1.5"} {
		t.Setenv("MARKET_DOWNLOAD_TIMEOUT_SECONDS", bad)
		loaded := Load()
		if err := loaded.Validate(); err == nil {
			t.Fatalf("MARKET_DOWNLOAD_TIMEOUT_SECONDS=%q 应被 Validate() 拒绝", bad)
		} else if !strings.Contains(err.Error(), "MARKET_DOWNLOAD_TIMEOUT_SECONDS") {
			t.Fatalf("Validate() error %q 应指出 MARKET_DOWNLOAD_TIMEOUT_SECONDS", err.Error())
		}
	}
}

// TestLoadNetworkConnectorBackoff：NETWORK_CONNECTOR_BACKOFF_BASE_SECONDS / _MAX_SECONDS 默认 5s / 300s；
// 显式正整数生效；非正/非法/ max < base 由 Validate() 拒绝（UC-CONN-006 / DEBT-M4-003）。
func TestLoadNetworkConnectorBackoff(t *testing.T) {
	w51ClearEnv(t)

	cfg := Load()
	if cfg.NetworkConnectorBackoffBase != 5*time.Second || cfg.NetworkConnectorBackoffMax != 300*time.Second {
		t.Fatalf("默认退避 = base %v max %v, want 5s / 300s", cfg.NetworkConnectorBackoffBase, cfg.NetworkConnectorBackoffMax)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("默认配置 Validate() = %v", err)
	}

	t.Setenv("NETWORK_CONNECTOR_BACKOFF_BASE_SECONDS", "15")
	t.Setenv("NETWORK_CONNECTOR_BACKOFF_MAX_SECONDS", "900")
	cfg = Load()
	if cfg.NetworkConnectorBackoffBase != 15*time.Second || cfg.NetworkConnectorBackoffMax != 900*time.Second {
		t.Fatalf("显式退避 = base %v max %v, want 15s / 900s", cfg.NetworkConnectorBackoffBase, cfg.NetworkConnectorBackoffMax)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("显式合法退避 Validate() = %v", err)
	}

	// max == base 允许。
	t.Setenv("NETWORK_CONNECTOR_BACKOFF_BASE_SECONDS", "300")
	t.Setenv("NETWORK_CONNECTOR_BACKOFF_MAX_SECONDS", "300")
	if err := Load().Validate(); err != nil {
		t.Fatalf("max == base 应允许: %v", err)
	}

	// 显式 base 大于默认 max（300s）→ 拒绝。
	t.Setenv("NETWORK_CONNECTOR_BACKOFF_BASE_SECONDS", "600")
	t.Setenv("NETWORK_CONNECTOR_BACKOFF_MAX_SECONDS", "")
	if err := Load().Validate(); err == nil {
		t.Fatal("base=600s 且 max 默认 300s 应被 Validate() 拒绝")
	}

	// 显式 max < base → 拒绝。
	t.Setenv("NETWORK_CONNECTOR_BACKOFF_BASE_SECONDS", "20")
	t.Setenv("NETWORK_CONNECTOR_BACKOFF_MAX_SECONDS", "10")
	if err := Load().Validate(); err == nil {
		t.Fatal("max < base 应被 Validate() 拒绝")
	}

	for _, tc := range []struct{ base, max string }{
		{"0", "300"}, {"-5", "300"}, {"abc", "300"},
		{"5", "0"}, {"5", "-1"}, {"5", "abc"},
	} {
		t.Setenv("NETWORK_CONNECTOR_BACKOFF_BASE_SECONDS", tc.base)
		t.Setenv("NETWORK_CONNECTOR_BACKOFF_MAX_SECONDS", tc.max)
		if err := Load().Validate(); err == nil {
			t.Fatalf("base=%q max=%q 应被 Validate() 拒绝", tc.base, tc.max)
		}
	}
}

// TestConfigValidateBackoffStructLiteral：直接构造 Config（零值表示未显式配置、按默认 5s/300s 处理）的校验语义。
func TestConfigValidateBackoffStructLiteral(t *testing.T) {
	cases := []struct {
		name    string
		cfg     Config
		wantErr bool
	}{
		{"zero defaults valid", Config{}, false},
		{"base below default max", Config{NetworkConnectorBackoffBase: 60 * time.Second}, false},
		{"base above default max", Config{NetworkConnectorBackoffBase: 10 * time.Minute}, true},
		{"explicit max below base", Config{NetworkConnectorBackoffBase: 20 * time.Second, NetworkConnectorBackoffMax: 10 * time.Second}, true},
		{"explicit max equals base", Config{NetworkConnectorBackoffBase: 20 * time.Second, NetworkConnectorBackoffMax: 20 * time.Second}, false},
		{"negative base", Config{NetworkConnectorBackoffBase: -1}, true},
		{"negative max", Config{NetworkConnectorBackoffMax: -1}, true},
		{"negative download timeout", Config{MarketDownloadTimeout: -1}, true},
		{"zero download timeout uses default", Config{MarketDownloadTimeout: 0}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate()
			if tc.wantErr && err == nil {
				t.Fatalf("Validate() = nil, want error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("Validate() = %v, want nil", err)
			}
		})
	}
}

// TestLoadNotificationRetentionDays：NOTIFICATION_RETENTION_DAYS 默认 90；<=0 表示禁用清理（合法，不报错）；
// 非法字符串按既有 envInt 风格回退默认 90（UC-NOTIF-006）。
func TestLoadNotificationRetentionDays(t *testing.T) {
	w51ClearEnv(t)

	if got := Load().NotificationRetentionDays; got != 90 {
		t.Fatalf("默认通知保留天数 = %d, want 90", got)
	}
	t.Setenv("NOTIFICATION_RETENTION_DAYS", "30")
	if got := Load().NotificationRetentionDays; got != 30 {
		t.Fatalf("NOTIFICATION_RETENTION_DAYS=30 → %d", got)
	}
	for _, v := range []string{"0", "-5"} {
		t.Setenv("NOTIFICATION_RETENTION_DAYS", v)
		cfg := Load()
		if cfg.NotificationRetentionDays > 0 {
			t.Fatalf("NOTIFICATION_RETENTION_DAYS=%s 应解析为 <=0（禁用），got %d", v, cfg.NotificationRetentionDays)
		}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("NOTIFICATION_RETENTION_DAYS=%s 表示禁用清理，不应使 Validate() 报错: %v", v, err)
		}
	}
	t.Setenv("NOTIFICATION_RETENTION_DAYS", "abc")
	if got := Load().NotificationRetentionDays; got != 90 {
		t.Fatalf("非法 NOTIFICATION_RETENTION_DAYS 回退默认 90，got %d", got)
	}
}
