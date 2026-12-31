package app

import (
	"context"
	"net/http"

	"niceshoply/api/internal/networkconnector/domain"
	"niceshoply/api/internal/platform/audit"
	"niceshoply/api/internal/platform/tenant"
)

// Disconnect 断开 Network 连接：
//   - 本地始终清除加密保存的节点凭据（node_secret_encrypted=NULL）、状态置 disconnected，并把该连接未发送的
//     批次/事件置 dead，worker 不再发送任何出站请求（离线可成功）；
//   - 若配置了 Network 管理端 Token，则在事务外尽力调用 POST /api/admin/v1/nodes/{nodeId}/revoke，失败仅记录 last_error；
//   - 未连接或未启用时幂等返回当前状态（200）。
func (s *Service) Disconnect(ctx context.Context, key, fingerprint string, meta AuditMeta) (*IdemResult, error) {
	tenantID := tenant.FromContext(ctx)
	if res, err := s.replayIdem(ctx, ScopeDisconnect, key, fingerprint); err != nil || res != nil {
		return res, err
	}

	remoteNote := ""
	remoteSummary := "skipped"
	if s.Enabled && s.NetworkAdminToken != "" {
		conn, err := s.loadActiveConnection(ctx, tenantID, false)
		if err != nil {
			return nil, err
		}
		if conn != nil {
			if err := s.revokeRemoteNode(ctx, conn.NetworkBaseURL, conn.NodeID); err != nil {
				remoteNote = truncateText("remote revoke failed: "+err.Error(), 300)
				remoteSummary = "failed"
				s.logger().Warn("network_connector_remote_revoke_failed", "node_id", conn.NodeID, "error", err)
			} else {
				remoteSummary = "revoked"
			}
		}
	}

	return s.runIdemWrite(ctx, ScopeDisconnect, key, fingerprint, func(txctx context.Context) (int, any, error) {
		if !s.Enabled {
			return http.StatusOK, &Status{Enabled: false, State: domain.StateDisabled}, nil
		}
		conn, err := s.loadActiveConnection(txctx, tenantID, true)
		if err != nil {
			return 0, nil, err
		}
		if conn == nil {
			st, err := s.computeStatus(txctx, tenantID)
			if err != nil {
				return 0, nil, err
			}
			return http.StatusOK, st, nil
		}
		now := s.now()
		var note any
		if remoteNote != "" {
			note = remoteNote
		}
		if _, err := s.D.Q(txctx).Exec(txctx, `
			UPDATE networkconnector.connections
			SET status = 'disconnected', node_secret_encrypted = NULL, disconnected_at = $3,
			    last_error = $4, updated_at = $3
			WHERE tenant_id = $1::uuid AND id = $2::uuid`,
			tenantID, conn.ID, now, note); err != nil {
			return 0, nil, err
		}
		if _, err := s.D.Q(txctx).Exec(txctx, `
			UPDATE networkconnector.sync_batches
			SET status = 'dead', last_error = COALESCE(last_error, 'network connector disconnected'),
			    next_attempt_at = NULL, updated_at = $3
			WHERE tenant_id = $1::uuid AND connection_id = $2::uuid AND status IN ('pending', 'failed')`,
			tenantID, conn.ID, now); err != nil {
			return 0, nil, err
		}
		if _, err := s.D.Q(txctx).Exec(txctx, `
			UPDATE networkconnector.event_queue
			SET status = 'dead', last_error = COALESCE(last_error, 'network connector disconnected'), updated_at = $2
			WHERE tenant_id = $1::uuid AND status IN ('pending', 'batched')`,
			tenantID, now); err != nil {
			return 0, nil, err
		}
		if err := audit.Write(txctx, s.D, audit.Entry{
			TenantID:     tenantID,
			ActorType:    audit.ActorAdmin,
			ActorID:      meta.ActorID,
			Action:       AuditActionDisconnected,
			ResourceType: "network_connector",
			ResourceID:   conn.ID,
			Before: map[string]any{
				"status":           conn.Status,
				"node_id":          conn.NodeID,
				"node_name":        conn.NodeName,
				"network_base_url": conn.NetworkBaseURL,
			},
			After: map[string]any{
				"status":           domain.StatusDisconnected,
				"node_id":          conn.NodeID,
				"network_base_url": conn.NetworkBaseURL,
				"remote_revoke":    remoteSummary,
			},
			RequestID: meta.RequestID,
			IP:        meta.IP,
		}); err != nil {
			return 0, nil, err
		}
		st, err := s.computeStatus(txctx, tenantID)
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, st, nil
	})
}
