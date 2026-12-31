package app

import (
	"context"
	"net/http"

	"niceshoply/api/internal/networkconnector/domain"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/audit"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
)

// Connect 绑定连接 Network：
//  1. 校验请求（400）与部署配置（启用开关/主密钥/已有连接 409）；
//  2. 事务外调用 Network POST /connector/v1/nodes/register（超时 5s，不签名）；
//  3. AES-256-GCM 加密 node_secret 后，在单事务内落库连接（generation=1、full_sync_id 新生成）、
//     写审计并保存幂等响应；落库失败整体回滚，不留下半连接状态。
//
// 幂等：先只读 Replay 快速回放；首次请求在最终事务内 Begin/Complete 仲裁并发重复键。
func (s *Service) Connect(ctx context.Context, req ConnectRequest, key, fingerprint string, meta AuditMeta) (*IdemResult, error) {
	tenantID := tenant.FromContext(ctx)
	if !s.Enabled {
		return nil, errConnectorDisabled()
	}
	if res, err := s.replayIdem(ctx, ScopeConnect, key, fingerprint); err != nil || res != nil {
		return res, err
	}
	norm, err := domain.ValidateConnectInput(domain.ConnectInput{
		NetworkBaseURL: req.NetworkBaseURL,
		BindingCode:    req.BindingCode,
		NodeName:       req.NodeName,
		OfficialDomain: req.OfficialDomain,
	}, s.StorefrontPublicURL)
	if err != nil {
		return nil, err
	}
	if s.BaseURL != "" && norm.NetworkBaseURL != s.BaseURL {
		return nil, apperr.Validation("network_base_url", "must match configured NETWORK_CONNECTOR_BASE_URL")
	}
	if !ValidSecretKey(s.SecretKey) {
		return nil, apperr.New(apperr.CodeInternal, "NETWORK_CONNECTOR_SECRET_KEY is not configured (must be base64-encoded 32 bytes)")
	}
	var connected bool
	if err := s.D.Q(ctx).QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM networkconnector.connections
		WHERE tenant_id = $1::uuid AND status IN ('active', 'error'))`, tenantID).Scan(&connected); err != nil {
		return nil, err
	}
	if connected {
		return nil, errConflictState("network connector is already connected or in error state")
	}

	regReq := domain.NodeRegisterRequest{
		BindingCode:     norm.BindingCode,
		NodeName:        norm.NodeName,
		OfficialDomain:  norm.OfficialDomain,
		ProtocolVersion: domain.ProtocolVersion,
		NodeURL:         domain.ValidateNodeURL(s.StorefrontPublicURL),
	}
	reg, err := s.registerNode(ctx, norm.NetworkBaseURL, regReq)
	if err != nil {
		return nil, mapConnectRegisterErr(err)
	}
	nodeID := ids.Normalize(reg.NodeID)
	if nodeID == "" || reg.NodeSecret == "" || len(reg.NodeSecret) < 16 || reg.Status != domain.StatusActive ||
		reg.HeartbeatIntervalSeconds < domain.MinHeartbeatSecond || reg.HeartbeatIntervalSeconds > domain.MaxHeartbeatSecond {
		s.logger().Warn("network_connector_register_invalid_response")
		return nil, errNetworkUnavailable("network register returned an invalid response")
	}
	encrypted, err := EncryptSecret(s.SecretKey, []byte(reg.NodeSecret))
	if err != nil {
		return nil, apperr.New(apperr.CodeInternal, "failed to encrypt node secret")
	}

	return s.runIdemWrite(ctx, ScopeConnect, key, fingerprint, func(txctx context.Context) (int, any, error) {
		var active bool
		if err := s.D.Q(txctx).QueryRow(txctx, `
			SELECT EXISTS(SELECT 1 FROM networkconnector.connections
			WHERE tenant_id = $1::uuid AND status IN ('active', 'error'))`, tenantID).Scan(&active); err != nil {
			return 0, nil, err
		}
		if active {
			return 0, nil, errConflictState("network connector is already connected or in error state")
		}
		now := s.now()
		connID := ids.New()
		syncID := ids.New()
		_, err := s.D.Q(txctx).Exec(txctx, `
			INSERT INTO networkconnector.connections (
				tenant_id, id, network_base_url, node_id, node_name, official_domain, node_secret_encrypted,
				status, heartbeat_interval_seconds, max_batch_items, max_event_items,
				full_sync_generation, full_sync_id, full_sync_generated_generation,
				outbox_cursor_at, outbox_cursor_id, connected_at, created_at, updated_at
			) VALUES (
				$1::uuid, $2::uuid, $3, $4::uuid, $5, $6, $7,
				'active', $8, $9, $10,
				1, $11::uuid, 0,
				now(), $13::uuid, $12, $12, $12
			)`,
			tenantID, connID, norm.NetworkBaseURL, nodeID, norm.NodeName, norm.OfficialDomain, encrypted,
			reg.HeartbeatIntervalSeconds, s.batchSize(), s.eventMaxItems(),
			syncID, now, ids.NilUUID)
		if err != nil {
			if _, ok := db.IsUniqueViolation(err); ok {
				return 0, nil, errConflictState("network connector is already connected or in error state")
			}
			return 0, nil, err
		}
		if err := audit.Write(txctx, s.D, audit.Entry{
			TenantID:     tenantID,
			ActorType:    audit.ActorAdmin,
			ActorID:      meta.ActorID,
			Action:       AuditActionConnected,
			ResourceType: "network_connector",
			ResourceID:   connID,
			After: map[string]any{
				"node_id":              nodeID,
				"node_name":            norm.NodeName,
				"network_base_url":     norm.NetworkBaseURL,
				"official_domain":      norm.OfficialDomain,
				"full_sync_generation": 1,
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
