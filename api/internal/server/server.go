// Package server 组装全部模块的 HTTP 路由、中间件与依赖。cmd/api 与集成测试共用。
package server

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	cartapp "niceshoply/api/internal/cart/app"
	carthttp "niceshoply/api/internal/cart/http"
	catalogapp "niceshoply/api/internal/catalog/app"
	cataloghttp "niceshoply/api/internal/catalog/http"
	contentapp "niceshoply/api/internal/content/app"
	contenthttp "niceshoply/api/internal/content/http"
	customerapp "niceshoply/api/internal/customer/app"
	customerhttp "niceshoply/api/internal/customer/http"
	extensionapp "niceshoply/api/internal/extension/app"
	extensionhttp "niceshoply/api/internal/extension/http"
	pub "niceshoply/api/internal/gen/contracts/publicapi"
	identityapp "niceshoply/api/internal/identity/app"
	identityhttp "niceshoply/api/internal/identity/http"
	inventoryapp "niceshoply/api/internal/inventory/app"
	inventoryhttp "niceshoply/api/internal/inventory/http"
	mcphttp "niceshoply/api/internal/mcp/http"
	mediaapp "niceshoply/api/internal/media/app"
	mediahttp "niceshoply/api/internal/media/http"
	networkconnectorapp "niceshoply/api/internal/networkconnector/app"
	networkconnectorhttp "niceshoply/api/internal/networkconnector/http"
	notificationapp "niceshoply/api/internal/notification/app"
	ordersapp "niceshoply/api/internal/orders/app"
	ordershttp "niceshoply/api/internal/orders/http"
	paymentapp "niceshoply/api/internal/payment/app"
	paymenthttp "niceshoply/api/internal/payment/http"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/config"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/flags"
	"niceshoply/api/internal/platform/httpapi"
	"niceshoply/api/internal/platform/httpx"
	"niceshoply/api/internal/platform/marketclient"
	"niceshoply/api/internal/platform/metrics"
	"niceshoply/api/internal/platform/objstore"
	"niceshoply/api/internal/platform/redisx"
	"niceshoply/api/internal/platform/webhook"
	pricingapp "niceshoply/api/internal/pricing/app"
	themeapp "niceshoply/api/internal/theme/app"
	themehttp "niceshoply/api/internal/theme/http"
)

// Server 聚合各模块服务与 HTTP 处理器。
type Server struct {
	Cfg   config.Config
	DB    *db.DB
	Log   *slog.Logger
	Flags *flags.Service

	Identity      *identityapp.Service
	Catalog       *catalogapp.Service
	Inventory     *inventoryapp.Service
	Pricing       *pricingapp.Service
	Cart          *cartapp.Service
	Orders        *ordersapp.Service
	Payment       *paymentapp.Service
	Content       *contentapp.Service
	Customers     *customerapp.Service
	Webhooks      *webhook.Dispatcher
	Notifications *notificationapp.Service
	Extensions    *extensionapp.Service
	ExtensionPkgs *extensionapp.PackageService
	Media         *mediaapp.Service
	Themes        *themeapp.Service
	// NetworkConnector 是内置的 Network Connector 客户端（默认关闭；M4-02 / RFC-2027-007）。
	NetworkConnector *networkconnectorapp.Service
	// Market 是 Market Public API 客户端（可选上游；M5-03 / RFC-2027-008；MARKET_BASE_URL 为空时未配置）。
	Market  *marketclient.Client
	Metrics *metrics.Metrics

	handler http.Handler
}

