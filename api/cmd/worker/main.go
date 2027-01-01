// Command worker 运行后台任务：超时未支付订单取消、Outbox → Webhook 投递（含重试与 DLQ）。
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"niceshoply/api/internal/platform/config"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/telemetry"
	"niceshoply/api/internal/platform/tenant"
	"niceshoply/api/internal/server"
	"niceshoply/api/internal/worker"
)

func main() {
	cfg := config.Load()
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)
	if err := cfg.Validate(); err != nil {
		logger.Error("invalid_configuration", "error", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx = tenant.WithTenant(ctx, cfg.DefaultTenantID)

	shutdownTelemetry, err := telemetry.Init(ctx, cfg, logger)
	if err != nil {
		logger.Error("telemetry_init_failed", "error", err)
		os.Exit(1)
	}

	d, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		logger.Error("database_unavailable", "error", err)
		os.Exit(1)
	}
	defer d.Close()
	srv := server.New(d, cfg, logger)
	w := &worker.Worker{
		Orders: srv.Orders, Payment: srv.Payment, Dispatcher: srv.Webhooks, Notifications: srv.Notifications,
		NetworkConnector: srv.NetworkConnector, NetworkConnectorInterval: cfg.NetworkConnectorWorkerInterval,
		Log: logger,
	}
	logger.Info("worker_started", "interval_ms", cfg.WorkerInterval.Milliseconds())
	if err := w.Run(ctx, cfg.WorkerInterval); err != nil && ctx.Err() == nil {
		logger.Error("worker_exited", "error", err)
		os.Exit(1)
	}
	shCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := shutdownTelemetry(shCtx); err != nil {
		logger.Warn("telemetry_shutdown_failed", "error", err)
	}
	logger.Info("worker_stopped")
}
