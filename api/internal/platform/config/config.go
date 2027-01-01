// Package config 读取环境变量配置。
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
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
	// NotificationRetentionDays 通知记录保留天数（NOTIFICATION_RETENTION_DAYS，默认 90；DEBT-M2-005）。
	// <=0 表示禁用终态通知清理（worker 跳过 CleanupExpired，不删除任何通知记录）。
	NotificationRetentionDays int

	// Redis 基础设施（ADR-021 a/b）。RedisURL 为空或 "off" 时禁用 Redis 适配（回退进程内/DB 行为）。
	// RedisKeyPrefix 为非租户级 key 的全局命名空间；租户级 key 统一使用 t:{tenant_id}: 前缀（ADR-012/ADR-021）。
	RedisKeyPrefix string

	// S3 兼容对象存储（ADR-021 c）。S3Bucket 与 S3Endpoint 同时为空时禁用 S3 适配（回退本地存储）；
	// 同时非空时启用；仅设置其一时 Validate() 返回错误（DEBT-M2-014，避免半配置静默回退）。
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

	// NiceShoply × Market 集成（M5-03 / RFC-2027-008）：Market 是可选上游。
	// MarketBaseURL（MARKET_BASE_URL）为空表示未配置：market 端点返回 503 MARKET_UNAVAILABLE，不影响本地/离线安装；
	// 协议白名单（DEBT-M5-006，见 Validate）：仅允许 https://，非生产环境（APP_ENV!=production）额外允许 http://。
	// MarketMaxArtifactBytes（MARKET_MAX_ARTIFACT_BYTES）为下载制品上限（默认 16 MiB，略大于 Market 上传上限 15 MiB）；
	// MarketHTTPTimeout（MARKET_HTTP_TIMEOUT_SECONDS）为元数据请求超时（默认 5s）；
	// MarketDownloadTimeout（MARKET_DOWNLOAD_TIMEOUT_SECONDS）为制品下载超时（默认 max(30s, MARKET_HTTP_TIMEOUT_SECONDS)；
	// 必须为正整数秒，显式非法/非正值由 Load 写入负值哨兵并由 Validate 拒绝）。
	MarketBaseURL          string
	MarketMaxArtifactBytes int64
	MarketHTTPTimeout      time.Duration
	MarketDownloadTimeout  time.Duration

	// Network Connector 客户端（M4-02 / RFC-2027-007）：默认关闭，仅在部署配置显式启用后由管理员 connect 才出站。
	// NetworkConnectorSecretKey 为 AES-256-GCM 主密钥（base64 编码的 32 字节）；无效时保持 nil，connect 返回清晰错误且不落库。
	NetworkConnectorEnabled           bool
	NetworkConnectorBaseURL           string
	NetworkConnectorSecretKey         []byte
	NetworkConnectorNetworkAdminToken string
	NetworkConnectorHeartbeatInterval time.Duration
	NetworkConnectorSyncBatchSize     int
	// NetworkConnectorWorkerInterval 是 worker 循环中执行 Connector ProcessOnce 的最小间隔。
	NetworkConnectorWorkerInterval time.Duration
	// NetworkConnectorBackoffBase / NetworkConnectorBackoffMax 是失败批次指数退避的基数与上限（DEBT-M4-003）：
	// NETWORK_CONNECTOR_BACKOFF_BASE_SECONDS 默认 5s，NETWORK_CONNECTOR_BACKOFF_MAX_SECONDS 默认 300s；
	// 必须为正整数秒且 max >= base，显式非法/非正值由 Load 写入负值哨兵并由 Validate 拒绝。
	NetworkConnectorBackoffBase time.Duration
	NetworkConnectorBackoffMax  time.Duration
	// StorefrontPublicURL 用于生成 Feed item 的 official_url：{STOREFRONT_PUBLIC_URL}/products/{productId}。
	StorefrontPublicURL string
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

// invalidDuration 是 Load 对「显式配置但非法/非正」的时长类 env 写入的负值哨兵，由 Validate() 拒绝。
// 0 值保留给直接构造 Config 字面量的调用方（测试/内部代码），表示「未显式配置 → 使用默认值」以保持向后兼容。
const invalidDuration = time.Duration(-1)

// envSecondsDuration 读取以秒为单位的正整数 env：
//   - 未设置/空白 → def；
//   - 显式设置且为正整数 → n 秒；
//   - 显式设置但非整数或 <= 0 → invalidDuration（由 Validate() 拒绝，不静默回退默认）。
func envSecondsDuration(key string, def time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return invalidDuration
	}
	return time.Duration(n) * time.Second
}

