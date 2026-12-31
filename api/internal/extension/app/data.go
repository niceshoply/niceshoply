package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"niceshoply/api/internal/extension/domain"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/ids"
)

func requireTokenContext(ctx context.Context) (TokenContext, error) {
	tc, ok := TokenContextFrom(ctx)
	if !ok {
		return TokenContext{}, apperr.New(apperr.CodeUnauthenticated, "extension token required")
	}
	return tc, nil
}

func normalizeJSONValue(raw []byte) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return json.RawMessage("null")
	}
	return json.RawMessage(append([]byte(nil), trimmed...))
}

// KVEntry 扩展 KV 条目。
type KVEntry struct {
	Key       string
	Value     json.RawMessage
	ExpiresAt *time.Time
	UpdatedAt time.Time
}

const kvCols = `key, value, expires_at, updated_at`

func scanKV(row interface{ Scan(dest ...any) error }) (*KVEntry, error) {
	var e KVEntry
	var val []byte
	if err := row.Scan(&e.Key, &val, &e.ExpiresAt, &e.UpdatedAt); err != nil {
		return nil, err
	}
	e.Value = normalizeJSONValue(val)
	return &e, nil
}

// KVGet 读取当前扩展命名空间下的 KV；不存在或已过期返回 404。
func (s *Service) KVGet(ctx context.Context, key string) (*KVEntry, error) {
	tc, err := requireTokenContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := domain.ValidateKVKey(key); err != nil {
		return nil, apperr.Validation("key", err.Error())
	}
	row := s.D.Q(ctx).QueryRow(ctx, `SELECT `+kvCols+` FROM extension.kv_entries
		WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND plugin_id = $3 AND key = $4
			AND (expires_at IS NULL OR expires_at > now())`,
		tc.TenantID, tc.InstallationID, tc.PluginID, key)
	e, err := scanKV(row)
	if err != nil {
		if db.IsNoRows(err) {
			return nil, apperr.NotFound("kv entry not found")
		}
		return nil, err
	}
	return e, nil
}

