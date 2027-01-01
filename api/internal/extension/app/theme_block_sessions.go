package app

import (
	"context"
	"encoding/json"
	"time"

	"niceshoply/api/internal/extension/domain"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/audit"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
)

// ThemeBlockSessionInput POST /api/ext/v1/theme-block-session 输入
// （冻结契约中该路径没有 security，属于公开端点，由 Storefront 服务端在渲染 app-block iframe 时调用）。
type ThemeBlockSessionInput struct {
	PluginID   string
	BlockID    string
	Template   string
	ResourceID string
	RequestID  string
	IP         string
}

// ThemeBlockSession 签发的 Theme App Extension 区块 session（SessionToken 为明文，只在本次响应返回一次；
// 数据库仅存 SHA-256 hash）。契约响应只包含 SessionToken/ExpiresIn/Scope/PluginID/BlockID，
// Template/ResourceID/SessionID/ExpiresAt 仅用于审计与内部记录。
type ThemeBlockSession struct {
	SessionID    string
	SessionToken string
	ExpiresIn    int
	ExpiresAt    time.Time
	Scope        string
	PluginID     string
	BlockID      string
	Template     string
	ResourceID   string
}

// IssueThemeBlockSession 为指定插件 / 区块 / 页面模板上下文签发一个短期 theme_ext session token（TTL 300s）。
// 校验顺序（均针对当前租户）：输入格式（400）→ installation 存在（404）→ 已启用（403 EXT_PLUGIN_DISABLED）
// → runtime 为 remote 且 Manifest themeExtensions 声明该 block_id（400）→ Manifest capabilities 与
// granted_capabilities 均含 theme:extension（403 AUTH_FORBIDDEN）。
// 公开端点无认证主体，审计 actor 记为 system。
func (s *Service) IssueThemeBlockSession(ctx context.Context, in ThemeBlockSessionInput) (*ThemeBlockSession, error) {
	if errs := domain.ValidateThemeBlockSessionInput(in.PluginID, in.BlockID, in.Template, in.ResourceID); len(errs) > 0 {
		return nil, errValidation("theme block session request invalid", errs)
	}
	tenantID := tenant.FromContext(ctx)
	var out *ThemeBlockSession
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		q := s.D.Q(ctx)
		var instID, status, runtimeType string
		var manifestRaw []byte
		var caps, granted []string
		err := q.QueryRow(ctx, `
			SELECT id::text, status, runtime_type, manifest, capabilities, granted_capabilities
			FROM extension.installations
			WHERE tenant_id = $1::uuid AND plugin_id = $2
			FOR SHARE`, tenantID, in.PluginID).Scan(&instID, &status, &runtimeType, &manifestRaw, &caps, &granted)
		if err != nil {
			if db.IsNoRows(err) {
				return apperr.NotFound("extension installation not found")
			}
			return err
		}
		if status != domain.StatusEnabled {
			return errPluginDisabled("extension is not enabled")
		}
		if runtimeType != "remote" {
			return apperr.Validation("block_id", "block is not declared in manifest themeExtensions")
		}
		var m domain.Manifest
		if err := json.Unmarshal(manifestRaw, &m); err != nil {
			return err
		}
		if _, ok := m.ThemeBlock(in.BlockID); !ok {
			return apperr.Validation("block_id", "block is not declared in manifest themeExtensions")
		}
		if !domain.HasScope(m.Capabilities, domain.CapThemeExtension) || !domain.HasScope(granted, domain.CapThemeExtension) {
			return apperr.New(apperr.CodeForbidden, "theme:extension capability is not granted")
		}
		token := domain.GenerateThemeBlockSessionToken()
		sessionID := ids.New()
		var expiresAt time.Time
		if err := q.QueryRow(ctx, `
			INSERT INTO extension.theme_block_sessions (tenant_id, id, installation_id, plugin_id, block_id, template, resource_id, token_hash, scope, expires_at)
			VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6, $7, $8, $9, now() + make_interval(secs => $10::int))
			RETURNING expires_at`,
			tenantID, sessionID, instID, in.PluginID, in.BlockID, in.Template, in.ResourceID,
			domain.HashToken(token), domain.ThemeBlockSessionScope, domain.ThemeBlockSessionTTLSeconds).Scan(&expiresAt); err != nil {
			return err
		}
		out = &ThemeBlockSession{
			SessionID: sessionID, SessionToken: token, ExpiresIn: domain.ThemeBlockSessionTTLSeconds, ExpiresAt: expiresAt,
			Scope: domain.ThemeBlockSessionScope, PluginID: in.PluginID, BlockID: in.BlockID,
			Template: in.Template, ResourceID: in.ResourceID,
		}
		return s.audit(ctx, tenantID, audit.ActorSystem, "", "extension.theme_block_session.issued", instID, in.RequestID, in.IP, map[string]any{
			"plugin_id": in.PluginID, "block_id": in.BlockID, "template": in.Template, "resource_id": in.ResourceID,
			"session_id": sessionID, "scope": domain.ThemeBlockSessionScope, "expires_in": domain.ThemeBlockSessionTTLSeconds,
		})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
