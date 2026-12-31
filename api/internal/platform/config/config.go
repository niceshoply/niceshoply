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
	SMTPHost         string
	SMTPPort         int
	SMTPUsername     string
	SMTPPassword     string
	SMTPFrom         string

	// Redis 基础设施（ADR-021 a/b）。RedisURL 为空或 "off" 时禁用 Redis 适配（回退进程内/DB 行为）。
	// RedisKeyPrefix 为非租户级 key 的全局命名空间；租户级 key 统一使用 t:{tenant_id}: 前缀（ADR-012/ADR-021）。
	RedisKeyPrefix string

	// S3 兼容对象存储（ADR-021 c）。S3Bucket 为空或 S3Endpoint 为空时禁用 S3 适配（回退本地存储）。
	S3Endpoint     string
	S3Region       string
	S3Bucket       string
	S3AccessKey    string
	S3SecretKey    string
	S3UsePathStyle bool

	// 媒体库（DEBT-M1-009 / REQ-NICESHOPLY-011、017）：本地存储目录、公开访问基础路径、单文件大小上限（字节）。
	MediaRoot     string
	MediaBaseURL  string
	MediaMaxBytes int64

	// 扩展包管理与本地 Registry（M2-05 / RFC-2027-005）：
	// Registry 目录（含 index.json）、允许的本地包源根目录（逗号分隔）、是否允许显式安装未签名 sidecar/wasm 包。
	ExtensionRegistryDir   string
	ExtensionSourceRoots   []string
	ExtensionAllowUnsigned bool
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

func envInt64(key string, def int64) int64 {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return n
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
		SMTPHost:        env("SMTP_HOST", ""),
		SMTPPort:        envInt("SMTP_PORT", 1025),
		SMTPUsername:    env("SMTP_USERNAME", ""),
		SMTPPassword:    env("SMTP_PASSWORD", ""),
		SMTPFrom:        env("SMTP_FROM", "no-reply@niceshoply.local"),
		RedisKeyPrefix:  env("REDIS_KEY_PREFIX", "niceshoply"),
		S3Endpoint:      strings.TrimRight(env("S3_ENDPOINT", ""), "/"),
		S3Region:        env("S3_REGION", "us-east-1"),
		S3Bucket:        env("S3_BUCKET", ""),
		S3AccessKey:     env("S3_ACCESS_KEY", ""),
		S3SecretKey:     env("S3_SECRET_KEY", ""),
		S3UsePathStyle:  envBool("S3_USE_PATH_STYLE", true),
		MediaRoot:       env("MEDIA_ROOT", "./data/media"),
		MediaBaseURL:    strings.TrimRight(env("MEDIA_BASE_URL", "/media"), "/"),
		MediaMaxBytes:   envInt64("MEDIA_MAX_BYTES", 10<<20),

		ExtensionRegistryDir:   env("EXTENSION_REGISTRY_DIR", ""),
		ExtensionSourceRoots:   splitCSV(env("EXTENSION_SOURCE_ROOTS", "")),
		ExtensionAllowUnsigned: envBool("EXTENSION_ALLOW_UNSIGNED", false),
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