// defaultMarketDownloadTimeout 是 MARKET_DOWNLOAD_TIMEOUT_SECONDS 的默认值：max(30s, MARKET_HTTP_TIMEOUT_SECONDS)。
func defaultMarketDownloadTimeout(httpTimeoutSec int) time.Duration {
	sec := 30
	if httpTimeoutSec > sec {
		sec = httpTimeoutSec
	}
	return time.Duration(sec) * time.Second
}

// Load 读取配置。仅 DATABASE_URL 在非 dev 环境为必填；本地默认值见 .env.example。
func Load() Config {
	marketHTTPTimeoutSec := envInt("MARKET_HTTP_TIMEOUT_SECONDS", 5)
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

		NotificationRetentionDays: envInt("NOTIFICATION_RETENTION_DAYS", 90),

		RedisKeyPrefix: env("REDIS_KEY_PREFIX", "niceshoply"),
		S3Endpoint:     strings.TrimRight(env("S3_ENDPOINT", ""), "/"),
		S3Region:       env("S3_REGION", "us-east-1"),
		S3Bucket:       env("S3_BUCKET", ""),
		S3AccessKey:    env("S3_ACCESS_KEY", ""),
		S3SecretKey:    env("S3_SECRET_KEY", ""),
		S3UsePathStyle: envBool("S3_USE_PATH_STYLE", true),
		MediaRoot:      env("MEDIA_ROOT", "./data/media"),
		MediaBaseURL:   strings.TrimRight(env("MEDIA_BASE_URL", "/media"), "/"),
		MediaMaxBytes:  envInt64("MEDIA_MAX_BYTES", 10<<20),

		ExtensionRegistryDir:   env("EXTENSION_REGISTRY_DIR", ""),
		ExtensionSourceRoots:   splitCSV(env("EXTENSION_SOURCE_ROOTS", "")),
		ExtensionAllowUnsigned: envBool("EXTENSION_ALLOW_UNSIGNED", false),

		MarketBaseURL:          strings.TrimRight(env("MARKET_BASE_URL", ""), "/"),
		MarketMaxArtifactBytes: envInt64("MARKET_MAX_ARTIFACT_BYTES", 16<<20),
		MarketHTTPTimeout:      time.Duration(marketHTTPTimeoutSec) * time.Second,
		MarketDownloadTimeout:  envSecondsDuration("MARKET_DOWNLOAD_TIMEOUT_SECONDS", defaultMarketDownloadTimeout(marketHTTPTimeoutSec)),

		NetworkConnectorEnabled:           envBool("NETWORK_CONNECTOR_ENABLED", false),
		NetworkConnectorBaseURL:           strings.TrimRight(env("NETWORK_CONNECTOR_BASE_URL", ""), "/"),
		NetworkConnectorSecretKey:         decodeBase64Key32(env("NETWORK_CONNECTOR_SECRET_KEY", "")),
		NetworkConnectorNetworkAdminToken: env("NETWORK_CONNECTOR_NETWORK_ADMIN_TOKEN", ""),
		NetworkConnectorHeartbeatInterval: time.Duration(envInt("NETWORK_CONNECTOR_HEARTBEAT_INTERVAL_SECONDS", 60)) * time.Second,
		NetworkConnectorSyncBatchSize:     envInt("NETWORK_CONNECTOR_SYNC_BATCH_SIZE", 500),
		NetworkConnectorWorkerInterval:    time.Duration(envInt("NETWORK_CONNECTOR_WORKER_INTERVAL_SECONDS", 5)) * time.Second,
		NetworkConnectorBackoffBase:       envSecondsDuration("NETWORK_CONNECTOR_BACKOFF_BASE_SECONDS", 5*time.Second),
		NetworkConnectorBackoffMax:        envSecondsDuration("NETWORK_CONNECTOR_BACKOFF_MAX_SECONDS", 5*time.Minute),
		StorefrontPublicURL:               strings.TrimRight(env("STOREFRONT_PUBLIC_URL", "http://localhost:3000"), "/"),
	}
}

// decodeBase64Key32 解码 base64 编码的 32 字节密钥（兼容标准/URL 安全与无填充变体）；无效时返回 nil，
// 由使用方在真正需要密钥时返回清晰错误（不阻止服务启动）。
func decodeBase64Key32(v string) []byte {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(v); err == nil && len(b) == 32 {
			return b
		}
	}
	return nil
}

