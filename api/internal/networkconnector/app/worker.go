package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"niceshoply/api/internal/networkconnector/domain"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
)

// ProcessResult 汇总一轮 worker 的处理计数（用于日志与测试断言）。
type ProcessResult struct {
	EventsQueued        int
	FeedBatchesCreated  int
	EventBatchesCreated int
	BatchesSent         int
	BatchesFailed       int
	ConfigPulled        bool
	HeartbeatSent       bool
}

// ProcessOnce 执行一轮同步：Outbox→事件队列 → 生成全量 Feed 批次 → 打包事件批次 → 发送到期批次（退避重试）→ 拉取配置 → 心跳。
// 同一时刻仅允许一个 worker 处理（进程内互斥锁；处理首个 active 连接）。
// Network 不可达/5xx/429 等可重试错误只更新本模块批次的退避与 last_error，不返回错误、不影响交易路径；仅数据库错误返回 error。
func (s *Service) ProcessOnce(ctx context.Context) (ProcessResult, error) {
	var res ProcessResult
	if !s.Enabled || s.D == nil {
		return res, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	tenantID := tenant.FromContext(ctx)
	conn, err := s.loadActiveConnection(ctx, tenantID, false)
	if err != nil {
		return res, err
	}
	if conn == nil || conn.Status != domain.StatusActive || len(conn.SecretEncrypted) == 0 {
		return res, nil
	}
	secretRaw, err := DecryptSecret(s.SecretKey, conn.SecretEncrypted)
	if err != nil {
		// 主密钥缺失/不匹配：记录错误并停止处理，不崩溃、不输出密文/密钥。
		if uerr := s.recordConnError(ctx, tenantID, conn.ID, "failed to decrypt node secret (check NETWORK_CONNECTOR_SECRET_KEY)"); uerr != nil {
			return res, uerr
		}
		return res, nil
	}
	secret := string(secretRaw)

	// 1) Outbox → event_queue
	queued, err := s.consumeOutbox(ctx, tenantID, conn.ID)
	if err != nil {
		return res, err
	}
	res.EventsQueued = queued

	// 2) 全量 Feed 批次生成（代际推进）
	created, err := s.generateFeedBatches(ctx, tenantID, conn.ID)
	if err != nil {
		return res, err
	}
	res.FeedBatchesCreated = created

	// 3) 事件批次打包
	eventBatches, err := s.createEventBatches(ctx, tenantID, conn.ID)
	if err != nil {
		return res, err
	}
	res.EventBatchesCreated = eventBatches

	// 4) 发送到期批次（含历史 failed 重试）
	sent, failed, err := s.sendDueBatches(ctx, tenantID, conn, secret)
	if err != nil {
		return res, err
	}
	res.BatchesSent = sent
	res.BatchesFailed = failed

	current, err := s.loadConnectionByID(ctx, tenantID, conn.ID)
	if err != nil {
		return res, err
	}
	if current == nil || current.Status != domain.StatusActive {
		return res, nil
	}

	// 5) 配置拉取（首次连接或 config_version 为空时拉取一次）
	if current.ConfigVersion == "" {
		pulled, err := s.pullConfig(ctx, tenantID, current, secret)
		if err != nil {
			return res, err
		}
		res.ConfigPulled = pulled
		current, err = s.loadConnectionByID(ctx, tenantID, conn.ID)
		if err != nil {
			return res, err
		}
		if current == nil || current.Status != domain.StatusActive {
			return res, nil
		}
	}

	// 6) 心跳（按 heartbeat_interval_seconds 节流；失败仅记录 last_error 不致命）
	interval := time.Duration(current.HeartbeatIntervalSeconds) * time.Second
	if interval <= 0 {
		interval = s.HeartbeatInterval
	}
	if current.LastHeartbeatAt == nil || s.now().Sub(*current.LastHeartbeatAt) >= interval {
		ok, err := s.sendHeartbeat(ctx, tenantID, current, secret)
		if err != nil {
			s.logger().Warn("network_connector_heartbeat_failed", "connector_id", conn.ID, "error", err.Error())
		}
		res.HeartbeatSent = ok
	}
	return res, nil
}

// Run 按固定间隔循环执行 ProcessOnce，直到 ctx 结束（供 worker 进程优雅退出）。
func (s *Service) Run(ctx context.Context, interval time.Duration) error {
	if interval <= 0 {
		interval = 2 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if _, err := s.ProcessOnce(ctx); err != nil && ctx.Err() == nil {
			s.logger().Error("network_connector_worker_failed", "error", err.Error())
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (s *Service) loadConnectionByID(ctx context.Context, tenantID, connID string) (*connectionRow, error) {
	c, err := scanConnection(s.D.Q(ctx).QueryRow(ctx, `SELECT `+connectionCols+`
		FROM networkconnector.connections
		WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, connID))
	if err != nil {
		if db.IsNoRows(err) {
			return nil, nil
		}
		return nil, err
	}
	return c, nil
}

// generateFeedBatches 若 full_sync_generation > full_sync_generated_generation，则在事务内锁定连接行，
// 按批大小 ≤500 从 catalog 只读投影分页读取已上架商品，生成并持久化 FeedBatch（payload_json 保存原始发送字节以便重试一致）。
// 即使无商品也生成一个 items=[] 的批次，用于向 Network 宣告该代次完成。
func (s *Service) generateFeedBatches(ctx context.Context, tenantID, connID string) (int, error) {
	var created int
	err := s.D.InTx(ctx, func(txctx context.Context) error {
		var generation, generated int64
		var syncID *string
		var maxBatch int
		err := s.D.Q(txctx).QueryRow(txctx, `
			SELECT full_sync_generation, full_sync_generated_generation, full_sync_id::text, max_batch_items
			FROM networkconnector.connections
			WHERE tenant_id = $1::uuid AND id = $2::uuid AND status = 'active'
			FOR UPDATE`, tenantID, connID).Scan(&generation, &generated, &syncID, &maxBatch)
		if err != nil {
			if db.IsNoRows(err) {
				return nil
			}
			return err
		}
		if generation <= generated || syncID == nil || *syncID == "" {
			return nil
		}
		if s.Catalog == nil {
			return nil
		}
		batchSize := s.batchSize()
		if maxBatch > 0 && maxBatch < batchSize {
			batchSize = maxBatch
		}
		batchSize = clampBatchLimit(batchSize, domain.DefaultMaxBatch, domain.DefaultMaxBatch)

		var items []domain.FeedItem
		cursor := ""
		for {
			page, next, err := s.Catalog.ListNetworkFeedProducts(txctx, tenantID, cursor, batchSize)
			if err != nil {
				return err
			}
			for _, p := range page {
				items = append(items, domain.BuildFeedItem(snapshotFromCatalog(p), s.StorefrontPublicURL))
			}
			if next == "" || next == cursor {
				break
			}
			cursor = next
		}
		chunks := packFeedItems(items, batchSize)
		if len(chunks) == 0 {
			chunks = [][]domain.FeedItem{{}}
		}
		now := s.now()
		for _, chunk := range chunks {
			if chunk == nil {
				chunk = []domain.FeedItem{}
			}
			batchID := ids.New()
			fb := domain.FeedBatch{BatchID: batchID, FullSyncID: *syncID, Generation: generation, Items: chunk}
			raw, err := json.Marshal(fb)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(raw)
			if _, err := s.D.Q(txctx).Exec(txctx, `
				INSERT INTO networkconnector.sync_batches
					(tenant_id, id, connection_id, kind, batch_id, full_sync_id, generation,
					 payload_sha256, payload_json, item_count, status, attempts, next_attempt_at, created_at, updated_at)
				VALUES ($1::uuid, $2::uuid, $3::uuid, 'feed', $4::uuid, $5::uuid, $6, $7, $8, $9, 'pending', 0, $10, $10, $10)`,
				tenantID, ids.New(), connID, batchID, *syncID, generation, hex.EncodeToString(sum[:]), raw, len(chunk), now); err != nil {
				return err
			}
			created++
		}
		_, err = s.D.Q(txctx).Exec(txctx, `
			UPDATE networkconnector.connections
			SET full_sync_generated_generation = $3, updated_at = $4
			WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, connID, generation, now)
		return err
	})
	if err != nil {
		return 0, err
	}
	return created, nil
}

// createEventBatches 将 event_queue 中 pending 事件按 max_event_items 打包为 EventBatch 并持久化；
// 单轮最多创建 20 个事件批次（防止单轮无限循环），剩余事件下一轮继续处理。
func (s *Service) createEventBatches(ctx context.Context, tenantID, connID string) (int, error) {
	created := 0
	for i := 0; i < 20; i++ {
		n, err := s.createOneEventBatch(ctx, tenantID, connID)
		if err != nil {
			return created, err
		}
		if n == 0 {
			break
		}
		created++
	}
	return created, nil
}

func (s *Service) createOneEventBatch(ctx context.Context, tenantID, connID string) (int, error) {
	var created int
	err := s.D.InTx(ctx, func(txctx context.Context) error {
		var status string
		var maxEvent int
		err := s.D.Q(txctx).QueryRow(txctx, `
			SELECT status, max_event_items FROM networkconnector.connections
			WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, connID).Scan(&status, &maxEvent)
		if err != nil {
			if db.IsNoRows(err) {
				return nil
			}
			return err
		}
		if status != domain.StatusActive {
			return nil
		}
		limit := s.eventMaxItems()
		if maxEvent > 0 && maxEvent < limit {
			limit = maxEvent
		}
		limit = clampBatchLimit(limit, domain.DefaultMaxEvent, domain.DefaultMaxEvent)
		rows, err := s.D.Q(txctx).Query(txctx, `
			SELECT id::text, event_id::text, type, payload_json, occurred_at
			FROM networkconnector.event_queue
			WHERE tenant_id = $1::uuid AND status = 'pending'
			ORDER BY occurred_at, id
			LIMIT $2`, tenantID, limit)
		if err != nil {
			return err
		}
		type pendingEvent struct {
			id         string
			eventID    string
			typ        string
			payload    []byte
			occurredAt time.Time
		}
		var pending []pendingEvent
		for rows.Next() {
			var e pendingEvent
			if err := rows.Scan(&e.id, &e.eventID, &e.typ, &e.payload, &e.occurredAt); err != nil {
				rows.Close()
				return err
			}
			pending = append(pending, e)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(pending) == 0 {
			return nil
		}
		items := make([]domain.EventItem, 0, len(pending))
		idsList := make([]string, 0, len(pending))
		for _, e := range pending {
			payload := append([]byte(nil), e.payload...)
			items = append(items, domain.EventItem{
				EventID:    e.eventID,
				Type:       e.typ,
				OccurredAt: domain.FormatTime(e.occurredAt),
				Payload:    json.RawMessage(payload),
			})
			idsList = append(idsList, e.id)
		}
		batchID := ids.New()
		eb := domain.EventBatch{BatchID: batchID, Events: items}
		raw, err := json.Marshal(eb)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		now := s.now()
		if _, err := s.D.Q(txctx).Exec(txctx, `
			INSERT INTO networkconnector.sync_batches
				(tenant_id, id, connection_id, kind, batch_id,
				 payload_sha256, payload_json, item_count, status, attempts, next_attempt_at, created_at, updated_at)
			VALUES ($1::uuid, $2::uuid, $3::uuid, 'events', $4::uuid, $5, $6, $7, 'pending', 0, $8, $8, $8)`,
			tenantID, ids.New(), connID, batchID, hex.EncodeToString(sum[:]), raw, len(items), now); err != nil {
			return err
		}
		if _, err := s.D.Q(txctx).Exec(txctx, `
			UPDATE networkconnector.event_queue
			SET status = 'batched', batch_id = $3::uuid, updated_at = $4
			WHERE tenant_id = $1::uuid AND id = ANY(string_to_array($2, ',')::uuid[]) AND status = 'pending'`,
			tenantID, joinIDs(idsList), batchID, now); err != nil {
			return err
		}
		created = len(items)
		return nil
	})
	if err != nil {
		return 0, err
	}
	return created, nil
}

func joinIDs(list []string) string {
	out := ""
	for i, id := range list {
		if i > 0 {
			out += ","
		}
		out += id
	}
	return out
}

type dueBatch struct {
	ID       string
	Kind     string
	BatchID  string
	Payload  []byte
	Attempts int
}

// sendDueBatches 发送到期（pending 或 failed 且 next_attempt_at <= now）的批次；每轮最多 100 批。
func (s *Service) sendDueBatches(ctx context.Context, tenantID string, conn *connectionRow, secret string) (sent, failed int, err error) {
	now := s.now()
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT id::text, kind, batch_id::text, payload_json, attempts
		FROM networkconnector.sync_batches
		WHERE tenant_id = $1::uuid AND connection_id = $2::uuid
		  AND status IN ('pending', 'failed')
		  AND (next_attempt_at IS NULL OR next_attempt_at <= $3)
		ORDER BY created_at, id
		LIMIT 100`, tenantID, conn.ID, now)
	if err != nil {
		return 0, 0, err
	}
	var batches []dueBatch
	for rows.Next() {
		var b dueBatch
		if err := rows.Scan(&b.ID, &b.Kind, &b.BatchID, &b.Payload, &b.Attempts); err != nil {
			rows.Close()
			return 0, 0, err
		}
		batches = append(batches, b)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}
	for _, b := range batches {
		outcome, stop, err := s.sendBatch(ctx, tenantID, conn, secret, b)
		if err != nil {
			return sent, failed, err
		}
		if outcome == "sent" {
			sent++
		} else {
			failed++
		}
		if stop {
			break
		}
	}
	return sent, failed, nil
}

// sendBatch 发送单个批次并处理确认/重试/永久失败/节点撤销。
func (s *Service) sendBatch(ctx context.Context, tenantID string, conn *connectionRow, secret string, b dueBatch) (outcome string, stop bool, err error) {
	path := "/connector/v1/feed-batches"
	if b.Kind == domain.KindEvents {
		path = "/connector/v1/events"
	}
	status, body, reqErr := s.signedPost(ctx, conn, secret, path, b.Payload)
	if reqErr != nil {
		outcome, err := s.failBatch(ctx, tenantID, conn.ID, b, "network error: "+truncateText(reqErr.Error(), 200))
		return outcome, outcome == "dead", err
	}
	if status >= 200 && status < 300 {
		var ack domain.BatchAck
		if err := json.Unmarshal(body, &ack); err != nil {
			outcome, err := s.failBatch(ctx, tenantID, conn.ID, b, "malformed batch ack")
			return outcome, outcome == "dead", err
		}
		if ack.BatchID != "" && ack.BatchID != b.BatchID {
			outcome, err := s.failBatch(ctx, tenantID, conn.ID, b, "batch ack id mismatch")
			return outcome, outcome == "dead", err
		}
		if err := s.markBatchSent(ctx, tenantID, conn.ID, b); err != nil {
			return "", true, err
		}
		return "sent", false, nil
	}
	re := parseRemoteError(status, body)
	msg := truncateText(re.Error(), 300)
	if status == 401 && re.Code == "NODE_REVOKED" {
		if err := s.markRevoked(ctx, tenantID, conn.ID, msg); err != nil {
			return "", true, err
		}
		return "revoked", true, nil
	}
	if status == 429 || status == 408 || status >= 500 {
		outcome, err := s.failBatch(ctx, tenantID, conn.ID, b, msg)
		return outcome, outcome == "dead", err
	}
	// 400/401（非 NODE_REVOKED）/409 等其他 4xx：永久错误，批次置 dead，连接状态置 error。
	if err := s.markBatchDead(ctx, tenantID, conn.ID, b, msg); err != nil {
		return "", true, err
	}
	return "dead", true, nil
}

func (s *Service) markBatchSent(ctx context.Context, tenantID, connID string, b dueBatch) error {
	now := s.now()
	return s.D.InTx(ctx, func(txctx context.Context) error {
		if _, err := s.D.Q(txctx).Exec(txctx, `
			UPDATE networkconnector.sync_batches
			SET status = 'sent', attempts = attempts + 1, last_error = NULL, next_attempt_at = NULL, sent_at = $3, updated_at = $3
			WHERE tenant_id = $1::uuid AND id = $2::uuid AND status IN ('pending', 'failed')`,
			tenantID, b.ID, now); err != nil {
			return err
		}
		if b.Kind == domain.KindFeed {
			_, err := s.D.Q(txctx).Exec(txctx, `
				UPDATE networkconnector.connections
				SET last_sync_at = $3, last_error = NULL, updated_at = $3
				WHERE tenant_id = $1::uuid AND id = $2::uuid AND status = 'active'`,
				tenantID, connID, now)
			return err
		}
		_, err := s.D.Q(txctx).Exec(txctx, `
			UPDATE networkconnector.event_queue
			SET status = 'sent', last_error = NULL, updated_at = $3
			WHERE tenant_id = $1::uuid AND batch_id = $2::uuid AND status = 'batched'`,
			tenantID, b.BatchID, now)
		return err
	})
}

// failBatch 处理可重试失败：attempts+1；达到上限置 dead 并把连接置 error；否则置 failed 并按指数退避设置 next_attempt_at。
func (s *Service) failBatch(ctx context.Context, tenantID, connID string, b dueBatch, msg string) (string, error) {
	now := s.now()
	attempts := b.Attempts + 1
	msg = truncateText(msg, 300)
	if attempts >= s.maxAttempts() {
		if err := s.markBatchDead(ctx, tenantID, connID, b, msg); err != nil {
			return "", err
		}
		return "dead", nil
	}
	next := now.Add(domain.Backoff(attempts, s.backoffBase(), s.backoffMax()))
	err := s.D.InTx(ctx, func(txctx context.Context) error {
		if _, err := s.D.Q(txctx).Exec(txctx, `
			UPDATE networkconnector.sync_batches
			SET status = 'failed', attempts = $3, last_error = $4, next_attempt_at = $5, updated_at = $6
			WHERE tenant_id = $1::uuid AND id = $2::uuid AND status IN ('pending', 'failed')`,
			tenantID, b.ID, attempts, msg, next, now); err != nil {
			return err
		}
		_, err := s.D.Q(txctx).Exec(txctx, `
			UPDATE networkconnector.connections
			SET last_error = $3, updated_at = $4
			WHERE tenant_id = $1::uuid AND id = $2::uuid AND status <> 'disconnected'`,
			tenantID, connID, msg, now)
		return err
	})
	if err != nil {
		return "", err
	}
	return "retry", nil
}

// markBatchDead 永久失败/重试耗尽：批次置 dead，事件批次对应事件置 dead，连接置 error 并记录 last_error。
func (s *Service) markBatchDead(ctx context.Context, tenantID, connID string, b dueBatch, msg string) error {
	now := s.now()
	msg = truncateText(msg, 300)
	return s.D.InTx(ctx, func(txctx context.Context) error {
		if _, err := s.D.Q(txctx).Exec(txctx, `
			UPDATE networkconnector.sync_batches
			SET status = 'dead', attempts = attempts + 1, last_error = $3, next_attempt_at = NULL, updated_at = $4
			WHERE tenant_id = $1::uuid AND id = $2::uuid AND status IN ('pending', 'failed')`,
			tenantID, b.ID, msg, now); err != nil {
			return err
		}
		if b.Kind == domain.KindEvents {
			if _, err := s.D.Q(txctx).Exec(txctx, `
				UPDATE networkconnector.event_queue
				SET status = 'dead', last_error = $3, updated_at = $4
				WHERE tenant_id = $1::uuid AND batch_id = $2::uuid AND status = 'batched'`,
				tenantID, b.BatchID, msg, now); err != nil {
				return err
			}
		}
		_, err := s.D.Q(txctx).Exec(txctx, `
			UPDATE networkconnector.connections
			SET status = 'error', last_error = $3, updated_at = $4
			WHERE tenant_id = $1::uuid AND id = $2::uuid AND status <> 'disconnected'`,
			tenantID, connID, msg, now)
		return err
	})
}

// markRevoked 节点被 Network 撤销（401 NODE_REVOKED）：连接置 error，所有未完成批次与事件置 dead（保留凭据供运维诊断，重连时替换）。
func (s *Service) markRevoked(ctx context.Context, tenantID, connID, msg string) error {
	now := s.now()
	msg = truncateText(msg, 300)
	return s.D.InTx(ctx, func(txctx context.Context) error {
		if _, err := s.D.Q(txctx).Exec(txctx, `
			UPDATE networkconnector.connections
			SET status = 'error', last_error = $3, updated_at = $4
			WHERE tenant_id = $1::uuid AND id = $2::uuid AND status IN ('active', 'error')`,
			tenantID, connID, msg, now); err != nil {
			return err
		}
		if _, err := s.D.Q(txctx).Exec(txctx, `
			UPDATE networkconnector.sync_batches
			SET status = 'dead', last_error = COALESCE(last_error, $3), next_attempt_at = NULL, updated_at = $4
			WHERE tenant_id = $1::uuid AND connection_id = $2::uuid AND status IN ('pending', 'failed')`,
			tenantID, connID, msg, now); err != nil {
			return err
		}
		_, err := s.D.Q(txctx).Exec(txctx, `
			UPDATE networkconnector.event_queue
			SET status = 'dead', last_error = COALESCE(last_error, $2), updated_at = $3
			WHERE tenant_id = $1::uuid AND status IN ('pending', 'batched')`,
			tenantID, msg, now)
		return err
	})
}

// recordTransientError 仅记录连接 last_error（不改变 active 状态、不清除批次信息）。
func (s *Service) recordTransientError(ctx context.Context, tenantID, connID, msg string) error {
	_, err := s.D.Q(ctx).Exec(ctx, `
		UPDATE networkconnector.connections
		SET last_error = $3, updated_at = $4
		WHERE tenant_id = $1::uuid AND id = $2::uuid AND status IN ('active', 'error')`,
		tenantID, connID, truncateText(msg, 300), s.now())
	return err
}

// recordConnError 将连接置为 error 并记录 last_error（如主密钥错误导致无法解密）。
func (s *Service) recordConnError(ctx context.Context, tenantID, connID, msg string) error {
	_, err := s.D.Q(ctx).Exec(ctx, `
		UPDATE networkconnector.connections
		SET status = 'error', last_error = $3, updated_at = $4
		WHERE tenant_id = $1::uuid AND id = $2::uuid AND status <> 'disconnected'`,
		tenantID, connID, truncateText(msg, 300), s.now())
	return err
}

// pullConfig 拉取 ConnectorConfig（已签名 POST /connector/v1/config）并更新心跳间隔与批大小上限。
// 返回 pulled=true 表示已成功应用；网络/响应错误记录 last_error 并返回 false, nil（不致命）；仅 DB 错误返回 error。
func (s *Service) pullConfig(ctx context.Context, tenantID string, conn *connectionRow, secret string) (bool, error) {
	raw, err := json.Marshal(domain.ConnectorConfigRequest{ProtocolVersion: domain.ProtocolVersion, SentAt: domain.FormatTime(s.now())})
	if err != nil {
		return false, err
	}
	status, body, err := s.signedPost(ctx, conn, secret, "/connector/v1/config", raw)
	if err != nil {
		return false, s.recordTransientError(ctx, tenantID, conn.ID, "config pull failed: "+truncateText(err.Error(), 160))
	}
	if status < 200 || status >= 300 {
		re := parseRemoteError(status, body)
		if status == 401 && re.Code == "NODE_REVOKED" {
			return false, s.markRevoked(ctx, tenantID, conn.ID, truncateText(re.Error(), 300))
		}
		return false, s.recordTransientError(ctx, tenantID, conn.ID, "config pull failed: "+truncateText(re.Error(), 160))
	}
	var cfg domain.ConnectorConfig
	if err := json.Unmarshal(body, &cfg); err != nil {
		return false, s.recordTransientError(ctx, tenantID, conn.ID, "config pull failed: malformed response")
	}
	if cfg.HeartbeatIntervalSeconds < domain.MinHeartbeatSecond || cfg.HeartbeatIntervalSeconds > domain.MaxHeartbeatSecond ||
		cfg.MaxBatchItems < 1 || cfg.MaxBatchItems > domain.DefaultMaxBatch ||
		cfg.MaxEventItems < 1 || cfg.MaxEventItems > domain.DefaultMaxEvent ||
		cfg.ConfigVersion == "" {
		return false, s.recordTransientError(ctx, tenantID, conn.ID, "config pull failed: invalid config payload")
	}
	_, err = s.D.Q(ctx).Exec(ctx, `
		UPDATE networkconnector.connections
		SET heartbeat_interval_seconds = $3, max_batch_items = $4, max_event_items = $5, config_version = $6, updated_at = $7
		WHERE tenant_id = $1::uuid AND id = $2::uuid AND status = 'active'`,
		tenantID, conn.ID, cfg.HeartbeatIntervalSeconds, cfg.MaxBatchItems, cfg.MaxEventItems, cfg.ConfigVersion, s.now())
	if err != nil {
		return false, err
	}
	return true, nil
}

// sendHeartbeat 发送心跳（已签名 POST /connector/v1/heartbeat）；成功更新 last_heartbeat_at。
// 网络/响应错误仅记录 last_error（返回 false, nil）；401 NODE_REVOKED 置 error；仅 DB 错误返回 error。
func (s *Service) sendHeartbeat(ctx context.Context, tenantID string, conn *connectionRow, secret string) (bool, error) {
	pending, err := pendingOutboxCount(ctx, s.D, tenantID)
	if err != nil {
		return false, err
	}
	raw, err := json.Marshal(domain.HeartbeatRequest{
		ProtocolVersion: domain.ProtocolVersion,
		NodeID:          conn.NodeID,
		SentAt:          domain.FormatTime(s.now()),
		PendingOutbox:   pending,
	})
	if err != nil {
		return false, err
	}
	status, body, reqErr := s.signedPost(ctx, conn, secret, "/connector/v1/heartbeat", raw)
	if reqErr != nil {
		return false, s.recordTransientError(ctx, tenantID, conn.ID, "heartbeat failed: "+truncateText(reqErr.Error(), 160))
	}
	if status < 200 || status >= 300 {
		re := parseRemoteError(status, body)
		if status == 401 && re.Code == "NODE_REVOKED" {
			return false, s.markRevoked(ctx, tenantID, conn.ID, truncateText(re.Error(), 300))
		}
		return false, s.recordTransientError(ctx, tenantID, conn.ID, "heartbeat failed: "+truncateText(re.Error(), 160))
	}
	var hb domain.HeartbeatResponse
	if err := json.Unmarshal(body, &hb); err != nil {
		return false, s.recordTransientError(ctx, tenantID, conn.ID, "heartbeat failed: malformed response")
	}
	if !hb.Accepted {
		return false, s.recordTransientError(ctx, tenantID, conn.ID, "heartbeat rejected by network")
	}
	now := s.now()
	if _, err := s.D.Q(ctx).Exec(ctx, `
		UPDATE networkconnector.connections
		SET last_heartbeat_at = $3, updated_at = $3
		WHERE tenant_id = $1::uuid AND id = $2::uuid AND status = 'active'`,
		tenantID, conn.ID, now); err != nil {
		return false, err
	}
	return true, nil
}
