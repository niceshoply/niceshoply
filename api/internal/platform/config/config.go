// Package config 读取环境变量配置。
package config

import (
	"os"
	"strconv"
	"strings"
	"time"

	"niceshoply/api/internal/platform/tenant"
)

type Config struct {
	Env              string
	HTTPAddr         string
	DatabaseURL      string
	RedisURL         string
	DefaultTenantID  string
	PublicBaseURL    string
	AdminBaseURL     string
	JWTSecret        string // 管理端/bootstrap 密钥（HS256 不用于 OIDC；OIDC 使用 Ed25519 存库密钥）
	AccessTokenTTL   time.Duration
	RefreshTokenTTL  time.Duration
	AdminTokenTTL    time.Duration
	CartTokenTTL     time.Duration
	PaymentProviders []string
	SandboxSecret    string
	WorkerInterval   time.Duration
	OTLPEndpoint     string
	OTELServiceName  string
	AllowedOrigins   []string
}

func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func envBool(key string, def bool) bool {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		b, err := strconv.ParseBool(v)
		if err == nil {
			return b
		}
	}
	return def
}

// Load 读取配置。仅 DATABASE_URL 在非 dev 环境为必填；本地默认值见 .env.example。
func Load() Config {
	return Config{
		Env:             env("APP_ENV", "development"),
		HTTPAddr:        env("HTTP_ADDR", ":8080"),
		DatabaseURL:     env("DATABASE_URL", "postgres://niceshoply:niceshoply@localhost:5432/niceshoply?sslmode=disable"),
		RedisURL:        env("REDIS_URL", "redis://localhost:6379/0"),
		DefaultTenantID: env("DEFAULT_TENANT_ID", tenant.DefaultTenantID),
		PublicBaseURL:   strings.TrimRight(env("PUBLIC_BASE_URL", "http://localhost:8080"), "/"),
		AdminBaseURL:    strings.TrimRight(env("ADMIN_BASE_URL", "http://localhost:8080"), "/"),
		JWTSecret:       env("JWT_SECRET", "dev-only-admin-secret-change-me"),
		AccessTokenTTL:  time.Duration(envInt("ACCESS_TOKEN_TTL_SECONDS", 900)) * time.Second,
		RefreshTokenTTL: time.Duration(envInt("REFRESH_TOKEN_TTL_SECONDS", 30*24*3600)) * time.Second,
		AdminTokenTTL:   time.Duration(envInt("ADMIN_TOKEN_TTL_SECONDS", 8*3600)) * time.Second,
		CartTokenTTL:    time.Duration(envInt("CART_TOKEN_TTL_SECONDS", 30*24*3600)) * time.Second,
		SandboxSecret:   env("PAYMENT_SANDBOX_SECRET", "dev-only-sandbox-webhook-secret"),
		WorkerInterval:  time.Duration(envInt("WORKER_INTERVAL_MS", 500)) * time.Millisecond,
		OTLPEndpoint:    env("OTEL_EXPORTER_OTLP_ENDPOINT", ""),
		OTELServiceName: env("OTEL_SERVICE_NAME", "niceshoply-api"),
		AllowedOrigins:  splitCSV(env("CORS_ALLOWED_ORIGINS", "http://localhost:3000,http://localhost:3001")),
	}
}

// IsProduction 判断生产环境。
func (c Config) IsProduction() bool { return c.Env == "production" }

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

var _ = envBool
