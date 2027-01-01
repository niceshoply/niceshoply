package app

import (
	"context"
	"time"

	"niceshoply/api/internal/extension/domain"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
)

// WebhookSubscriptionSummary 扩展 Webhook 订阅摘要（不包含签名 secret）。
type WebhookSubscriptionSummary struct {
	ID        string
	PluginID  string
	Topics    []string
	URL       string
	Active    bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

// syncExtensionWebhooksTx 根据 installation 的 Manifest webhooks[] 同步扩展 Webhook 订阅（必须在调用方事务内执行，
// 且调用方已用 FOR UPDATE 锁定 installation 行，保证同一 installation 的启停/升级/回滚串行）。
// 该函数为 *Service（启用/禁用/卸载）与 *PackageService（升级/回滚）共用的包级事务逻辑。
//
// 规则：
//   - 每个声明的 topic 对应 platform.webhook_subscriptions 中一条 source='extension' 的订阅：
//     installation_id / plugin_id 绑定该安装，event_types = ARRAY[topic]，active = TRUE，
//     url = strings.TrimRight(runtime.entry, "/") + path；
//   - 每次启用（含重新启用，以及升级/回滚到 enabled 状态）都会生成新的随机 secret（轮换）并更新 url；
//   - 同一 topic 已有订阅行时复用该行（幂等），未在当前 Manifest 声明的历史订阅置 active = FALSE；
//   - 非 remote runtime 或未声明 webhooks 时停用该 installation 的全部扩展订阅并取消未完成投递。
func syncExtensionWebhooksTx(ctx context.Context, q db.Querier, tenantID string, inst *Installation) (int, error) {
	m, err := inst.ParsedManifest()
	if err != nil {
		return 0, err
	}
	if inst.RuntimeType != "remote" || len(m.Webhooks) == 0 {
		if _, _, err := deactivateExtensionWebhooksTx(ctx, q, tenantID, inst.ID); err != nil {
			return 0, err
		}
		return 0, nil
	}
	type declared struct {
		topic string
		url   string
	}
	decls := make([]declared, 0, len(m.Webhooks))
	seenTopic := map[string]bool{}
	for _, w := range m.Webhooks {
		if seenTopic[w.Topic] {
			continue
		}
		seenTopic[w.Topic] = true
		u, err := domain.JoinWebhookURL(m.Runtime.Entry, w.Path)
		if err != nil {
			return 0, apperr.Validation("webhooks", "invalid webhook declaration: "+err.Error())
		}
		decls = append(decls, declared{topic: w.Topic, url: u})
	}
	rows, err := q.Query(ctx, `
		SELECT id::text, event_types FROM platform.webhook_subscriptions
		WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND source = 'extension'
		ORDER BY created_at, id FOR UPDATE`, tenantID, inst.ID)
	if err != nil {
		return 0, err
	}
	existing := map[string][]string{}
	var existingIDs []string
	for rows.Next() {
		var id string
		var topics []string
		if err := rows.Scan(&id, &topics); err != nil {
			rows.Close()
			return 0, err
		}
		existingIDs = append(existingIDs, id)
		for _, t := range topics {
			existing[t] = append(existing[t], id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	used := map[string]bool{}
	for _, d := range decls {
		secret := domain.GenerateWebhookSecret()
		if idsFor := existing[d.topic]; len(idsFor) > 0 {
			id := idsFor[0]
			used[id] = true
			if _, err := q.Exec(ctx, `
				UPDATE platform.webhook_subscriptions
				SET url = $3, secret = $4, event_types = ARRAY[$5::text], active = TRUE, plugin_id = $6, source = 'extension', updated_at = now()
				WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, id, d.url, secret, d.topic, inst.PluginID); err != nil {
				return 0, err
			}
			for _, extra := range idsFor[1:] {
				used[extra] = true
				if _, err := q.Exec(ctx, `UPDATE platform.webhook_subscriptions SET active = FALSE, updated_at = now() WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, extra); err != nil {
					return 0, err
				}
			}
			continue
		}
		newID := ids.New()
		used[newID] = true
		if _, err := q.Exec(ctx, `
			INSERT INTO platform.webhook_subscriptions (tenant_id, id, url, secret, event_types, active, installation_id, plugin_id, source, created_at, updated_at)
			VALUES ($1::uuid, $2::uuid, $3, $4, ARRAY[$5::text], TRUE, $6::uuid, $7, 'extension', now(), now())`,
			tenantID, newID, d.url, secret, d.topic, inst.ID, inst.PluginID); err != nil {
			return 0, err
		}
	}
	for _, id := range existingIDs {
		if used[id] {
			continue
		}
		if _, err := q.Exec(ctx, `UPDATE platform.webhook_subscriptions SET active = FALSE, updated_at = now() WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, id); err != nil {
			return 0, err
		}
	}
	return len(decls), nil
}

// deactivateExtensionWebhooksTx 停用 installation 的全部扩展 Webhook 订阅（active = FALSE），
// 并把该 installation 订阅下尚未完成的投递（pending / retrying）标记为 dead（last_error = 'subscription_disabled'），
// 确保 Kill Switch / 卸载 / 升级降级 / 回滚到非 enabled 后不再产生新投递、也不在重新启用后补投停用期间的旧事件。
// 返回 (停用订阅数, 取消投递数)。
func deactivateExtensionWebhooksTx(ctx context.Context, q db.Querier, tenantID, installationID string) (int64, int64, error) {
	tag, err := q.Exec(ctx, `
		UPDATE platform.webhook_subscriptions SET active = FALSE, updated_at = now()
		WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND active = TRUE`, tenantID, installationID)
	if err != nil {
		return 0, 0, err
	}
	subs := tag.RowsAffected()
	dtag, err := q.Exec(ctx, `
		UPDATE platform.webhook_deliveries dl
		SET status = 'dead', last_error = 'subscription_disabled', next_attempt_at = NULL
		FROM platform.webhook_subscriptions s
		WHERE dl.tenant_id = s.tenant_id AND dl.subscription_id = s.id
		  AND s.tenant_id = $1::uuid AND s.installation_id = $2::uuid
		  AND dl.status IN ('pending', 'retrying')`, tenantID, installationID)
	if err != nil {
		return subs, 0, err
	}
	return subs, dtag.RowsAffected(), nil
}

// revokeSlotSessionsTx 撤销 installation 尚未撤销的全部 Admin Slot session（禁用 / 卸载 / 升级降级 / 回滚到非 enabled 时调用）。
func revokeSlotSessionsTx(ctx context.Context, q db.Querier, tenantID, installationID string) (int64, error) {
	tag, err := q.Exec(ctx, `
		UPDATE extension.slot_sessions SET revoked_at = now()
		WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND revoked_at IS NULL`, tenantID, installationID)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// revokeThemeBlockSessionsTx 撤销 installation 尚未撤销的全部 Theme App Extension 区块 session
// （禁用 / 卸载 / 升级降级 / 回滚到非 enabled 时调用，与 revokeSlotSessionsTx 相同调用点）。
func revokeThemeBlockSessionsTx(ctx context.Context, q db.Querier, tenantID, installationID string) (int64, error) {
	tag, err := q.Exec(ctx, `
		UPDATE extension.theme_block_sessions SET revoked_at = now()
		WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND revoked_at IS NULL`, tenantID, installationID)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// ListExtensionWebhooks 返回当前租户指定 installation 的 Webhook 订阅摘要（不查询、不返回 secret）。
func (s *Service) ListExtensionWebhooks(ctx context.Context, installationID string) ([]WebhookSubscriptionSummary, error) {
	tenantID := tenant.FromContext(ctx)
	q := s.D.Q(ctx)
	var exists int
	if err := q.QueryRow(ctx, `SELECT 1 FROM extension.installations WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, installationID).Scan(&exists); err != nil {
		if db.IsNoRows(err) {
			return nil, apperr.NotFound("extension installation not found")
		}
		return nil, err
	}
	rows, err := q.Query(ctx, `
		SELECT id::text, coalesce(plugin_id, ''), event_types, url, active, created_at, updated_at
		FROM platform.webhook_subscriptions
		WHERE tenant_id = $1::uuid AND installation_id = $2::uuid
		ORDER BY created_at, id`, tenantID, installationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]WebhookSubscriptionSummary, 0)
	for rows.Next() {
		var w WebhookSubscriptionSummary
		if err := rows.Scan(&w.ID, &w.PluginID, &w.Topics, &w.URL, &w.Active, &w.CreatedAt, &w.UpdatedAt); err != nil {
			return nil, err
		}
		if w.Topics == nil {
			w.Topics = []string{}
		}
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
