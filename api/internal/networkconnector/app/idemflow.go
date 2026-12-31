package app

import (
	"context"
	"encoding/json"

	"niceshoply/api/internal/platform/idem"
	"niceshoply/api/internal/platform/tenant"
)

// replayIdem 只读检查幂等记录：命中已完成请求直接回放；不存在返回 (nil, nil)。
func (s *Service) replayIdem(ctx context.Context, scope, key, fingerprint string) (*IdemResult, error) {
	tenantID := tenant.FromContext(ctx)
	rep, err := idem.Replay(ctx, s.D, tenantID, scope, key, fingerprint)
	if err != nil {
		return nil, err
	}
	if rep == nil {
		return nil, nil
	}
	return &IdemResult{Status: rep.Status, Body: rep.Body, Replayed: true}, nil
}

// runIdemWrite 在单事务内完成幂等占位→业务写→保存首次响应；事务回滚时幂等占位一并回滚。
// 注意：fn 在事务内执行，禁止在 fn 内调用外部 HTTP（connect/disconnect 的外部调用已在事务外完成）。
func (s *Service) runIdemWrite(ctx context.Context, scope, key, fingerprint string, fn func(txctx context.Context) (int, any, error)) (*IdemResult, error) {
	tenantID := tenant.FromContext(ctx)
	var result *IdemResult
	err := s.D.InTx(ctx, func(txctx context.Context) error {
		rep, err := idem.Begin(txctx, s.D, tenantID, scope, key, fingerprint)
		if err != nil {
			return err
		}
		if rep != nil {
			result = &IdemResult{Status: rep.Status, Body: rep.Body, Replayed: true}
			return nil
		}
		status, v, err := fn(txctx)
		if err != nil {
			return err
		}
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		if err := idem.Complete(txctx, s.D, tenantID, scope, key, status, b); err != nil {
			return err
		}
		result = &IdemResult{Status: status, Body: b}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}
