// Package idem 实现写接口幂等（platform.idempotency_keys）。同键同请求返回首次结果；同键不同请求返回 409 CONFLICT_IDEMPOTENCY。
package idem

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/db"
)

// TTL 幂等记录保留时长。
const TTL = 24 * time.Hour

// Result 幂等重放结果。
type Result struct {
	Status int
	Body   []byte
}

// ValidateKey 校验 Idempotency-Key 长度（16~255）。
func ValidateKey(key string) error {
	if len(key) < 16 || len(key) > 255 || strings.TrimSpace(key) == "" {
		return apperr.InvalidFormat("Idempotency-Key", "must be 16-255 characters")
	}
	return nil
}

// Fingerprint 计算请求指纹（对参数做规范 JSON 序列化后 SHA-256）。
func Fingerprint(parts ...any) string {
	b, _ := json.Marshal(parts)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Begin 在当前事务中占位幂等键。
// 返回值 replay != nil 表示命中已完成记录，应直接回放；replay == nil 表示首次请求，可继续执行业务。
func Begin(ctx context.Context, d *db.DB, tenantID, scope, key, requestHash string) (*Result, error) {
	if err := ValidateKey(key); err != nil {
		return nil, err
	}
	q := d.Q(ctx)
	tag, err := q.Exec(ctx, `
		INSERT INTO platform.idempotency_keys (tenant_id, scope, idempotency_key, request_hash, expires_at)
		VALUES ($1::uuid, $2, $3, $4, now() + interval '24 hours')
		ON CONFLICT (tenant_id, scope, idempotency_key) DO NOTHING`,
		tenantID, scope, key, requestHash)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 1 {
		return nil, nil
	}
	// 冲突：读取已有记录（FOR UPDATE 保证并发请求串行）。
	var storedHash string
	var status *int
	var body []byte
	var expired bool
	err = q.QueryRow(ctx, `
		SELECT request_hash, response_status, response_body, expires_at < now()
		FROM platform.idempotency_keys
		WHERE tenant_id = $1::uuid AND scope = $2 AND idempotency_key = $3
		FOR UPDATE`, tenantID, scope, key).Scan(&storedHash, &status, &body, &expired)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, apperr.New(apperr.CodeConflictIdempotent, "idempotency key state changed, retry")
		}
		return nil, err
	}
	if expired {
		// 过期键：重置为新请求
		_, err = q.Exec(ctx, `
			UPDATE platform.idempotency_keys
			SET request_hash = $4, response_status = NULL, response_body = NULL, created_at = now(), expires_at = now() + interval '24 hours'
			WHERE tenant_id = $1::uuid AND scope = $2 AND idempotency_key = $3`,
			tenantID, scope, key, requestHash)
		if err != nil {
			return nil, err
		}
		return nil, nil
	}
	if storedHash != requestHash {
		return nil, apperr.New(apperr.CodeConflictIdempotent, "Idempotency-Key reused with a different request")
	}
	if status == nil {
		return nil, apperr.New(apperr.CodeConflictIdempotent, "request with this Idempotency-Key is still in progress")
	}
	return &Result{Status: *status, Body: body}, nil
}

// Replay 只读检查幂等记录（用于事务外存在外部 HTTP 调用的写流程，避免事务内调用外部服务）：
//   - 命中已完成且请求摘要一致：返回首次响应（调用方带 Idempotency-Replayed: true 回放）；
//   - 记录不存在或已过期：返回 (nil, nil)；
//   - 同键不同请求或首次请求仍在进行中：返回 409 CONFLICT_IDEMPOTENCY。
//
// 注意：Replay 不加行锁；首次请求最终仍需在业务事务内调用 Begin 完成占位/冲突仲裁与 Complete 保存响应。
func Replay(ctx context.Context, d *db.DB, tenantID, scope, key, requestHash string) (*Result, error) {
	if err := ValidateKey(key); err != nil {
		return nil, err
	}
	var storedHash string
	var status *int
	var body []byte
	var expired bool
	err := d.Q(ctx).QueryRow(ctx, `
		SELECT request_hash, response_status, response_body, expires_at < now()
		FROM platform.idempotency_keys
		WHERE tenant_id = $1::uuid AND scope = $2 AND idempotency_key = $3`,
		tenantID, scope, key).Scan(&storedHash, &status, &body, &expired)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	if expired {
		return nil, nil
	}
	if storedHash != requestHash {
		return nil, apperr.New(apperr.CodeConflictIdempotent, "Idempotency-Key reused with a different request")
	}
	if status == nil {
		return nil, apperr.New(apperr.CodeConflictIdempotent, "request with this Idempotency-Key is still in progress")
	}
	return &Result{Status: *status, Body: body}, nil
}

// Complete 保存首次响应（在 Begin 所在同一事务内提交）。
func Complete(ctx context.Context, d *db.DB, tenantID, scope, key string, status int, body []byte) error {
	if len(body) == 0 {
		body = []byte("{}")
	}
	_, err := d.Q(ctx).Exec(ctx, `
		UPDATE platform.idempotency_keys
		SET response_status = $4, response_body = $5::jsonb
		WHERE tenant_id = $1::uuid AND scope = $2 AND idempotency_key = $3`,
		tenantID, scope, key, status, string(body))
	return err
}
