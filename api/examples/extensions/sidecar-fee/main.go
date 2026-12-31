// sidecar-fee 示例 Sidecar 扩展的可执行入口：
//  1. 读取 EXAMPLE_FAULT=crash-on-start 时立刻以退出码 3 退出（故障注入）；
//  2. 读取监听地址 SIDECAR_ADDR（否则 127.0.0.1:${PORT}）与会话令牌 SIDECAR_TOKEN；
//  3. 启动 server 包提供的 Sidecar RPC v1 HTTP 服务。
package main

import (
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"niceshoply/api/examples/extensions/sidecar-fee/server"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	fault := strings.TrimSpace(os.Getenv("EXAMPLE_FAULT"))

	// 故障注入：启动即崩溃（Supervisor.Start 应返回 ErrStartFailed 且不注册实例）。
	if fault == server.FaultCrashOnStart {
		logger.Error("sidecar_fee_fault_crash_on_start", "exit_code", 3)
		os.Exit(3)
	}

	addr := strings.TrimSpace(os.Getenv("SIDECAR_ADDR"))
	if addr == "" {
		port := strings.TrimSpace(os.Getenv("PORT"))
		if port == "" {
			logger.Error("sidecar_fee_missing_addr", "detail", "SIDECAR_ADDR or PORT must be set")
			os.Exit(2)
		}
		addr = "127.0.0.1:" + port
	}
	token := os.Getenv("SIDECAR_TOKEN")

	h := server.NewHandler(server.Config{
		Token:  token,
		Fault:  fault,
		Logger: logger,
	})
	srv := &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
	}
	logger.Info("sidecar_fee_listening", "addr", addr, "version", server.Version, "fault", fault)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("sidecar_fee_listen_failed", "addr", addr, "error", err.Error())
		os.Exit(2)
	}
}
