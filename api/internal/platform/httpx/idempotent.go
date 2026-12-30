package httpx

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/idem"
	"niceshoply/api/internal/platform/tenant"
)

// IdempotencyKey 读取并校验 Idempotency-Key 请求头。
func IdempotencyKey(r *http.Request) (string, error) {
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key == "" {
		return "", apperr.Required("Idempotency-Key")
	}
	if err := idem.ValidateKey(key); err != nil {
		return "", err
	}
	return key, nil
}

// RunIdempotent 在单事务内执行幂等写操作：
//   - 首次请求：占位幂等键 → 执行业务 fn → 保存响应（与业务写同事务提交）；
//   - 同键同请求：回放首次响应并带 Idempotency-Replayed: true；
//   - 同键不同请求：409 CONFLICT_IDEMPOTENCY；
//   - 业务失败：事务回滚，幂等占位一并回滚（可重试）。
func RunIdempotent(w http.ResponseWriter, r *http.Request, d *db.DB, scope, key, fingerprint string, fn func(ctx context.Context) (int, any, error)) {
	if err := idem.ValidateKey(key); err != nil {
		WriteError(w, r, err)
		return
	}
	tenantID := tenant.FromContext(r.Context())
	var status int
	var body []byte
	replayed := false
	err := d.InTx(r.Context(), func(ctx context.Context) error {
		res, err := idem.Begin(ctx, d, tenantID, scope, key, fingerprint)
		if err != nil {
			return err
		}
		if res != nil {
			status = res.Status
			body = res.Body
			replayed = true
			return nil
		}
		st, v, err := fn(ctx)
		if err != nil {
			return err
		}
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		if err := idem.Complete(ctx, d, tenantID, scope, key, st, b); err != nil {
			return err
		}
		status = st
		body = b
		return nil
	})
	if err != nil {
		WriteError(w, r, err)
		return
	}
	if replayed {
		w.Header().Set("Idempotency-Replayed", "true")
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
