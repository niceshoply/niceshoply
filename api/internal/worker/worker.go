// Package worker 实现后台任务：超时未支付订单取消、Outbox → Webhook 投递、通知发送与保留清理、Network Connector 同步。
package worker

import (
	"context"
	"log/slog"
	"time"

	networkconnectorapp "niceshoply/api/internal/networkconnector/app"
	notificationapp "niceshoply/api/internal/notification/app"
	"niceshoply/api/internal/orders/app"
	paymentapp "niceshoply/api/internal/payment/app"
	"niceshoply/api/internal/platform/webhook"
)

// Worker 后台任务执行器。
type Worker struct {
	Orders        *app.Service
	Payment       *paymentapp.Service
	Dispatcher    *webhook.Dispatcher
	Notifications *notificationapp.Service
	// NetworkConnector 内置 Network Connector 客户端（默认关闭；启用时按 NetworkConnectorInterval 节流处理）。
	NetworkConnector         *networkconnectorapp.Service
	NetworkConnectorInterval time.Duration
	Log                      *slog.Logger

	ncLast time.Time
}

// Result 单轮执行结果。
type Result struct {
	ExpiredPayments int
	ExpiredOrders   int
	Published       int
	Deliveries      int
	Notifications   int
	// NotificationsCleaned 本轮保留清理删除的过期终态通知行数（DEBT-M2-005；RetentionDays<=0 时为 0）。
	NotificationsCleaned int
}

// RunOnce 执行一轮后台任务。
func (w *Worker) RunOnce(ctx context.Context) (Result, error) {
	var res Result
	now := time.Now().UTC()
	var err error
	if w.Payment != nil {
		// 先过期支付单（含超时未支付订单关联的 pending 单），再取消超时订单。
		res.ExpiredPayments, err = w.Payment.ExpirePendingPayments(ctx, now)
		if err != nil {
			return res, err
		}
	}
	n, err := w.Orders.ExpireOrders(ctx, now)
	res.ExpiredOrders = n
	if err != nil {
		return res, err
	}
	pub, del, err := w.Dispatcher.RunOnce(ctx)
	res.Published = pub
	res.Deliveries = del
	if err != nil {
		return res, err
	}
	if w.Notifications != nil {
		nr, err := w.Notifications.ProcessOnce(ctx)
		if err != nil {
			return res, err
		}
		res.Notifications = nr.Sent + nr.Skipped + nr.Failed
		// 通知记录保留清理（DEBT-M2-005）：与 SMTP 是否配置无关（ProcessOnce 在 Sender==nil 时跳过，但清理仍执行）；
		// RetentionDays<=0 表示禁用清理（CleanupExpired 直接返回 0）。错误向上返回由 Worker 下一轮重试。
		cleaned, err := w.Notifications.CleanupExpired(ctx)
		if err != nil {
			return res, err
		}
		res.NotificationsCleaned = cleaned
		if w.Log != nil && (res.Notifications > 0 || cleaned > 0) {
			w.Log.Info("notifications_processed",
				"notifications_sent", nr.Sent,
				"notifications_skipped", nr.Skipped,
				"notifications_failed", nr.Failed,
				"notifications_cleaned", cleaned,
				"notification_retention_days", w.Notifications.RetentionDays)
		}
	}
	// Network Connector：仅在部署启用时运行；失败只记录日志，不影响订单/支付/通知等交易相关任务。
	if w.NetworkConnector != nil && w.NetworkConnector.Enabled {
		interval := w.NetworkConnectorInterval
		if interval <= 0 {
			interval = 5 * time.Second
		}
		if w.ncLast.IsZero() || now.Sub(w.ncLast) >= interval {
			w.ncLast = now
			if _, err := w.NetworkConnector.ProcessOnce(ctx); err != nil && ctx.Err() == nil && w.Log != nil {
				w.Log.Warn("network_connector_worker_failed", "error", err)
			}
		}
	}
	return res, nil
}

// Run 循环执行直到 ctx 取消。
func (w *Worker) Run(ctx context.Context, interval time.Duration) error {
	if interval <= 0 {
		interval = 500 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if _, err := w.RunOnce(ctx); err != nil && ctx.Err() == nil {
			if w.Log != nil {
				w.Log.Error("worker_run_failed", "error", err)
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
