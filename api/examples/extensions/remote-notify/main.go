// remote-notify 示例 Remote App 的可执行入口：读取环境变量并启动 handler 包提供的 HTTP 处理器。
//
// 环境变量：
//   - NOTIFY_ADDR              监听地址（默认 ":8090"）
//   - PLATFORM_API_BASE_URL    平台 API 根地址（扩展数据 API 调用，如 http://127.0.0.1:8080）
//   - WEBHOOK_SECRET           平台下发的 Webhook 签名密钥（whsec_ 前缀）
//   - EXTENSION_ACCESS_TOKEN   扩展 OAuth access token（nsat_ 前缀，需 storage:kv / storage:records scope）
//   - NOTIFY_WEBHOOK_URL       可选：下游通知接收器地址（POST JSON 转发）
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"niceshoply/api/examples/extensions/remote-notify/handler"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	addr := envOr("NOTIFY_ADDR", ":8090")
	h := handler.NewHandler(handler.Config{
		WebhookSecret:   os.Getenv("WEBHOOK_SECRET"),
		PlatformAPIBase: os.Getenv("PLATFORM_API_BASE_URL"),
		AccessToken:     os.Getenv("EXTENSION_ACCESS_TOKEN"),
		NotifyURL:       os.Getenv("NOTIFY_WEBHOOK_URL"),
		Logger:          logger,
	})

	srv := &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
	}

	// 优雅退出：SIGINT / SIGTERM 时在 5s 内完成在途请求。
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	logger.Info("remote_notify_listening", "addr", addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("remote_notify_stopped", "addr", addr, "error", err.Error())
		os.Exit(1)
	}
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
