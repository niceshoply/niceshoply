// Package worker 实现后台任务：超时未支付订单取消、Outbox → Webhook 投递、幂等键清理。
package worker

import (
	"context"
	"log/slog"
	"time"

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
	Log           *slog.Logger
}

// Result 单轮执行结果。
type Result struct {
	ExpiredPayments int
	ExpiredOrders   int
	Published       int
	Deliveries      int
	Notifications   int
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