// IsProduction 判断生产环境。
func (c Config) IsProduction() bool { return c.Env == "production" }

// Validate 校验配置的一致性约束（由组合根 server.New / cmd/api / cmd/worker 在装配前调用）。
//
// 校验项：
//  1. S3 兼容对象存储必须完整配置（DEBT-M2-014）——
//     - S3Endpoint 与 S3Bucket 同时为空 = 禁用 S3（回退本地存储）；
//     - S3Endpoint 与 S3Bucket 同时非空 = 启用 S3；
//     - 仅配置其一（半配置）返回明确错误，避免静默回退本地存储造成部署与预期不符。
//     注意：platform/objstore.New 仍保持原有"两者非空才走 S3，否则本地回退"的兼容语义，半配置拒绝只在配置/装配层生效。
//  2. MARKET_BASE_URL 协议白名单（DEBT-M5-006）：空 = 未配置（允许）；https:// 允许（须有主机名）；
//     http:// 仅非生产环境允许；其它协议（file://、ftp://、无协议等）或缺少主机名一律拒绝；
//     生产环境（APP_ENV=production）必须为 https://。
//  3. MARKET_DOWNLOAD_TIMEOUT_SECONDS 必须为正整数秒：Load 对显式非法/非正值写入负值哨兵（invalidDuration）→ 拒绝；
//     0 值表示未显式配置（直接构造 Config 的调用方），由 marketclient 按 max(30s, MARKET_HTTP_TIMEOUT_SECONDS) 取默认。
//  4. NETWORK_CONNECTOR_BACKOFF_BASE_SECONDS / NETWORK_CONNECTOR_BACKOFF_MAX_SECONDS 必须为正整数秒且 max >= base
//     （DEBT-M4-003）：Load 对显式非法/非正值写入负值哨兵 → 拒绝；0 值按默认 5s / 300s 处理（兼容直接构造 Config）。
func (c Config) Validate() error {
	endpoint := strings.TrimSpace(c.S3Endpoint)
	bucket := strings.TrimSpace(c.S3Bucket)
	if (endpoint == "") != (bucket == "") {
		return errors.New("S3_ENDPOINT 与 S3_BUCKET 必须同时配置（两者都为空表示禁用 S3，都非空表示启用）")
	}
	if err := c.validateMarketBaseURL(); err != nil {
		return err
	}
	if c.MarketDownloadTimeout < 0 {
		return errors.New("MARKET_DOWNLOAD_TIMEOUT_SECONDS 必须为正整数（秒）")
	}
	base := c.NetworkConnectorBackoffBase
	if base < 0 {
		return errors.New("NETWORK_CONNECTOR_BACKOFF_BASE_SECONDS 必须为正整数（秒）")
	}
	if base == 0 {
		base = 5 * time.Second
	}
	maxBackoff := c.NetworkConnectorBackoffMax
	if maxBackoff < 0 {
		return errors.New("NETWORK_CONNECTOR_BACKOFF_MAX_SECONDS 必须为正整数（秒）")
	}
	if maxBackoff == 0 {
		maxBackoff = 5 * time.Minute
	}
	if maxBackoff < base {
		return fmt.Errorf("NETWORK_CONNECTOR_BACKOFF_MAX_SECONDS 必须大于等于 NETWORK_CONNECTOR_BACKOFF_BASE_SECONDS（max=%s < base=%s）", maxBackoff, base)
	}
	return nil
}

// validateMarketBaseURL 校验 MARKET_BASE_URL 协议白名单（DEBT-M5-006）。
func (c Config) validateMarketBaseURL() error {
	raw := strings.TrimSpace(c.MarketBaseURL)
	if raw == "" {
		return nil // 未配置：Market 为可选上游，允许为空
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("MARKET_BASE_URL 不是合法 URL: %v", err)
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		if u.Host == "" {
			return errors.New("MARKET_BASE_URL 缺少主机名")
		}
		return nil
	case "http":
		if u.Host == "" {
			return errors.New("MARKET_BASE_URL 缺少主机名")
		}
		if c.IsProduction() {
			return errors.New("生产环境（APP_ENV=production）的 MARKET_BASE_URL 必须使用 https://")
		}
		return nil
	default:
		return fmt.Errorf("MARKET_BASE_URL 协议不受支持（仅允许 https://；非生产环境允许 http://），当前 scheme=%q", u.Scheme)
	}
}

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
