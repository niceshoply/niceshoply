// Package app 实现扩展宿主应用服务：Manifest 校验后的安装生命周期、OAuth 授权/令牌、
// KV/Records 数据 API、令牌解析与审计。
package app

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"niceshoply/api/internal/extension/domain"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/audit"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/objstore"
	"niceshoply/api/internal/platform/tenant"
)

const installationCols = `id::text, tenant_id::text, plugin_id, name, version, runtime_type, status,
	manifest, capabilities, granted_capabilities, data_disposition, source,
	coalesce(installed_by::text, ''), installed_at, updated_at, enabled_at, disabled_at, uninstalled_at`

// Installation 扩展安装记录（不含任何令牌/哈希）。
type Installation struct {
	ID                  string
	TenantID            string
	PluginID            string
	Name                string
	Version             string
	RuntimeType         string
	Status              string
	Manifest            json.RawMessage
	Capabilities        []string
	GrantedCapabilities []string
	DataDisposition     string
	Source              string
	InstalledBy         string
	InstalledAt         time.Time
	UpdatedAt           time.Time
	EnabledAt           *time.Time
	DisabledAt          *time.Time
	UninstalledAt       *time.Time
}

// ParsedManifest 解析已保存的 Manifest。
func (i *Installation) ParsedManifest() (*domain.Manifest, error) {
	var m domain.Manifest
	if err := json.Unmarshal(i.Manifest, &m); err != nil {
		return nil, fmt.Errorf("parse installation manifest: %w", err)
	}
	return &m, nil
}

// TokenContext 扩展 access token 解析后的上下文（tenant 只来自令牌绑定行）。
type TokenContext struct {
	TenantID       string
	InstallationID string
	PluginID       string
	Scopes         []string
}

type tokenCtxKey struct{}

// WithTokenContext 将扩展令牌上下文写入 context。
func WithTokenContext(ctx context.Context, tc TokenContext) context.Context {
	return context.WithValue(ctx, tokenCtxKey{}, tc)
}

// TokenContextFrom 读取扩展令牌上下文。
func TokenContextFrom(ctx context.Context) (TokenContext, bool) {
	tc, ok := ctx.Value(tokenCtxKey{}).(TokenContext)
	return tc, ok
}

// Service 扩展宿主应用服务。
type Service struct {
	D   *db.DB
	Log *slog.Logger
	Now func() time.Time
	// Objects 扩展对象存储（platform/objstore）；nil 时对象端点返回 503 EXT_OBJECTS_UNAVAILABLE。
	// 由组合根 server.New 以 objstore.New(cfg) 装配（S3 未配置时为 LocalStore 回退）。
	Objects objstore.Store
}

// New 创建扩展宿主服务。
func New(d *db.DB) *Service {
	return &Service{D: d, Log: slog.Default(), Now: time.Now}
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) logger() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

func errValidation(msg string, errs []domain.FieldError) error {
	if msg == "" {
		msg = "validation failed"
	}
	details := make([]apperr.Detail, 0, len(errs))
	for _, e := range errs {
		details = append(details, apperr.Detail{Field: e.Field, Reason: e.Reason})
	}
	return apperr.New(apperr.CodeValidationFailed, msg, details...)
}

func errQuota(msg string) error {
	return &apperr.Error{Code: domain.CodeQuotaExceeded, Message: msg, Status: http.StatusRequestEntityTooLarge}
}

func errPluginDisabled(msg string) error {
	if msg == "" {
		msg = "extension is disabled"
	}
	return &apperr.Error{Code: domain.CodePluginDisabled, Message: msg, Status: http.StatusForbidden}
}

func errCollectionUnknown(collection string) error {
	return &apperr.Error{
		Code:    domain.CodeCollectionUnknown,
		Message: "collection not declared in manifest: " + collection,
		Status:  http.StatusBadRequest,
	}
}