// New 创建并装配服务。
func New(d *db.DB, cfg config.Config, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	// 配置一致性校验（DEBT-M2-014）：S3 半配置（仅 S3Endpoint 或仅 S3Bucket）不得静默回退本地存储。
	// server.New 不返回 error（启动路径与测试调用方约定），在启动阶段记录错误并 panic 使进程快速失败。
	if err := cfg.Validate(); err != nil {
		logger.Error("invalid configuration", "error", err)
		panic(err)
	}
	fl := flags.NewService(d)
	if rdb, err := redisx.New(cfg.RedisURL, cfg.RedisKeyPrefix); err != nil {
		logger.Warn("redis disabled for feature flags: invalid REDIS_URL", "error", err)
	} else if rdb != nil {
		// Redis 可用性不阻塞启动：客户端惰性连接，广播订阅在后台重试；不可达时缓存在本实例内仍有效。
		fl = flags.NewServiceWithRedis(d, rdb, cfg.RedisKeyPrefix)
	}
	inv := inventoryapp.New(d)
	cat := catalogapp.New(d, inv, inv, fl)
	inv.SKUExists = cat.SKUExists
	pr := pricingapp.New(d)
	cart := cartapp.New(d, cat, pr, inv)
	orders := ordersapp.New(d, inv, cart, pr)
	pay := paymentapp.New(d, orders, inv, cfg.SandboxSecret, cfg.PublicBaseURL)
	content := contentapp.New(d)
	customers := customerapp.New(d)
	ident := identityapp.New(d, cfg)
	disp := webhook.NewDispatcher(d)

	notif := notificationapp.New(d, orders)
	// 通知发送记录保留期（DEBT-M2-005）：NOTIFICATION_RETENTION_DAYS 默认 90 天；<=0 表示禁用终态通知清理。
	notif.RetentionDays = cfg.NotificationRetentionDays
	ext := extensionapp.New(d)
	ext.Log = logger
	extPkgs := extensionapp.NewPackageService(d, cfg.ExtensionRegistryDir, cfg.ExtensionSourceRoots, cfg.ExtensionAllowUnsigned)
	extPkgs.Log = logger
	// NiceShoply × Market 集成（M5-03 / RFC-2027-008）：可选上游；MARKET_BASE_URL 为空表示未配置（返回 503 MARKET_UNAVAILABLE）。
	// 元数据请求使用 MARKET_HTTP_TIMEOUT_SECONDS；制品下载使用独立的 MARKET_DOWNLOAD_TIMEOUT_SECONDS（DEBT-M5-006）。
	marketClient := marketclient.New(cfg.MarketBaseURL, cfg.MarketHTTPTimeout, cfg.MarketDownloadTimeout, cfg.MarketMaxArtifactBytes)
	extPkgs.Market = marketClient
	med := mediaapp.New(d, cfg)
	var objStore objstore.Store
	if store, err := objstore.New(cfg); err != nil {
		logger.Warn("extension objects storage unavailable", "error", err)
	} else {
		ext.Objects = store
		objStore = store
		// 仅当 S3 实际启用（S3Endpoint 与 S3Bucket 均非空）时媒体库才走对象存储适配器；
		// 未配置 S3 时 media.Objects 保持 nil，沿用 MediaRoot 本地盘行为（完全兼容）。
		if strings.TrimSpace(cfg.S3Endpoint) != "" && strings.TrimSpace(cfg.S3Bucket) != "" {
			med.Objects = store
		}
	}
	themes := themeapp.New(d, objStore, logger)
	themes.Market = marketClient
	nc := networkconnectorapp.New(d, cfg, logger)
	nc.Catalog = cat
	notif.From = cfg.SMTPFrom
	notif.Log = logger
	if cfg.SMTPHost != "" {
		notif.Sender = notificationapp.NewSMTPSender(notificationapp.SMTPConfig{
			Host:     cfg.SMTPHost,
			Port:     cfg.SMTPPort,
			Username: cfg.SMTPUsername,
			Password: cfg.SMTPPassword,
		})
	}

	s := &Server{
		Cfg: cfg, DB: d, Log: logger, Flags: fl,
		Identity: ident, Catalog: cat, Inventory: inv, Pricing: pr, Cart: cart, Orders: orders,
		Payment: pay, Content: content, Customers: customers, Webhooks: disp, Notifications: notif, Extensions: ext, ExtensionPkgs: extPkgs, Media: med, Themes: themes, NetworkConnector: nc, Market: marketClient, Metrics: metrics.New(),
	}
	s.handler = s.buildRouter()
	return s
}

// Handler 返回完整 HTTP 处理器。
func (s *Server) Handler() http.Handler { return s.handler }

