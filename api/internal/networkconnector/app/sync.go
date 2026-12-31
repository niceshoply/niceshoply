package app

import (
	"context"
	"net/http"

	"niceshoply/api/internal/platform/audit"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
)

// RequestSync 触发新的全量同步代次（异步）：事务内锁连接行，递增 full_sync_generation 并生成新的 full_sync_id，
// 写审计后立即返回 202 {queued:true}；worker 下一轮为该代次生成并发送 Feed 批次。未连接/启用/异常状态返回 409 CONFLICT_STATE。
func (s *Service) RequestSync(ctx context.Context, key, fingerprint string, meta AuditMeta) (*IdemResult, error) {
	tenantID := tenant.FromContext(ctx)
	if !s.Enabled {
		return nil, errConflictState("network connector is disabled")
	}
	if res, err := s.replayIdem(ctx, ScopeSync, key, fingerprint); err != nil || res != nil {
		return res, err
	}
	return s.runIdemWrite(ctx, ScopeSync, key, fingerprint, func(txctx context.Context) (int, any, error) {
		var connID, nodeID string
		err := s.D.Q(txctx).QueryRow(txctx, `
			SELECT id::text, node_id::text FROM networkconnector.connections
			WHERE tenant_id = $1::uuid AND status = 'active'
			FOR UPDATE`, tenantID).Scan(&connID, &nodeID)
		if err != nil {
			if isNoRowsErr(err) {
				return 0, nil, errConflictState("network connector is not connected")
			}
			return 0, nil, err
		}
		now := s.now()
		syncID := ids.New()
		var generation int64
		if err := s.D.Q(txctx).QueryRow(txctx, `
			UPDATE networkconnector.connections
			SET full_sync_generation = full_sync_generation + 1, full_sync_id = $3::uuid, updated_at = $4
			WHERE tenant_id = $1::uuid AND id = $2::uuid
			RETURNING full_sync_generation`, tenantID, connID, syncID, now).Scan(&generation); err != nil {
			return 0, nil, err
		}
		if err := audit.Write(txctx, s.D, audit.Entry{
			TenantID:     tenantID,
			ActorType:    audit.ActorAdmin,
			ActorID:      meta.ActorID,
			Action:       AuditActionSyncRequest,
			ResourceType: "network_connector",
			ResourceID:   connID,
			After: map[string]any{
				"node_id":              nodeID,
				"full_sync_generation": generation,
				"full_sync_id":         syncID,
			},
			RequestID: meta.RequestID,
			IP:        meta.IP,
		}); err != nil {
			return 0, nil, err
		}
		return http.StatusAccepted, map[string]bool{"queued": true}, nil
	})
}