func errInvalidGrant(msg string) error {
	return apperr.New(apperr.CodeUnauthenticated, msg)
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func nullableUUID(s string) any {
	s = strings.TrimSpace(s)
	if s == "" || !ids.Valid(s) {
		return nil
	}
	return strings.ToLower(s)
}

func uniqueStrings(in []string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, s := range in {
		if seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func (s *Service) audit(ctx context.Context, tenantID, actorType, actorID, action, resourceID, requestID, ip string, after any) error {
	return audit.Write(ctx, s.D, audit.Entry{
		TenantID:     tenantID,
		ActorType:    actorType,
		ActorID:      actorID,
		Action:       action,
		ResourceType: "extension",
		ResourceID:   resourceID,
		After:        after,
		RequestID:    requestID,
		IP:           ip,
	})
}

func scanInstallation(row pgx.Row) (*Installation, error) {
	var inst Installation
	var manifest []byte
	if err := row.Scan(
		&inst.ID, &inst.TenantID, &inst.PluginID, &inst.Name, &inst.Version, &inst.RuntimeType, &inst.Status,
		&manifest, &inst.Capabilities, &inst.GrantedCapabilities, &inst.DataDisposition, &inst.Source,
		&inst.InstalledBy, &inst.InstalledAt, &inst.UpdatedAt, &inst.EnabledAt, &inst.DisabledAt, &inst.UninstalledAt,
	); err != nil {
		return nil, err
	}
	inst.Manifest = json.RawMessage(append([]byte(nil), manifest...))
	if inst.Capabilities == nil {
		inst.Capabilities = []string{}
	}
	if inst.GrantedCapabilities == nil {
		inst.GrantedCapabilities = []string{}
	}
	return &inst, nil
}

// InstallInput 安装输入。
type InstallInput struct {
	ManifestRaw         []byte
	Source              string
	GrantedCapabilities []string // nil 表示授予 Manifest 全部 capabilities
	ActorID             string
	RequestID           string
	IP                  string
}

// Install 校验 Manifest 并创建 installation（初始状态 installed）；同 plugin_id 未卸载时 409。
func (s *Service) Install(ctx context.Context, in InstallInput) (*Installation, error) {
	tenantID := tenant.FromContext(ctx)
	m, verrs := domain.ValidateManifest(in.ManifestRaw)
	if len(verrs) > 0 {
		return nil, errValidation("manifest validation failed", verrs)
	}
	caps := uniqueStrings(m.Capabilities)
	granted := append([]string(nil), caps...)
	if in.GrantedCapabilities != nil {
		granted = uniqueStrings(in.GrantedCapabilities)
		if len(granted) == 0 {
			return nil, apperr.Validation("granted_capabilities", "must not be empty")
		}
		if missing, ok := domain.ScopesSubset(granted, caps); !ok {
			return nil, apperr.Validation("granted_capabilities", "not declared in manifest capabilities: "+missing)
		}
	}
	source := strings.TrimSpace(in.Source)
	if source == "" {
		source = "local"
	}
	if len(source) > 200 {
		return nil, apperr.Validation("source", "must be at most 200 characters")
	}
	manifestRaw := string(in.ManifestRaw)
	disposition := m.EffectiveDisposition()
	var out *Installation
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		q := s.D.Q(ctx)
		var existingID, existingStatus string
		err := q.QueryRow(ctx, `SELECT id::text, status FROM extension.installations WHERE tenant_id = $1::uuid AND plugin_id = $2 FOR UPDATE`, tenantID, m.ID).Scan(&existingID, &existingStatus)
		switch {
		case err == nil:
			if existingStatus != domain.StatusUninstalled {
				return apperr.New(apperr.CodeConflictDuplicate, "extension already installed: "+m.ID)
			}
			// 重新安装：复用同一行，清空旧扩展数据与授权码（避免残留数据被新安装读取）。
			if _, err := q.Exec(ctx, `DELETE FROM extension.kv_entries WHERE tenant_id = $1::uuid AND installation_id = $2::uuid`, tenantID, existingID); err != nil {
				return err
			}
			if _, err := q.Exec(ctx, `DELETE FROM extension.records WHERE tenant_id = $1::uuid AND installation_id = $2::uuid`, tenantID, existingID); err != nil {
				return err
			}
			if _, err := q.Exec(ctx, `DELETE FROM extension.oauth_codes WHERE tenant_id = $1::uuid AND installation_id = $2::uuid`, tenantID, existingID); err != nil {
				return err
			}
			if _, err := q.Exec(ctx, `DELETE FROM extension.slot_sessions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid`, tenantID, existingID); err != nil {
				return err
			}
			if _, err := q.Exec(ctx, `DELETE FROM extension.theme_block_sessions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid`, tenantID, existingID); err != nil {
				return err
			}
			row := q.QueryRow(ctx, `
				UPDATE extension.installations SET
					name = $3, version = $4, runtime_type = $5, status = 'installed', manifest = $6::jsonb,
					capabilities = $7::jsonb, granted_capabilities = $8::jsonb, data_disposition = $9, source = $10,
					installed_by = $11::uuid, installed_at = now(), updated_at = now(),
					enabled_at = NULL, disabled_at = NULL, uninstalled_at = NULL
				WHERE tenant_id = $1::uuid AND id = $2::uuid
				RETURNING `+installationCols,
				tenantID, existingID, m.Name, m.Version, m.Runtime.Type, manifestRaw,
				mustJSON(caps), mustJSON(granted), disposition, source, nullableUUID(in.ActorID))
			inst, err := scanInstallation(row)
			if err != nil {
				return err
			}
			out = inst
			return s.audit(ctx, tenantID, audit.ActorAdmin, in.ActorID, "extension.installed", inst.ID, in.RequestID, in.IP, map[string]any{
				"plugin_id": m.ID, "version": m.Version, "runtime_type": m.Runtime.Type,
				"capabilities": caps, "granted_capabilities": granted, "source": source, "reinstalled": true,
			})
		case db.IsNoRows(err):
			row := q.QueryRow(ctx, `
				INSERT INTO extension.installations (tenant_id, id, plugin_id, name, version, runtime_type, status,
					manifest, capabilities, granted_capabilities, data_disposition, source, installed_by)
				VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, 'installed', $7::jsonb, $8::jsonb, $9::jsonb, $10, $11, $12::uuid)
				RETURNING `+installationCols,
				tenantID, ids.New(), m.ID, m.Name, m.Version, m.Runtime.Type, manifestRaw,
				mustJSON(caps), mustJSON(granted), disposition, source, nullableUUID(in.ActorID))
			inst, err := scanInstallation(row)
			if err != nil {
				return db.MapUniqueErr(err, "extension already installed: "+m.ID)
			}
			out = inst
			return s.audit(ctx, tenantID, audit.ActorAdmin, in.ActorID, "extension.installed", inst.ID, in.RequestID, in.IP, map[string]any{
				"plugin_id": m.ID, "version": m.Version, "runtime_type": m.Runtime.Type,
				"capabilities": caps, "granted_capabilities": granted, "source": source,
			})
		default:
			return err
		}
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// List 返回当前租户的扩展安装列表（installed_at DESC, id DESC 游标分页）。
func (s *Service) List(ctx context.Context, status string, limit int, cursor string) ([]*Installation, *string, error) {
	tenantID := tenant.FromContext(ctx)
	if status != "" && !domain.ValidStatus(status) {
		return nil, nil, apperr.Validation("status", "invalid status")
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	args := []any{tenantID}
	where := "tenant_id = $1::uuid"
	if status != "" {
		args = append(args, status)
		where += fmt.Sprintf(" AND status = $%d", len(args))
	}
	if cursor != "" {
		t, id, err := decodeTimeCursor(cursor)
		if err != nil {
			return nil, nil, apperr.InvalidFormat("cursor", "invalid cursor")
		}
		args = append(args, t, id)
		where += fmt.Sprintf(" AND (installed_at, id) < ($%d::timestamptz, $%d::uuid)", len(args)-1, len(args))
	}
	args = append(args, limit+1)
	rows, err := s.D.Q(ctx).Query(ctx, fmt.Sprintf(`SELECT %s FROM extension.installations WHERE %s ORDER BY installed_at DESC, id DESC LIMIT $%d`, installationCols, where, len(args)), args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	list := make([]*Installation, 0, limit)
	for rows.Next() {
		inst, err := scanInstallation(rows)
		if err != nil {
			return nil, nil, err
		}
		list = append(list, inst)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	var next *string
	if len(list) > limit {
		list = list[:limit]
		nc := encodeTimeCursor(list[limit-1].InstalledAt, list[limit-1].ID)
		next = &nc
	}
	return list, next, nil
}

// Get 返回当前租户内指定 installation；跨租户/不存在返回 404。
func (s *Service) Get(ctx context.Context, id string) (*Installation, error) {
	tenantID := tenant.FromContext(ctx)
	row := s.D.Q(ctx).QueryRow(ctx, `SELECT `+installationCols+` FROM extension.installations WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, id)
	inst, err := scanInstallation(row)
	if err != nil {
		if db.IsNoRows(err) {
			return nil, apperr.NotFound("extension installation not found")
		}
		return nil, err
	}
	return inst, nil
}

// Enable 启用扩展（installed|disabled → enabled）。
func (s *Service) Enable(ctx context.Context, id, actorID, requestID, ip string) (*Installation, error) {
	tenantID := tenant.FromContext(ctx)
	var out *Installation
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		q := s.D.Q(ctx)
		var cur string
		if err := q.QueryRow(ctx, `SELECT status FROM extension.installations WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, id).Scan(&cur); err != nil {
			if db.IsNoRows(err) {
				return apperr.NotFound("extension installation not found")
			}
			return err
		}
		if !domain.CanTransition(cur, domain.StatusEnabled) {
			return apperr.New(apperr.CodeConflictState, fmt.Sprintf("cannot enable extension in status %s", cur))
		}
		row := q.QueryRow(ctx, `UPDATE extension.installations SET status = 'enabled', enabled_at = now(), disabled_at = NULL, updated_at = now() WHERE tenant_id = $1::uuid AND id = $2::uuid RETURNING `+installationCols, tenantID, id)
		inst, err := scanInstallation(row)
		if err != nil {
			return err
		}
		// 同一事务内同步扩展 Webhook 订阅（remote：按 manifest.webhooks[] 创建/激活订阅并轮换 secret）。
		webhooksSynced, err := syncExtensionWebhooksTx(ctx, q, tenantID, inst)
		if err != nil {
			return err
		}
		out = inst
		return s.audit(ctx, tenantID, audit.ActorAdmin, actorID, "extension.enabled", id, requestID, ip, map[string]any{
			"plugin_id": inst.PluginID, "from_status": cur, "to_status": inst.Status, "webhook_subscriptions": webhooksSynced,
		})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Disable 禁用扩展（Kill Switch：enabled → disabled），立即撤销该 installation 的全部令牌。
func (s *Service) Disable(ctx context.Context, id, actorID, requestID, ip string) (*Installation, error) {
	tenantID := tenant.FromContext(ctx)
	var out *Installation
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		q := s.D.Q(ctx)
		var cur string
		if err := q.QueryRow(ctx, `SELECT status FROM extension.installations WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, id).Scan(&cur); err != nil {
			if db.IsNoRows(err) {
				return apperr.NotFound("extension installation not found")
			}
			return err
		}
		if !domain.CanTransition(cur, domain.StatusDisabled) {
			return apperr.New(apperr.CodeConflictState, fmt.Sprintf("cannot disable extension in status %s", cur))
		}
		tag, err := q.Exec(ctx, `UPDATE extension.tokens SET revoked_at = now() WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND revoked_at IS NULL`, tenantID, id)
		if err != nil {
			return err
		}
		row := q.QueryRow(ctx, `UPDATE extension.installations SET status = 'disabled', disabled_at = now(), updated_at = now() WHERE tenant_id = $1::uuid AND id = $2::uuid RETURNING `+installationCols, tenantID, id)
		inst, err := scanInstallation(row)
		if err != nil {
			return err
		}
		// Kill Switch：同一事务内停用扩展 Webhook 订阅、取消未完成投递并撤销 Admin Slot session 与 Theme Block session。
		deactivatedWebhooks, cancelledDeliveries, err := deactivateExtensionWebhooksTx(ctx, q, tenantID, id)
		if err != nil {
			return err
		}
		revokedSlotSessions, err := revokeSlotSessionsTx(ctx, q, tenantID, id)
		if err != nil {
			return err
		}
		revokedThemeBlockSessions, err := revokeThemeBlockSessionsTx(ctx, q, tenantID, id)
		if err != nil {
			return err
		}
		out = inst
		return s.audit(ctx, tenantID, audit.ActorAdmin, actorID, "extension.disabled", id, requestID, ip, map[string]any{
			"plugin_id": inst.PluginID, "from_status": cur, "to_status": inst.Status, "revoked_tokens": tag.RowsAffected(),
			"deactivated_webhooks": deactivatedWebhooks, "cancelled_deliveries": cancelledDeliveries, "revoked_slot_sessions": revokedSlotSessions,
			"revoked_theme_block_sessions": revokedThemeBlockSessions,
		})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Uninstall 卸载扩展（→ uninstalled）：撤销全部令牌、删除授权码，按 data.disposition 删除或保留 KV/Records。
func (s *Service) Uninstall(ctx context.Context, id, actorID, requestID, ip string) (*Installation, error) {
	tenantID := tenant.FromContext(ctx)
	var out *Installation
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		q := s.D.Q(ctx)
		var cur, disposition string
		if err := q.QueryRow(ctx, `SELECT status, data_disposition FROM extension.installations WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, id).Scan(&cur, &disposition); err != nil {
			if db.IsNoRows(err) {
				return apperr.NotFound("extension installation not found")
			}
			return err
		}
		if !domain.CanTransition(cur, domain.StatusUninstalled) {
			return apperr.New(apperr.CodeConflictState, fmt.Sprintf("cannot uninstall extension in status %s", cur))
		}
		if _, err := q.Exec(ctx, `UPDATE extension.tokens SET revoked_at = now() WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND revoked_at IS NULL`, tenantID, id); err != nil {
			return err
		}
		if _, err := q.Exec(ctx, `DELETE FROM extension.oauth_codes WHERE tenant_id = $1::uuid AND installation_id = $2::uuid`, tenantID, id); err != nil {
			return err
		}
		dataDeleted := false
		if disposition == "delete" {
			if _, err := q.Exec(ctx, `DELETE FROM extension.kv_entries WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND plugin_id = (SELECT plugin_id FROM extension.installations WHERE tenant_id = $1::uuid AND id = $2::uuid)`, tenantID, id); err != nil {
				return err
			}
			if _, err := q.Exec(ctx, `DELETE FROM extension.records WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND plugin_id = (SELECT plugin_id FROM extension.installations WHERE tenant_id = $1::uuid AND id = $2::uuid)`, tenantID, id); err != nil {
				return err
			}
			dataDeleted = true
		}
		row := q.QueryRow(ctx, `UPDATE extension.installations SET status = 'uninstalled', uninstalled_at = now(), updated_at = now() WHERE tenant_id = $1::uuid AND id = $2::uuid RETURNING `+installationCols, tenantID, id)
		inst, err := scanInstallation(row)
		if err != nil {
			return err
		}
		// 卸载：停用扩展 Webhook 订阅（不删除历史投递记录）并撤销 Admin Slot session 与 Theme Block session。
		deactivatedWebhooks, cancelledDeliveries, err := deactivateExtensionWebhooksTx(ctx, q, tenantID, id)
		if err != nil {
			return err
		}
		revokedSlotSessions, err := revokeSlotSessionsTx(ctx, q, tenantID, id)
		if err != nil {
			return err
		}
		revokedThemeBlockSessions, err := revokeThemeBlockSessionsTx(ctx, q, tenantID, id)
		if err != nil {
			return err
		}
		out = inst
		return s.audit(ctx, tenantID, audit.ActorAdmin, actorID, "extension.uninstalled", id, requestID, ip, map[string]any{
			"plugin_id": inst.PluginID, "from_status": cur, "to_status": inst.Status,
			"data_disposition": disposition, "data_deleted": dataDeleted,
			"deactivated_webhooks": deactivatedWebhooks, "cancelled_deliveries": cancelledDeliveries, "revoked_slot_sessions": revokedSlotSessions,
			"revoked_theme_block_sessions": revokedThemeBlockSessions,
		})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
