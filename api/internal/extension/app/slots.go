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

// SlotSessionInput POST /api/ext/v1/slot-session 输入（管理员 bearer JWT 调用）。
type SlotSessionInput struct {
	PluginID   string
	Slot       string
	ResourceID string
	ActorID    string
	RequestID  string
	IP         string
}

// AdminSlotSession 签发的 Admin Slot session（SessionToken 为明文，只在本次响应返回一次；数据库仅存 SHA-256 hash）。
type AdminSlotSession struct {
	SessionID    string
	SessionToken string
	ExpiresIn    int
	ExpiresAt    time.Time
	Scope        string
	PluginID     string
	Slot         string
	ResourceID   string
}

// ListAdminSlotsInput GET /api/admin/v1/admin-slots 输入。
type ListAdminSlotsInput struct {
	Slot       string
	ResourceID string
	ActorID    string
	RequestID  string
	IP         string
}

// AdminSlotItem 管理端 Slot 条目：iframe 入口 + 现场签发的短期 session token。
type AdminSlotItem struct {
	InstallationID string
	PluginID       string
	Slot           string
	ResourceID     string
	EntryURL       string
	SessionToken   string
	ExpiresIn      int
	ExpiresAt      time.Time
}

// IssueSlotSession 为指定插件/ slot / 资源签发一个短期 admin:slot session token（TTL 300s）。
// 校验顺序（均针对当前租户）：输入格式（400）→ installation 存在（404）→ 已启用（403 EXT_PLUGIN_DISABLED）
// → Manifest adminUi 声明该 slot（400）→ 已授予 admin:slot capability（403 AUTH_FORBIDDEN）。
func (s *Service) IssueSlotSession(ctx context.Context, in SlotSessionInput) (*AdminSlotSession, error) {
	if errs := domain.ValidateSlotSessionInput(in.PluginID, in.Slot, in.ResourceID); len(errs) > 0 {
		return nil, errValidation("slot session request invalid", errs)
	}
	tenantID := tenant.FromContext(ctx)
	var out *AdminSlotSession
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
			return apperr.Validation("slot", "slot is not declared in manifest adminUi")
		}
		var m domain.Manifest
		if err := json.Unmarshal(manifestRaw, &m); err != nil {
			return err
		}
		if _, ok := m.AdminSlotEntry(in.Slot); !ok {
			return apperr.Validation("slot", "slot is not declared in manifest adminUi")
		}
		if !domain.HasScope(m.Capabilities, domain.CapAdminSlot) || !domain.HasScope(granted, domain.CapAdminSlot) {
			return apperr.New(apperr.CodeForbidden, "admin:slot capability is not granted")
		}
		token := domain.GenerateSlotSessionToken()
		sessionID := ids.New()
		var expiresAt time.Time
		if err := q.QueryRow(ctx, `
			INSERT INTO extension.slot_sessions (tenant_id, id, installation_id, plugin_id, slot, resource_id, token_hash, scope, expires_at)
			VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6, $7, $8, now() + make_interval(secs => $9::int))
			RETURNING expires_at`,
			tenantID, sessionID, instID, in.PluginID, in.Slot, in.ResourceID, domain.HashToken(token), domain.SlotSessionScope, domain.SlotSessionTTLSeconds).Scan(&expiresAt); err != nil {
			return err
		}
		out = &AdminSlotSession{
			SessionID: sessionID, SessionToken: token, ExpiresIn: domain.SlotSessionTTLSeconds, ExpiresAt: expiresAt,
			Scope: domain.SlotSessionScope, PluginID: in.PluginID, Slot: in.Slot, ResourceID: in.ResourceID,
		}
		return s.audit(ctx, tenantID, audit.ActorAdmin, in.ActorID, "extension.slot_session.issued", instID, in.RequestID, in.IP, map[string]any{
			"plugin_id": in.PluginID, "slot": in.Slot, "resource_id": in.ResourceID,
			"session_id": sessionID, "scope": domain.SlotSessionScope, "expires_in": domain.SlotSessionTTLSeconds,
		})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListAdminSlots 返回当前租户所有 status=enabled、Manifest adminUi 声明了指定 slot 且已授予 admin:slot capability 的扩展条目，
// 并为每项现场签发一个短期 admin:slot session token（不共享后台 Cookie；由后台通过 postMessage 交给 iframe）。
func (s *Service) ListAdminSlots(ctx context.Context, in ListAdminSlotsInput) ([]AdminSlotItem, error) {
	if in.Slot == "" {
		return nil, apperr.Required("slot")
	}
	if !domain.ValidAdminSlot(in.Slot) {
		return nil, apperr.Validation("slot", "invalid slot: "+in.Slot)
	}
	if in.ResourceID == "" {
		return nil, apperr.Required("resource_id")
	}
	if err := domain.ValidateSlotResourceID(in.ResourceID); err != nil {
		return nil, apperr.Validation("resource_id", err.Error())
	}
	tenantID := tenant.FromContext(ctx)
	items := make([]AdminSlotItem, 0)
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		q := s.D.Q(ctx)
		rows, err := q.Query(ctx, `
			SELECT id::text, plugin_id, runtime_type, manifest, capabilities, granted_capabilities
			FROM extension.installations
			WHERE tenant_id = $1::uuid AND status = 'enabled'
			ORDER BY plugin_id, id`, tenantID)
		if err != nil {
			return err
		}
		type candidate struct{ instID, pluginID, entry string }
		var cands []candidate
		for rows.Next() {
			var instID, pluginID, runtimeType string
			var manifestRaw []byte
			var caps, granted []string
			if err := rows.Scan(&instID, &pluginID, &runtimeType, &manifestRaw, &caps, &granted); err != nil {
				rows.Close()
				return err
			}
			if runtimeType != "remote" {
				continue
			}
			var m domain.Manifest
			if err := json.Unmarshal(manifestRaw, &m); err != nil {
				continue
			}
			spec, ok := m.AdminSlotEntry(in.Slot)
			if !ok {
				continue
			}
			if !domain.HasScope(m.Capabilities, domain.CapAdminSlot) || !domain.HasScope(granted, domain.CapAdminSlot) {
				continue
			}
			cands = append(cands, candidate{instID: instID, pluginID: pluginID, entry: spec.Entry})
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, c := range cands {
			token := domain.GenerateSlotSessionToken()
			sessionID := ids.New()
			var expiresAt time.Time
			if err := q.QueryRow(ctx, `
				INSERT INTO extension.slot_sessions (tenant_id, id, installation_id, plugin_id, slot, resource_id, token_hash, scope, expires_at)
				VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6, $7, $8, now() + make_interval(secs => $9::int))
				RETURNING expires_at`,
				tenantID, sessionID, c.instID, c.pluginID, in.Slot, in.ResourceID, domain.HashToken(token), domain.SlotSessionScope, domain.SlotSessionTTLSeconds).Scan(&expiresAt); err != nil {
				return err
			}
			items = append(items, AdminSlotItem{
				InstallationID: c.instID, PluginID: c.pluginID, Slot: in.Slot, ResourceID: in.ResourceID,
				EntryURL: c.entry, SessionToken: token, ExpiresIn: domain.SlotSessionTTLSeconds, ExpiresAt: expiresAt,
			})
		}
		return s.audit(ctx, tenantID, audit.ActorAdmin, in.ActorID, "extension.admin_slots.listed", "", in.RequestID, in.IP, map[string]any{
			"slot": in.Slot, "resource_id": in.ResourceID, "count": len(items),
		})
	})
	if err != nil {
		return nil, err
	}
	return items, nil
}