// KVPut 写入 KV（支持 ttl_seconds；超出配额返回 EXT_QUOTA_EXCEEDED）。
func (s *Service) KVPut(ctx context.Context, key string, value json.RawMessage, ttlSeconds *int) (*KVEntry, error) {
	tc, err := requireTokenContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := domain.ValidateKVKey(key); err != nil {
		return nil, apperr.Validation("key", err.Error())
	}
	raw := bytes.TrimSpace(value)
	if len(raw) == 0 {
		return nil, apperr.Required("value")
	}
	if len(raw) > domain.KVMaxValueBytes {
		return nil, errQuota("kv value exceeds 64 KiB limit")
	}
	var ttlArg any
	if ttlSeconds != nil {
		if *ttlSeconds < 1 || *ttlSeconds > 2592000 {
			return nil, apperr.Validation("ttl_seconds", "must be between 1 and 2592000")
		}
		ttlArg = *ttlSeconds
	}
	var out *KVEntry
	err = s.D.InTx(ctx, func(ctx context.Context) error {
		q := s.D.Q(ctx)
		// 惰性清理过期条目，避免占用配额。
		if _, err := q.Exec(ctx, `DELETE FROM extension.kv_entries
			WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND plugin_id = $3
				AND expires_at IS NOT NULL AND expires_at <= now()`,
			tc.TenantID, tc.InstallationID, tc.PluginID); err != nil {
			return err
		}
		var count int64
		if err := q.QueryRow(ctx, `SELECT count(*) FROM extension.kv_entries
			WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND plugin_id = $3 AND key <> $4`,
			tc.TenantID, tc.InstallationID, tc.PluginID, key).Scan(&count); err != nil {
			return err
		}
		if count >= domain.KVMaxEntriesPerInstallation {
			return errQuota("kv entry quota exceeded")
		}
		row := q.QueryRow(ctx, `
			INSERT INTO extension.kv_entries (tenant_id, id, installation_id, plugin_id, key, value, expires_at)
			VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6::jsonb,
				CASE WHEN $7::int IS NULL THEN NULL ELSE now() + ($7::int * interval '1 second') END)
			ON CONFLICT (tenant_id, installation_id, key) DO UPDATE SET
				plugin_id = EXCLUDED.plugin_id, value = EXCLUDED.value, expires_at = EXCLUDED.expires_at, updated_at = now()
			RETURNING `+kvCols,
			tc.TenantID, ids.New(), tc.InstallationID, tc.PluginID, key, string(raw), ttlArg)
		e, err := scanKV(row)
		if err != nil {
			return err
		}
		out = e
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// KVList 按 key 前缀列出当前扩展命名空间的 KV 条目（key 升序游标分页，过滤过期条目）。
func (s *Service) KVList(ctx context.Context, prefix string, limit int, cursor string) ([]KVEntry, *string, error) {
	tc, err := requireTokenContext(ctx)
	if err != nil {
		return nil, nil, err
	}
	if len(prefix) > 200 {
		return nil, nil, apperr.Validation("prefix", "must be at most 200 characters")
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	args := []any{tc.TenantID, tc.InstallationID, tc.PluginID}
	where := "tenant_id = $1::uuid AND installation_id = $2::uuid AND plugin_id = $3 AND (expires_at IS NULL OR expires_at > now())"
	if prefix != "" {
		args = append(args, escapeLike(prefix)+"%")
		where += fmt.Sprintf(` AND key LIKE $%d ESCAPE '\'`, len(args))
	}
	if cursor != "" {
		last, err := decodeStringCursor(cursor)
		if err != nil {
			return nil, nil, apperr.InvalidFormat("cursor", "invalid cursor")
		}
		args = append(args, last)
		where += fmt.Sprintf(" AND key > $%d", len(args))
	}
	args = append(args, limit+1)
	rows, err := s.D.Q(ctx).Query(ctx, fmt.Sprintf(`SELECT %s FROM extension.kv_entries WHERE %s ORDER BY key ASC LIMIT $%d`, kvCols, where, len(args)), args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	items := make([]KVEntry, 0, limit)
	for rows.Next() {
		e, err := scanKV(rows)
		if err != nil {
			return nil, nil, err
		}
		items = append(items, *e)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	var next *string
	if len(items) > limit {
		items = items[:limit]
		nc := encodeStringCursor(items[limit-1].Key)
		next = &nc
	}
	return items, next, nil
}

// KVDelete 删除 KV 条目（不存在也返回成功，幂等）。
func (s *Service) KVDelete(ctx context.Context, key string) error {
	tc, err := requireTokenContext(ctx)
	if err != nil {
		return err
	}
	if err := domain.ValidateKVKey(key); err != nil {
		return apperr.Validation("key", err.Error())
	}
	_, err = s.D.Q(ctx).Exec(ctx, `DELETE FROM extension.kv_entries
		WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND plugin_id = $3 AND key = $4`,
		tc.TenantID, tc.InstallationID, tc.PluginID, key)
	return err
}

// Record 扩展 Records 文档记录。
type Record struct {
	ID         string
	Collection string
	Data       json.RawMessage
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

const recordCols = `id::text, collection, data, created_at, updated_at`

func scanRecord(row interface{ Scan(dest ...any) error }) (*Record, error) {
	var r Record
	var data []byte
	if err := row.Scan(&r.ID, &r.Collection, &data, &r.CreatedAt, &r.UpdatedAt); err != nil {
		return nil, err
	}
	r.Data = normalizeJSONValue(data)
	return &r, nil
}

// loadCollectionSchema 校验 collection 已在当前 installation 的 Manifest data.records 中声明，并编译其 schema。
func (s *Service) loadCollectionSchema(ctx context.Context, tc TokenContext, collection string) (*jsonschema.Schema, error) {
	if err := domain.ValidateCollection(collection); err != nil {
		return nil, apperr.Validation("collection", err.Error())
	}
	var manifestRaw []byte
	err := s.D.Q(ctx).QueryRow(ctx, `SELECT manifest FROM extension.installations WHERE tenant_id = $1::uuid AND id = $2::uuid AND plugin_id = $3`,
		tc.TenantID, tc.InstallationID, tc.PluginID).Scan(&manifestRaw)
	if err != nil {
		if db.IsNoRows(err) {
			return nil, apperr.NotFound("extension installation not found")
		}
		return nil, err
	}
	var m domain.Manifest
	if err := json.Unmarshal(manifestRaw, &m); err != nil {
		return nil, fmt.Errorf("parse installation manifest: %w", err)
	}
	schemaMap, ok := m.RecordSchema(collection)
	if !ok {
		return nil, errCollectionUnknown(collection)
	}
	sch, err := domain.CompileJSONSchema(schemaMap)
	if err != nil {
		return nil, fmt.Errorf("compile record schema: %w", err)
	}
	return sch, nil
}

// validateRecordData 校验 record data 为 JSON 对象、满足大小限制且通过声明的 JSON Schema。
func validateRecordData(sch *jsonschema.Schema, data json.RawMessage) error {
	raw := bytes.TrimSpace(data)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return apperr.Required("data")
	}
	if len(raw) > domain.RecordMaxDataBytes {
		return errQuota("record data exceeds 64 KiB limit")
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return apperr.Validation("data", "must be a JSON object")
	}
	if verrs := domain.ValidateAgainstSchema(sch, obj); len(verrs) > 0 {
		return errValidation("record schema validation failed", verrs)
	}
	return nil
}

// RecordCreate 创建记录（校验 collection 声明与 schema；每 collection 配额 1000 条）。
func (s *Service) RecordCreate(ctx context.Context, collection string, data json.RawMessage) (*Record, error) {
	tc, err := requireTokenContext(ctx)
	if err != nil {
		return nil, err
	}
	sch, err := s.loadCollectionSchema(ctx, tc, collection)
	if err != nil {
		return nil, err
	}
	if err := validateRecordData(sch, data); err != nil {
		return nil, err
	}
	raw := bytes.TrimSpace(data)
	var out *Record
	err = s.D.InTx(ctx, func(ctx context.Context) error {
		q := s.D.Q(ctx)
		var count int64
		if err := q.QueryRow(ctx, `SELECT count(*) FROM extension.records
			WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND plugin_id = $3 AND collection = $4`,
			tc.TenantID, tc.InstallationID, tc.PluginID, collection).Scan(&count); err != nil {
			return err
		}
		if count >= domain.RecordsMaxPerCollection {
			return errQuota("records quota exceeded for collection")
		}
		row := q.QueryRow(ctx, `INSERT INTO extension.records (tenant_id, id, installation_id, plugin_id, collection, data)
			VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6::jsonb)
			RETURNING `+recordCols,
			tc.TenantID, ids.New(), tc.InstallationID, tc.PluginID, collection, string(raw))
		r, err := scanRecord(row)
		if err != nil {
			return err
		}
		out = r
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// RecordList 列出 collection 下的记录（created_at DESC, id DESC 游标分页）。
func (s *Service) RecordList(ctx context.Context, collection string, limit int, cursor string) ([]*Record, *string, error) {
	tc, err := requireTokenContext(ctx)
	if err != nil {
		return nil, nil, err
	}
	if _, err := s.loadCollectionSchema(ctx, tc, collection); err != nil {
		return nil, nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	args := []any{tc.TenantID, tc.InstallationID, tc.PluginID, collection}
	where := "tenant_id = $1::uuid AND installation_id = $2::uuid AND plugin_id = $3 AND collection = $4"
	if cursor != "" {
		t, id, err := decodeTimeCursor(cursor)
		if err != nil {
			return nil, nil, apperr.InvalidFormat("cursor", "invalid cursor")
		}
		args = append(args, t, id)
		where += fmt.Sprintf(" AND (created_at, id) < ($%d::timestamptz, $%d::uuid)", len(args)-1, len(args))
	}
	args = append(args, limit+1)
	rows, err := s.D.Q(ctx).Query(ctx, fmt.Sprintf(`SELECT %s FROM extension.records WHERE %s ORDER BY created_at DESC, id DESC LIMIT $%d`, recordCols, where, len(args)), args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	items := make([]*Record, 0, limit)
	for rows.Next() {
		r, err := scanRecord(rows)
		if err != nil {
			return nil, nil, err
		}
		items = append(items, r)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	var next *string
	if len(items) > limit {
		items = items[:limit]
		nc := encodeTimeCursor(items[limit-1].CreatedAt, items[limit-1].ID)
		next = &nc
	}
	return items, next, nil
}

// RecordGet 读取单条记录；跨 installation/租户/collection 返回 404。
func (s *Service) RecordGet(ctx context.Context, collection, recordID string) (*Record, error) {
	tc, err := requireTokenContext(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := s.loadCollectionSchema(ctx, tc, collection); err != nil {
		return nil, err
	}
	row := s.D.Q(ctx).QueryRow(ctx, `SELECT `+recordCols+` FROM extension.records
		WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND plugin_id = $3 AND collection = $4 AND id = $5::uuid`,
		tc.TenantID, tc.InstallationID, tc.PluginID, collection, recordID)
	r, err := scanRecord(row)
	if err != nil {
		if db.IsNoRows(err) {
			return nil, apperr.NotFound("record not found")
		}
		return nil, err
	}
	return r, nil
}

// RecordUpdate 整体替换记录 data（按声明的 schema 校验）。
func (s *Service) RecordUpdate(ctx context.Context, collection, recordID string, data json.RawMessage) (*Record, error) {
	tc, err := requireTokenContext(ctx)
	if err != nil {
		return nil, err
	}
	sch, err := s.loadCollectionSchema(ctx, tc, collection)
	if err != nil {
		return nil, err
	}
	if err := validateRecordData(sch, data); err != nil {
		return nil, err
	}
	raw := bytes.TrimSpace(data)
	row := s.D.Q(ctx).QueryRow(ctx, `UPDATE extension.records SET data = $6::jsonb, updated_at = now()
		WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND plugin_id = $3 AND collection = $4 AND id = $5::uuid
		RETURNING `+recordCols,
		tc.TenantID, tc.InstallationID, tc.PluginID, collection, recordID, string(raw))
	r, err := scanRecord(row)
	if err != nil {
		if db.IsNoRows(err) {
			return nil, apperr.NotFound("record not found")
		}
		return nil, err
	}
	return r, nil
}

// RecordDelete 删除记录（不存在也返回成功，幂等）。
func (s *Service) RecordDelete(ctx context.Context, collection, recordID string) error {
	tc, err := requireTokenContext(ctx)
	if err != nil {
		return err
	}
	if _, err := s.loadCollectionSchema(ctx, tc, collection); err != nil {
		return err
	}
	_, err = s.D.Q(ctx).Exec(ctx, `DELETE FROM extension.records
		WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND plugin_id = $3 AND collection = $4 AND id = $5::uuid`,
		tc.TenantID, tc.InstallationID, tc.PluginID, collection, recordID)
	return err
}