func (s *Server) buildRouter() http.Handler {
	r := chi.NewRouter()
	// OTel HTTP 追踪（OTLPEndpoint 为空时为 in-process span，不导出）；访问日志携带 trace_id。
	r.Use(otelhttp.NewMiddleware(s.Cfg.OTELServiceName))
	r.Use(s.Metrics.Middleware)
	r.Use(httpx.RequestID(s.Cfg.DefaultTenantID))
	r.Use(httpx.AccessLog(s.Log))
	r.Use(httpx.Recover(s.Log))
	r.Use(httpx.CORS(s.Cfg.AllowedOrigins))
	r.Use(middleware.GetHead)

	r.NotFound(func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteError(w, r, apperr.NotFound("route not found"))
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteError(w, r, apperr.New(apperr.CodeValidationFailed, "method not allowed"))
	})

	r.Get("/healthz", s.healthz)
	r.Get("/readyz", s.readyz)
	r.Get("/metrics", s.Metrics.Handler().ServeHTTP)

	idH := identityhttp.New(s.Identity)
	catH := cataloghttp.New(s.Catalog)
	cartH := carthttp.New(s.Cart)
	ordH := ordershttp.New(s.Orders, s.Cart, s.Pricing, s.Payment)
	payH := paymenthttp.New(s.Payment)
	custH := &customerhttp.Handler{Addresses: s.Customers, Identity: s.Identity}
	contentH := contenthttp.New(s.Content)
	invH := inventoryhttp.New(s.Inventory)
	platH := httpapi.New(s.DB, s.Flags, s.Webhooks)
	extH := extensionhttp.New(s.Extensions)
	pkgH := extensionhttp.NewPackageHandler(s.ExtensionPkgs)
	marketH := extensionhttp.NewMarketHandler(s.DB, s.Market)
	medH := mediahttp.New(s.Media)
	thH := themehttp.New(s.Themes)
	nchH := networkconnectorhttp.New(s.NetworkConnector)
	// 管理后台 MCP 网关（RFC-2027-012 §4.2.2 / 契约 contracts/mcp/niceshoply-admin-mcp-v1.yaml）：
	// POST /api/admin/v1/mcp 复用 RequireAdmin("")（权限按工具逐个校验）；GET/DELETE 在鉴权外返回 405 + Allow: POST。
	mcpH := mcphttp.New(s.Orders, s.Payment, s.Catalog, s.Inventory, s.DB, s.Log)

	optionalCustomer := idH.OptionalCustomer
	requireCustomer := idH.RequireCustomer
	requireAdmin := idH.RequireAdmin

	// 公开 API
	idH.RegisterPublicRoutes(r)
	catH.RegisterPublicRoutes(r)
	cartH.RegisterPublicRoutes(r, optionalCustomer, requireCustomer)
	ordH.RegisterPublicRoutes(r, optionalCustomer, requireCustomer)
	payH.RegisterPublicRoutes(r, optionalCustomer)
	custH.RegisterPublicRoutes(r, requireCustomer)
	contentH.RegisterPublicRoutes(r)
	platH.RegisterPublicRoutes(r)
	medH.RegisterPublicRoutes(r)
	thH.RegisterPublicRoutes(r)

	// 管理 API
	idH.RegisterAdminRoutes(r)
	catH.RegisterAdminRoutes(r, requireAdmin)
	ordH.RegisterAdminRoutes(r, requireAdmin)
	invH.RegisterAdminRoutes(r, requireAdmin)
	platH.RegisterAdminRoutes(r, requireAdmin)
	medH.RegisterAdminRoutes(r, requireAdmin)
	// 主题管理 API（RFC-2027-006 / DEBT-M2-001）
	thH.RegisterRoutes(r, requireAdmin)

	// Network Connector 管理 API（/api/admin/v1/network-connector*，RFC-2027-007 / M4-02）
	nchH.RegisterRoutes(r, requireAdmin)

	// 扩展宿主 API（/api/admin/v1/extensions*、/api/ext/v1/*）
	extH.RegisterRoutes(r, requireAdmin)
	extH.RegisterAdminRoutes(r, requireAdmin)
	// 扩展 Admin Slot session 与 Webhook 订阅摘要（/api/ext/v1/slot-session、/api/admin/v1/admin-slots、扩展 webhooks 摘要）
	extH.RegisterSlotRoutes(r, requireAdmin)
	// 扩展包管理与本地 Registry（RFC-2027-005）
	pkgH.RegisterPackageRoutes(r, requireAdmin)
	// Market 列表代理（GET /api/admin/v1/market/listings，RFC-2027-008 / M5-03）
	marketH.RegisterRoutes(r, requireAdmin)
	// 管理后台 MCP 网关（POST /api/admin/v1/mcp，RFC-2027-012 §4.2.2；GET/DELETE → 405 Allow: POST）
	mcpH.RegisterRoutes(r, requireAdmin)

	return r
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSON(w, http.StatusOK, pub.HealthResponse{Status: pub.Ok})
}

func (s *Server) readyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	checks := map[string]string{"database": "ok"}
	status := pub.Ok
	code := http.StatusOK
	if err := s.DB.Ping(ctx); err != nil {
		checks["database"] = "error"
		status = pub.Unavailable
		code = http.StatusServiceUnavailable
	}
	httpx.WriteJSON(w, code, pub.HealthResponse{Status: status, Checks: &checks})
}
