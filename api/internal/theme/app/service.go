// Package app 实现主题管理应用服务（RFC-2027-006 / DEBT-M2-001）：
// 主题包发布（对象存储 + PostgreSQL）、版本列表/详情、preview/activate/rollback 状态机与 settings_data 快照、
// 完整性复算、审计，以及公开 active 主题与静态资源读取。
package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/audit"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/marketclient"
	"niceshoply/api/internal/platform/objstore"
	"niceshoply/api/internal/platform/tenant"
	"niceshoply/api/internal/theme/domain"
)

// 主题模块错误码（ErrorResponse.code）。
const (
	CodeConflictNoPreviousVersion = "CONFLICT_NO_PREVIOUS_VERSION"
	CodeThemeChecksumMismatch     = "THEME_CHECKSUM_MISMATCH"
	CodeThemeStorageUnavailable   = "THEME_STORAGE_UNAVAILABLE"
	CodeThemeNotActive            = "THEME_NOT_ACTIVE"
)

// 审计动作。
const (
	ActionVersionPublished = "theme.version.published"
	ActionPreviewed        = "theme.previewed"
	ActionActivated        = "theme.activated"
	ActionRolledBack       = "theme.rolled_back"
)

// Service 主题管理应用服务。Store 为 nil 时存储相关操作返回 503 THEME_STORAGE_UNAVAILABLE。
// Market 为可选上游客户端（M5-03 / RFC-2027-008）：nil 或未配置时市场安装返回 503 MARKET_UNAVAILABLE。
type Service struct {
	D      *db.DB
	Store  objstore.Store
	Log    *slog.Logger
	Now    func() time.Time
	Market *marketclient.Client
}

// New 创建主题管理服务。
func New(d *db.DB, store objstore.Store, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{D: d, Store: store, Log: logger, Now: time.Now}
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) requireStore() error {
	if s.Store == nil {
		return themeErr(CodeThemeStorageUnavailable, 503, "theme object storage is unavailable")
	}
	return nil
}

func themeErr(code string, status int, msg string) error {
	return &apperr.Error{Code: code, Status: status, Message: msg}
}

func (s *Service) audit(ctx context.Context, tenantID, actorID, action, resourceType, resourceID, requestID, ip string, after any) error {
	return audit.Write(ctx, s.D, audit.Entry{
		TenantID: tenantID, ActorType: audit.ActorAdmin, ActorID: actorID,
		Action: action, ResourceType: resourceType, ResourceID: resourceID,
		After: after, RequestID: requestID, IP: ip,
	})
}

// lockTenant 在事务内获取租户级主题管理锁，串行化同一租户的发布/预览/激活/回滚。
func (s *Service) lockTenant(ctx context.Context, tenantID string) error {
	_, err := s.D.Q(ctx).Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "theme:"+tenantID)
	return err
}

func tenantIDFrom(ctx context.Context) string {
	tid := ids.Normalize(tenant.FromContext(ctx))
	if tid == "" {
		return strings.ToLower(tenant.FromContext(ctx))
	}
	return tid
}

func nullableUUID(s string) any {
	s = strings.TrimSpace(s)
	if s == "" || !ids.Valid(s) {
		return nil
	}
	return strings.ToLower(s)
}

func strPtr(s string) *string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	return &s
}

// ThemeSummary 主题摘要（含槽位版本摘要）。
type ThemeSummary struct {
	ID              string
	ThemeKey        string
	Name            string
	Vendor          string
	ActiveVersion   *string
	PreviousVersion *string
	PreviewVersion  *string
	VersionCount    int
	UpdatedAt       time.Time
}

// ThemeVersion 已发布主题版本。
type ThemeVersion struct {
	ID        string
	ThemeID   string
	ThemeKey  string
	Version   string
	Checksum  string
	FileCount int
	SizeBytes int64
	Source    string
	CreatedAt time.Time
	CreatedBy *string
}

// ThemePointer 槽位指针（active / previous / preview）。
type ThemePointer struct {
	ThemeID      string
	ThemeKey     string
	Version      string
	VersionID    string
	Checksum     string
	SettingsData json.RawMessage
	UpdatedAt    time.Time
	UpdatedBy    *string
}

// ThemePointers 当前租户三槽位指针。
type ThemePointers struct {
	Active   *ThemePointer
	Previous *ThemePointer
	Preview  *ThemePointer
}

// ThemeDetail 主题详情（摘要 + 版本列表 + 当前指针）。
type ThemeDetail struct {
	Theme    ThemeSummary
	Versions []ThemeVersion
	Pointers ThemePointers
}

// PublishResult 发布结果；Created=false 表示同版本同 checksum 幂等命中既有记录（HTTP 200）。
type PublishResult struct {
	Version ThemeVersion
	Created bool
}

// PublicAsset 公开 active 主题的资源元数据。
type PublicAsset struct {
	Path      string
	SizeBytes int64
	SHA256    string
	URL       string
}

// ActiveTheme 公开 active 主题完整响应。
type ActiveTheme struct {
	ThemeKey       string
	Version        string
	Checksum       string
	Manifest       any
	SettingsSchema any
	SettingsData   json.RawMessage
	Templates      map[string]any
	Locales        map[string]any
	Assets         []PublicAsset
}

// AssetContent 公开主题资源字节与元数据。
type AssetContent struct {
	Data        []byte
	SHA256      string
	ContentType string
}

// StoredManifest theme_versions.manifest JSONB 内容：规范化 theme.json + 文件摘要清单。
type StoredManifest struct {
	Manifest map[string]any      `json:"manifest"`
	Files    []domain.FileDigest `json:"files"`
}

const versionCols = `v.id::text, v.theme_id::text, t.theme_key, v.version, v.checksum, v.file_count,
	v.size_bytes, v.source, v.created_at, coalesce(v.created_by::text, '')`

func scanVersion(row pgx.Row) (*ThemeVersion, error) {
	var v ThemeVersion
	var createdBy string
	if err := row.Scan(&v.ID, &v.ThemeID, &v.ThemeKey, &v.Version, &v.Checksum, &v.FileCount,
		&v.SizeBytes, &v.Source, &v.CreatedAt, &createdBy); err != nil {
		return nil, err
	}
	v.CreatedBy = strPtr(createdBy)
	return &v, nil
}

// publishMeta 发布来源元信息（仅用于审计 after 字段；theme_versions.source 列仍记录包格式 artifact_zip/theme_zip）。
type publishMeta struct {
	auditSource     string // 审计 after.source：普通上传为空（沿用 bundle.Source）；Market 安装为 "market"
	marketListingID string
	marketVersion   string
}

// Publish 发布主题版本包：解析校验 → 事务内串行化 → 写对象存储 → 写 DB → 审计。
// 同 theme_key+version 且 checksum 相同幂等返回既有版本；checksum 不同返回 409 CONFLICT_DUPLICATE。
func (s *Service) Publish(ctx context.Context, zipBytes []byte, actorID, requestID, ip string) (*PublishResult, error) {
	return s.publish(ctx, zipBytes, publishMeta{}, actorID, requestID, ip)
}

func (s *Service) publish(ctx context.Context, zipBytes []byte, meta publishMeta, actorID, requestID, ip string) (*PublishResult, error) {
	if err := s.requireStore(); err != nil {
		return nil, err
	}
	bundle, err := domain.ParseBundle(zipBytes)
	if err != nil {
		var ve *domain.ValidationError
		if errors.As(err, &ve) {
			details := make([]apperr.Detail, 0, len(ve.Issues))
			for _, is := range ve.Issues {
				details = append(details, apperr.Detail{Field: is.Field, Reason: is.Reason})
			}
			return nil, &apperr.Error{Code: apperr.CodeValidationFailed, Message: "theme package validation failed", Details: details, Status: 400}
		}
		return nil, err
	}
	tenantID := tenantIDFrom(ctx)
	if !ids.Valid(tenantID) {
		return nil, fmt.Errorf("theme: invalid tenant id in context")
	}
	stored := StoredManifest{Manifest: bundle.Manifest, Files: bundle.FileList}
	if stored.Files == nil {
		stored.Files = []domain.FileDigest{}
	}
	manifestJSON, err := json.Marshal(stored)
	if err != nil {
		return nil, fmt.Errorf("theme: marshal manifest: %w", err)
	}
	prefix := objstore.TenantPrefix(tenantID) + "themes/" + bundle.ThemeKey + "/" + bundle.Version + "/"
	rels := make([]string, 0, len(bundle.Files))
	for rel := range bundle.Files {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	for _, rel := range rels {
		if err := objstore.ValidateKey(prefix + rel); err != nil {
			return nil, &apperr.Error{
				Code: apperr.CodeValidationFailed, Message: "theme package validation failed",
				Details: []apperr.Detail{{Field: rel, Reason: "path is not storable: invalid key"}}, Status: 400,
			}
		}
	}

	var out *PublishResult
	var wroteKeys []string
	txErr := s.D.InTx(ctx, func(txCtx context.Context) error {
		if err := s.lockTenant(txCtx, tenantID); err != nil {
			return err
		}
		q := s.D.Q(txCtx)

		var themeID string
		var existingTheme bool
		err := q.QueryRow(txCtx, `SELECT id::text FROM theme.themes WHERE tenant_id = $1::uuid AND theme_key = $2`,
			tenantID, bundle.ThemeKey).Scan(&themeID)
		switch {
		case err == nil:
			existingTheme = true
		case db.IsNoRows(err):
			themeID = ids.New()
			if _, err := q.Exec(txCtx, `INSERT INTO theme.themes (tenant_id, id, theme_key, name, vendor, created_at, updated_at)
				VALUES ($1::uuid, $2::uuid, $3, $4, $5, now(), now())`,
				tenantID, themeID, bundle.ThemeKey, bundle.Name, bundle.Vendor); err != nil {
				if _, ok := db.IsUniqueViolation(err); ok {
					return themeErr(apperr.CodeConflictDuplicate, 409, "theme already exists")
				}
				return err
			}
		default:
			return err
		}

		if existingTheme {
			existing, qErr := scanVersion(q.QueryRow(txCtx, `SELECT `+versionCols+`
				FROM theme.theme_versions v
				JOIN theme.themes t ON t.tenant_id = v.tenant_id AND t.id = v.theme_id
				WHERE v.tenant_id = $1::uuid AND v.theme_id = $2::uuid AND v.version = $3`,
				tenantID, themeID, bundle.Version))
			switch {
			case qErr == nil:
				if existing.Checksum == bundle.Checksum {
					out = &PublishResult{Version: *existing, Created: false}
					return nil
				}
				return themeErr(apperr.CodeConflictDuplicate, 409, "theme version already exists with a different checksum")
			case !db.IsNoRows(qErr):
				return qErr
			}
		}

		// 确认目标前缀无既存对象（清理残留对象；租户级事务锁保证无并发写入）。
		existingObjects, err := s.Store.List(txCtx, prefix)
		if err != nil {
			return themeErr(CodeThemeStorageUnavailable, 503, "theme object storage is unavailable")
		}
		for _, info := range existingObjects {
			if err := s.Store.Delete(txCtx, info.Key); err != nil {
				return themeErr(CodeThemeStorageUnavailable, 503, "failed to clear stale theme objects")
			}
		}

		for _, rel := range rels {
			key := prefix + rel
			data := bundle.Files[rel]
			ct := contentTypeForKey(rel)
			if _, err := s.Store.Put(txCtx, key, bytes.NewReader(data), int64(len(data)), ct); err != nil {
				return themeErr(CodeThemeStorageUnavailable, 503, "failed to write theme objects")
			}
			wroteKeys = append(wroteKeys, key)
		}

		versionID := ids.New()
		createdAt := s.now().UTC()
		if _, err := q.Exec(txCtx, `INSERT INTO theme.theme_versions
			(tenant_id, id, theme_id, version, checksum, manifest, file_count, size_bytes, source, created_by, created_at)
			VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6::jsonb, $7, $8, $9, $10::uuid, $11)`,
			tenantID, versionID, themeID, bundle.Version, bundle.Checksum, string(manifestJSON),
			len(bundle.Files), bundle.TotalSize, bundle.Source, nullableUUID(actorID), createdAt); err != nil {
			if _, ok := db.IsUniqueViolation(err); ok {
				return themeErr(apperr.CodeConflictDuplicate, 409, "theme version already exists")
			}
			return err
		}
		if _, err := q.Exec(txCtx, `UPDATE theme.themes SET name = $3, vendor = $4, updated_at = now()
			WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, themeID, bundle.Name, bundle.Vendor); err != nil {
			return err
		}
		auditAfter := map[string]any{
			"theme_key": bundle.ThemeKey, "version": bundle.Version, "checksum": bundle.Checksum,
			"file_count": len(bundle.Files), "size_bytes": bundle.TotalSize, "source": bundle.Source,
		}
		if meta.auditSource != "" {
			auditAfter["source"] = meta.auditSource
		}
		if meta.marketListingID != "" {
			auditAfter["market_listing_id"] = meta.marketListingID
			auditAfter["market_version"] = meta.marketVersion
			auditAfter["package_format"] = bundle.Source
		}
		if err := s.audit(txCtx, tenantID, actorID, ActionVersionPublished, "theme_version", versionID, requestID, ip, auditAfter); err != nil {
			return err
		}
		out = &PublishResult{
			Version: ThemeVersion{
				ID: versionID, ThemeID: themeID, ThemeKey: bundle.ThemeKey, Version: bundle.Version,
				Checksum: bundle.Checksum, FileCount: len(bundle.Files), SizeBytes: bundle.TotalSize,
				Source: bundle.Source, CreatedAt: createdAt, CreatedBy: strPtr(actorID),
			},
			Created: true,
		}
		return nil
	})
	if txErr != nil {
		if len(wroteKeys) > 0 {
			s.cleanupObjects(tenantID, wroteKeys)
		}
		return nil, txErr
	}
	return out, nil
}

// MarketThemePackage 已从 Market 下载并通过原始字节 checksum 校验的主题制品（尚未发布入库）。
type MarketThemePackage struct {
	ListingID        string
	MarketVersion    string
	DeclaredChecksum string // Market 版本元数据 checksum
	Checksum         string // 下载 ZIP 原始字节 sha256（= Market 声明 checksum）
	ETag             string
	Bytes            []byte
}

// FetchMarketTheme 从 Market Public API 获取主题条目/指定版本并下载 ZIP（RFC-2027-008 §4.8.3）：
//  1. GET listing：条目须 type=theme 且已发布，否则 404 MARKET_LISTING_NOT_FOUND；
//  2. GET version：版本须已发布（published_at 非空），否则 404 MARKET_LISTING_NOT_FOUND；
//  3. GET download 并按 MARKET_MAX_ARTIFACT_BYTES 限制读取；
//  4. 校验 X-Market-Checksum 响应头、下载字节 sha256 与版本元数据 checksum 三者一致，不符 409 THEME_CHECKSUM_MISMATCH。
//
// 仅执行外部 HTTP 与内存校验，不写数据库/对象存储；调用方必须保证不在数据库事务内调用
// （HTTP 处理器在幂等事务外调用本方法，再在幂等事务内调用 PublishMarketTheme）。
func (s *Service) FetchMarketTheme(ctx context.Context, listingID, version string) (*MarketThemePackage, error) {
	if s.Market == nil || !s.Market.Configured() {
		return nil, apperr.MarketUnavailable("market is not configured (MARKET_BASE_URL)")
	}
	listingID = strings.ToLower(strings.TrimSpace(listingID))
	version = strings.TrimSpace(version)
	detail, err := s.Market.GetListing(ctx, listingID)
	if err != nil {
		return nil, s.marketThemeError(err)
	}
	if detail.Type != "theme" || detail.Status != "published" {
		return nil, apperr.MarketListingNotFound("market listing is not a published theme listing")
	}
	meta, err := s.Market.GetVersion(ctx, listingID, version)
	if err != nil {
		return nil, s.marketThemeError(err)
	}
	if meta.PublishedAt == nil || strings.TrimSpace(*meta.PublishedAt) == "" {
		return nil, apperr.MarketListingNotFound("market theme version is not published")
	}
	artifact, err := s.Market.DownloadVersion(ctx, listingID, version)
	if err != nil {
		return nil, s.marketThemeError(err)
	}
	if err := marketclient.VerifyArtifact(artifact, meta.Checksum); err != nil {
		if s.Log != nil {
			s.Log.Warn("theme_market_checksum_mismatch", "listing_id", listingID, "version", version, "error", err.Error())
		}
		return nil, themeErr(CodeThemeChecksumMismatch, 409, "market theme artifact checksum mismatch")
	}
	return &MarketThemePackage{
		ListingID: listingID, MarketVersion: version, DeclaredChecksum: meta.Checksum,
		Checksum: marketclient.ChecksumBytes(artifact.Bytes), ETag: artifact.ETag, Bytes: artifact.Bytes,
	}, nil
}

// marketThemeError 将 Market 客户端错误映射为主题管理错误码（RFC-2027-008 §5）：
// 404/410 → 404 MARKET_LISTING_NOT_FOUND；制品超限 → 400 VALIDATION_FAILED（field=file）；
// 其余（未配置/不可达/超时/5xx/429/非预期响应）→ 503 MARKET_UNAVAILABLE。
func (s *Service) marketThemeError(err error) error {
	switch {
	case errors.Is(err, marketclient.ErrNotFound), errors.Is(err, marketclient.ErrGone):
		return apperr.MarketListingNotFound("market theme listing or version not found")
	case errors.Is(err, marketclient.ErrArtifactTooLarge):
		return &apperr.Error{
			Code: apperr.CodeValidationFailed, Message: "theme package validation failed",
			Details: []apperr.Detail{{Field: "file", Reason: "downloaded theme package exceeds maximum allowed size"}}, Status: 400,
		}
	default:
		if s.Log != nil {
			s.Log.Warn("theme_market_unavailable", "error", err.Error())
		}
		return apperr.MarketUnavailable("market is unavailable")
	}
}

// PublishMarketTheme 将已下载并通过 checksum 校验的 Market 主题制品写入对象存储与 theme.theme_versions
// （不自动激活；checksum 为 NiceShoply 规范化主题包校验和，与 theme-kit computeThemeChecksum 同构）。
// 幂等/冲突语义与 Publish 相同：同 theme_key+version 且规范化 checksum 相同 → Created=false（HTTP 200 幂等，
// 不重复写对象存储/审计）；不同 → 409 CONFLICT_DUPLICATE。审计 theme.version.published 的 after 记录
// source=market、market_listing_id、market_version、checksum、file_count。
// 本方法只做本地存储与数据库写入，由调用方以幂等事务包裹；不得在事务内执行外部 HTTP。
func (s *Service) PublishMarketTheme(ctx context.Context, pkg *MarketThemePackage, actorID, requestID, ip string) (*PublishResult, error) {
	if pkg == nil {
		return nil, fmt.Errorf("theme: market package is nil")
	}
	// 写入前完整性复算：pkg.Checksum 必须等于实际字节 sha256 且等于 Market 声明 checksum。
	if err := marketclient.VerifyArtifact(&marketclient.Artifact{Bytes: pkg.Bytes, Checksum: pkg.Checksum}, pkg.DeclaredChecksum); err != nil {
		return nil, themeErr(CodeThemeChecksumMismatch, 409, "theme package failed checksum verification before publish")
	}
	return s.publish(ctx, pkg.Bytes, publishMeta{
		auditSource: "market", marketListingID: pkg.ListingID, marketVersion: pkg.MarketVersion,
	}, actorID, requestID, ip)
}

// PublishFromMarket 下载并发布 Market 主题版本的便捷入口（= FetchMarketTheme + PublishMarketTheme，不含 HTTP 幂等包装）。
// HTTP 处理器使用拆分后的两步——事务外 FetchMarketTheme、幂等事务内 PublishMarketTheme——以保证事务内无外部 HTTP。
func (s *Service) PublishFromMarket(ctx context.Context, listingID, version, actorID, requestID, ip string) (*PublishResult, error) {
	pkg, err := s.FetchMarketTheme(ctx, listingID, version)
	if err != nil {
		return nil, err
	}
	return s.PublishMarketTheme(ctx, pkg, actorID, requestID, ip)
}

func (s *Service) cleanupObjects(tenantID string, keys []string) {
	ctx, cancel := context.WithTimeout(tenant.WithTenant(context.Background(), tenantID), 10*time.Second)
	defer cancel()
	for _, k := range keys {
		if err := s.Store.Delete(ctx, k); err != nil {
			s.Log.Warn("theme object cleanup failed", "error", err)
		}
	}
}

// List 返回当前租户主题列表（updated_at DESC, id DESC 游标分页）。
func (s *Service) List(ctx context.Context, limit int, cursor string) ([]ThemeSummary, *string, error) {
	tenantID := tenantIDFrom(ctx)
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	args := []any{tenantID}
	where := "t.tenant_id = $1::uuid"
	if cursor != "" {
		t, id, err := decodeTimeCursor(cursor)
		if err != nil {
			return nil, nil, apperr.InvalidFormat("cursor", "invalid cursor")
		}
		args = append(args, t, id)
		where += fmt.Sprintf(" AND (t.updated_at, t.id) < ($%d::timestamptz, $%d::uuid)", len(args)-1, len(args))
	}
	args = append(args, limit+1)
	q := fmt.Sprintf(`SELECT t.id::text, t.theme_key, t.name, t.vendor,
		coalesce((SELECT p.version FROM theme.theme_pointers p WHERE p.tenant_id = t.tenant_id AND p.slot = 'active' AND p.theme_id = t.id), ''),
		coalesce((SELECT p.version FROM theme.theme_pointers p WHERE p.tenant_id = t.tenant_id AND p.slot = 'previous' AND p.theme_id = t.id), ''),
		coalesce((SELECT p.version FROM theme.theme_pointers p WHERE p.tenant_id = t.tenant_id AND p.slot = 'preview' AND p.theme_id = t.id), ''),
		(SELECT count(*) FROM theme.theme_versions v WHERE v.tenant_id = t.tenant_id AND v.theme_id = t.id),
		t.updated_at
		FROM theme.themes t WHERE %s ORDER BY t.updated_at DESC, t.id DESC LIMIT $%d`, where, len(args))
	rows, err := s.D.Q(ctx).Query(ctx, q, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	items := make([]ThemeSummary, 0, limit)
	for rows.Next() {
		var it ThemeSummary
		var active, previous, preview string
		if err := rows.Scan(&it.ID, &it.ThemeKey, &it.Name, &it.Vendor, &active, &previous, &preview, &it.VersionCount, &it.UpdatedAt); err != nil {
			return nil, nil, err
		}
		it.ActiveVersion = strPtr(active)
		it.PreviousVersion = strPtr(previous)
		it.PreviewVersion = strPtr(preview)
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	var next *string
	if len(items) > limit {
		items = items[:limit]
		nc := encodeTimeCursor(items[limit-1].UpdatedAt, items[limit-1].ID)
		next = &nc
	}
	return items, next, nil
}

func (s *Service) themeSummary(ctx context.Context, tenantID, themeID string) (*ThemeSummary, error) {
	var it ThemeSummary
	var active, previous, preview string
	err := s.D.Q(ctx).QueryRow(ctx, `SELECT t.id::text, t.theme_key, t.name, t.vendor,
		coalesce((SELECT p.version FROM theme.theme_pointers p WHERE p.tenant_id = t.tenant_id AND p.slot = 'active' AND p.theme_id = t.id), ''),
		coalesce((SELECT p.version FROM theme.theme_pointers p WHERE p.tenant_id = t.tenant_id AND p.slot = 'previous' AND p.theme_id = t.id), ''),
		coalesce((SELECT p.version FROM theme.theme_pointers p WHERE p.tenant_id = t.tenant_id AND p.slot = 'preview' AND p.theme_id = t.id), ''),
		(SELECT count(*) FROM theme.theme_versions v WHERE v.tenant_id = t.tenant_id AND v.theme_id = t.id),
		t.updated_at
		FROM theme.themes t WHERE t.tenant_id = $1::uuid AND t.id = $2::uuid`, tenantID, themeID).Scan(
		&it.ID, &it.ThemeKey, &it.Name, &it.Vendor, &active, &previous, &preview, &it.VersionCount, &it.UpdatedAt)
	if err != nil {
		if db.IsNoRows(err) {
			return nil, apperr.NotFound("theme not found")
		}
		return nil, err
	}
	it.ActiveVersion = strPtr(active)
	it.PreviousVersion = strPtr(previous)
	it.PreviewVersion = strPtr(preview)
	return &it, nil
}

// Get 返回主题详情：摘要 + 全部版本（created_at DESC, id DESC）+ 当前租户指针。
func (s *Service) Get(ctx context.Context, themeID string) (*ThemeDetail, error) {
	tenantID := tenantIDFrom(ctx)
	summary, err := s.themeSummary(ctx, tenantID, themeID)
	if err != nil {
		return nil, err
	}
	rows, err := s.D.Q(ctx).Query(ctx, `SELECT `+versionCols+`
		FROM theme.theme_versions v
		JOIN theme.themes t ON t.tenant_id = v.tenant_id AND t.id = v.theme_id
		WHERE v.tenant_id = $1::uuid AND v.theme_id = $2::uuid
		ORDER BY v.created_at DESC, v.id DESC`, tenantID, themeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	versions := make([]ThemeVersion, 0)
	for rows.Next() {
		v, err := scanVersion(rows)
		if err != nil {
			return nil, err
		}
		versions = append(versions, *v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	pointers, err := s.loadPointers(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	return &ThemeDetail{Theme: *summary, Versions: versions, Pointers: *pointers}, nil
}

// State 返回当前租户三槽位指针。
func (s *Service) State(ctx context.Context) (*ThemePointers, error) {
	return s.loadPointers(ctx, tenantIDFrom(ctx))
}

func (s *Service) loadPointers(ctx context.Context, tenantID string) (*ThemePointers, error) {
	rows, err := s.D.Q(ctx).Query(ctx, `SELECT slot, theme_id::text, version_id::text, theme_key, version, checksum,
		settings_data, updated_at, coalesce(updated_by::text, '')
		FROM theme.theme_pointers WHERE tenant_id = $1::uuid`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := &ThemePointers{}
	for rows.Next() {
		var slot string
		var p ThemePointer
		var settings []byte
		var updatedBy string
		if err := rows.Scan(&slot, &p.ThemeID, &p.VersionID, &p.ThemeKey, &p.Version, &p.Checksum,
			&settings, &p.UpdatedAt, &updatedBy); err != nil {
			return nil, err
		}
		if len(bytes.TrimSpace(settings)) == 0 {
			p.SettingsData = json.RawMessage(`{}`)
		} else {
			p.SettingsData = json.RawMessage(append([]byte(nil), settings...))
		}
		p.UpdatedBy = strPtr(updatedBy)
		switch slot {
		case "active":
			out.Active = &p
		case "previous":
			out.Previous = &p
		case "preview":
			out.Preview = &p
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func normalizeSettingsObject(raw json.RawMessage, defaultEmpty bool) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		if defaultEmpty {
			return json.RawMessage(`{}`), nil
		}
		return nil, nil
	}
	var obj map[string]any
	if err := json.Unmarshal(trimmed, &obj); err != nil || obj == nil {
		return nil, &apperr.Error{
			Code: apperr.CodeValidationFailed, Message: "request validation failed",
			Details: []apperr.Detail{{Field: "settings_data", Reason: "must be a JSON object"}}, Status: 400,
		}
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, trimmed); err != nil {
		return nil, apperr.InvalidFormat("settings_data", "malformed JSON")
	}
	return json.RawMessage(append([]byte(nil), buf.Bytes()...)), nil
}

// settingsAssetCheckerFromDigests 按版本文件清单判断 image 设置引用的资源是否存在（不再读取对象存储）。
func settingsAssetCheckerFromDigests(files []domain.FileDigest) func(rel string) bool {
	paths := make(map[string]struct{}, len(files))
	for _, f := range files {
		paths[f.Path] = struct{}{}
	}
	return func(rel string) bool {
		_, ok := paths[rel]
		return ok
	}
}

// settingsAssetCheckerFromFiles 按已读回的版本文件树判断 image 设置引用的资源是否存在。
func settingsAssetCheckerFromFiles(files map[string][]byte) func(rel string) bool {
	return func(rel string) bool {
		_, ok := files[rel]
		return ok
	}
}

// validateSettingsDataAgainstSchema 按目标版本的 config/settings_schema.json 深度校验 settings_data
// （字段类型/范围/HTML/URL/图片资源存在性/未知 key），失败返回 400 VALIDATION_FAILED，
// details 列出 settings_data.<key>（schema 自身异常时列出 config/settings_schema.json...）。
func validateSettingsDataAgainstSchema(schemaBytes []byte, settingsData json.RawMessage, hasAsset func(rel string) bool) error {
	data := map[string]any{}
	if len(bytes.TrimSpace(settingsData)) > 0 {
		if err := json.Unmarshal(settingsData, &data); err != nil || data == nil {
			return &apperr.Error{
				Code: apperr.CodeValidationFailed, Message: "request validation failed",
				Details: []apperr.Detail{{Field: "settings_data", Reason: "must be a JSON object"}}, Status: 400,
			}
		}
	}
	issues := domain.ValidateSettings(schemaBytes, data, hasAsset, domain.SettingsSchemaPath, "settings_data")
	if len(issues) == 0 {
		return nil
	}
	details := make([]apperr.Detail, 0, len(issues))
	for _, issue := range issues {
		details = append(details, apperr.Detail{Field: issue.Field, Reason: issue.Reason})
	}
	return &apperr.Error{Code: apperr.CodeValidationFailed, Message: "settings_data validation failed", Details: details, Status: 400}
}

// loadVersionFile 从对象存储读取版本登记的单个文件并校验大小与 SHA-256（用于按目标版本 settings_schema 校验 settings_data，
// 避免为预览等入口读回全部文件）。文件未登记/缺失/内容被篡改返回 409 THEME_CHECKSUM_MISMATCH；存储故障返回 503。
func (s *Service) loadVersionFile(ctx context.Context, tenantID, themeKey string, rec *versionRecord, rel string) ([]byte, error) {
	var expected *domain.FileDigest
	for i := range rec.Stored.Files {
		if rec.Stored.Files[i].Path == rel {
			expected = &rec.Stored.Files[i]
			break
		}
	}
	if expected == nil {
		return nil, themeErr(CodeThemeChecksumMismatch, 409, "stored theme manifest is missing "+rel)
	}
	key := objstore.TenantPrefix(tenantID) + "themes/" + themeKey + "/" + rec.Version + "/" + rel
	if err := objstore.ValidateKey(key); err != nil {
		return nil, themeErr(CodeThemeChecksumMismatch, 409, "stored theme file path is invalid")
	}
	rc, _, err := s.Store.Get(ctx, key)
	if err != nil {
		if errors.Is(err, objstore.ErrNotFound) {
			return nil, themeErr(CodeThemeChecksumMismatch, 409, "theme object is missing from storage")
		}
		return nil, themeErr(CodeThemeStorageUnavailable, 503, "theme object storage is unavailable")
	}
	data, readErr := io.ReadAll(io.LimitReader(rc, domain.MaxFileBytes+1))
	_ = rc.Close()
	if readErr != nil {
		return nil, themeErr(CodeThemeStorageUnavailable, 503, "failed to read theme object")
	}
	if int64(len(data)) != expected.Size || domain.SHA256Hex(data) != expected.SHA256 {
		return nil, themeErr(CodeThemeChecksumMismatch, 409, "theme object content was modified")
	}
	return data, nil
}

// validateVersionSettings 按版本完整文件树中的 settings_schema.json 校验 settings_data（Activate/Rollback 复用已读回文件）。
func validateVersionSettings(files map[string][]byte, settingsData json.RawMessage) error {
	schemaBytes, ok := files[domain.SettingsSchemaPath]
	if !ok {
		return themeErr(CodeThemeChecksumMismatch, 409, "stored theme is missing settings schema")
	}
	return validateSettingsDataAgainstSchema(schemaBytes, settingsData, settingsAssetCheckerFromFiles(files))
}

func (s *Service) findVersion(ctx context.Context, tenantID, themeID, version string) (string, string, error) {
	var id, checksum string
	err := s.D.Q(ctx).QueryRow(ctx, `SELECT id::text, checksum FROM theme.theme_versions
		WHERE tenant_id = $1::uuid AND theme_id = $2::uuid AND version = $3`, tenantID, themeID, version).Scan(&id, &checksum)
	if err != nil {
		if db.IsNoRows(err) {
			return "", "", apperr.NotFound("theme version not found")
		}
		return "", "", err
	}
	return id, checksum, nil
}

func (s *Service) upsertPointer(ctx context.Context, tenantID, slot string, p *ThemePointer, updatedAt time.Time, updatedBy string) error {
	settings := p.SettingsData
	if len(bytes.TrimSpace(settings)) == 0 {
		settings = json.RawMessage(`{}`)
	}
	_, err := s.D.Q(ctx).Exec(ctx, `INSERT INTO theme.theme_pointers
		(tenant_id, slot, theme_id, version_id, theme_key, version, checksum, settings_data, updated_at, updated_by)
		VALUES ($1::uuid, $2, $3::uuid, $4::uuid, $5, $6, $7, $8::jsonb, $9, $10::uuid)
		ON CONFLICT (tenant_id, slot) DO UPDATE SET
			theme_id = EXCLUDED.theme_id, version_id = EXCLUDED.version_id, theme_key = EXCLUDED.theme_key,
			version = EXCLUDED.version, checksum = EXCLUDED.checksum, settings_data = EXCLUDED.settings_data,
			updated_at = EXCLUDED.updated_at, updated_by = EXCLUDED.updated_by`,
		tenantID, slot, p.ThemeID, p.VersionID, p.ThemeKey, p.Version, p.Checksum, string(settings), updatedAt, nullableUUID(updatedBy))
	return err
}

// Preview 仅更新 preview 指针，不改变 active/previous。
func (s *Service) Preview(ctx context.Context, themeID, version string, settingsData json.RawMessage, actorID, requestID, ip string) (*ThemePointers, error) {
	if err := s.requireStore(); err != nil {
		return nil, err
	}
	settings, err := normalizeSettingsObject(settingsData, true)
	if err != nil {
		return nil, err
	}
	tenantID := tenantIDFrom(ctx)
	var out *ThemePointers
	err = s.D.InTx(ctx, func(txCtx context.Context) error {
		if err := s.lockTenant(txCtx, tenantID); err != nil {
			return err
		}
		q := s.D.Q(txCtx)
		var themeKey string
		if err := q.QueryRow(txCtx, `SELECT theme_key FROM theme.themes WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`,
			tenantID, themeID).Scan(&themeKey); err != nil {
			if db.IsNoRows(err) {
				return apperr.NotFound("theme not found")
			}
			return err
		}
		versionID, checksum, err := s.findVersion(txCtx, tenantID, themeID, version)
		if err != nil {
			return err
		}
		// settings_data 深度校验：读取目标版本的 config/settings_schema.json（单文件 + 摘要校验），
		// image 字段按版本文件清单判断资源存在性（不读回全部文件）。
		rec, err := s.loadVersionRecord(txCtx, tenantID, versionID)
		if err != nil {
			if db.IsNoRows(err) {
				return apperr.NotFound("theme version not found")
			}
			return err
		}
		if rec.ThemeID != themeID || rec.Version != version || rec.Checksum != checksum {
			return themeErr(CodeThemeChecksumMismatch, 409, "theme version record mismatch")
		}
		schemaBytes, err := s.loadVersionFile(txCtx, tenantID, themeKey, rec, domain.SettingsSchemaPath)
		if err != nil {
			return err
		}
		if err := validateSettingsDataAgainstSchema(schemaBytes, settings, settingsAssetCheckerFromDigests(rec.Stored.Files)); err != nil {
			return err
		}
		p := &ThemePointer{
			ThemeID: themeID, ThemeKey: themeKey, Version: version, VersionID: versionID,
			Checksum: checksum, SettingsData: settings,
		}
		if err := s.upsertPointer(txCtx, tenantID, "preview", p, s.now().UTC(), actorID); err != nil {
			return err
		}
		if err := s.audit(txCtx, tenantID, actorID, ActionPreviewed, "theme", themeID, requestID, ip, map[string]any{
			"theme_key": themeKey, "version": version, "checksum": checksum,
		}); err != nil {
			return err
		}
		out, err = s.loadPointers(txCtx, tenantID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

type versionRecord struct {
	ID       string
	ThemeID  string
	Version  string
	Checksum string
	Stored   StoredManifest
}

func (s *Service) loadVersionRecord(ctx context.Context, tenantID, versionID string) (*versionRecord, error) {
	var rec versionRecord
	var manifestRaw []byte
	err := s.D.Q(ctx).QueryRow(ctx, `SELECT id::text, theme_id::text, version, checksum, manifest
		FROM theme.theme_versions WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, versionID).Scan(
		&rec.ID, &rec.ThemeID, &rec.Version, &rec.Checksum, &manifestRaw)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(manifestRaw, &rec.Stored); err != nil {
		return nil, fmt.Errorf("theme: invalid stored manifest: %w", err)
	}
	if rec.Stored.Files == nil {
		rec.Stored.Files = []domain.FileDigest{}
	}
	return &rec, nil
}

// loadVersionFiles 从对象存储读回全部登记文件并校验单文件 sha256/大小与包 checksum。
// 文件缺失或内容/checksum 不符返回 (nil, 409 THEME_CHECKSUM_MISMATCH)；存储故障返回 503。
func (s *Service) loadVersionFiles(ctx context.Context, tenantID, themeKey string, rec *versionRecord, expectedChecksum string) (map[string][]byte, error) {
	if len(rec.Stored.Files) == 0 || rec.Stored.Manifest == nil {
		return nil, themeErr(CodeThemeChecksumMismatch, 409, "stored theme manifest is empty")
	}
	prefix := objstore.TenantPrefix(tenantID) + "themes/" + themeKey + "/" + rec.Version + "/"
	files := make(map[string][]byte, len(rec.Stored.Files))
	for _, f := range rec.Stored.Files {
		if f.Path == "" || strings.HasPrefix(f.Path, "/") || strings.Contains(f.Path, "\\") ||
			strings.Contains(f.Path, "\x00") || strings.Contains(f.Path, "..") {
			return nil, themeErr(CodeThemeChecksumMismatch, 409, "stored theme file path is invalid")
		}
		key := prefix + f.Path
		if err := objstore.ValidateKey(key); err != nil {
			return nil, themeErr(CodeThemeChecksumMismatch, 409, "stored theme file path is invalid")
		}
		rc, _, err := s.Store.Get(ctx, key)
		if err != nil {
			if errors.Is(err, objstore.ErrNotFound) {
				return nil, themeErr(CodeThemeChecksumMismatch, 409, "theme object is missing from storage")
			}
			return nil, themeErr(CodeThemeStorageUnavailable, 503, "theme object storage is unavailable")
		}
		data, readErr := io.ReadAll(io.LimitReader(rc, domain.MaxFileBytes+1))
		_ = rc.Close()
		if readErr != nil {
			return nil, themeErr(CodeThemeStorageUnavailable, 503, "failed to read theme object")
		}
		if int64(len(data)) != f.Size || domain.SHA256Hex(data) != f.SHA256 {
			return nil, themeErr(CodeThemeChecksumMismatch, 409, "theme object content was modified")
		}
		files[f.Path] = data
	}
	checksum, err := domain.ComputeBundleChecksum(files)
	if err != nil {
		return nil, themeErr(CodeThemeChecksumMismatch, 409, "theme checksum cannot be recomputed")
	}
	if checksum != expectedChecksum || (rec.Checksum != "" && rec.Checksum != expectedChecksum) {
		return nil, themeErr(CodeThemeChecksumMismatch, 409, "theme checksum mismatch")
	}
	return files, nil
}

// Activate 激活指定版本：完整性复算 → 旧 active（含 settings_data 快照）→ previous → active = 目标。
func (s *Service) Activate(ctx context.Context, themeID, version string, settingsData json.RawMessage, actorID, requestID, ip string) (*ThemePointers, error) {
	if err := s.requireStore(); err != nil {
		return nil, err
	}
	settings, err := normalizeSettingsObject(settingsData, true)
	if err != nil {
		return nil, err
	}
	tenantID := tenantIDFrom(ctx)
	var out *ThemePointers
	err = s.D.InTx(ctx, func(txCtx context.Context) error {
		if err := s.lockTenant(txCtx, tenantID); err != nil {
			return err
		}
		q := s.D.Q(txCtx)
		var themeKey string
		if err := q.QueryRow(txCtx, `SELECT theme_key FROM theme.themes WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`,
			tenantID, themeID).Scan(&themeKey); err != nil {
			if db.IsNoRows(err) {
				return apperr.NotFound("theme not found")
			}
			return err
		}
		versionID, checksum, err := s.findVersion(txCtx, tenantID, themeID, version)
		if err != nil {
			return err
		}
		rec, err := s.loadVersionRecord(txCtx, tenantID, versionID)
		if err != nil {
			if db.IsNoRows(err) {
				return apperr.NotFound("theme version not found")
			}
			return err
		}
		if rec.ThemeID != themeID || rec.Version != version {
			return themeErr(CodeThemeChecksumMismatch, 409, "theme version record mismatch")
		}
		files, err := s.loadVersionFiles(txCtx, tenantID, themeKey, rec, checksum)
		if err != nil {
			return err
		}
		// settings_data 深度校验（目标版本完整文件树已在内存中）：image 字段按版本文件树判断存在性。
		if err := validateVersionSettings(files, settings); err != nil {
			return err
		}

		pointers, err := s.loadPointers(txCtx, tenantID)
		if err != nil {
			return err
		}
		if pointers.Active != nil && pointers.Active.ThemeID == themeID &&
			pointers.Active.Version == version && pointers.Active.Checksum == checksum {
			// 幂等：目标即当前 active，不覆盖 previous。
			out = pointers
			return nil
		}
		oldActive := pointers.Active
		if oldActive != nil {
			if err := s.upsertPointer(txCtx, tenantID, "previous", oldActive, oldActive.UpdatedAt, derefStr(oldActive.UpdatedBy)); err != nil {
				return err
			}
		}
		p := &ThemePointer{
			ThemeID: themeID, ThemeKey: themeKey, Version: version, VersionID: versionID,
			Checksum: checksum, SettingsData: settings,
		}
		if err := s.upsertPointer(txCtx, tenantID, "active", p, s.now().UTC(), actorID); err != nil {
			return err
		}
		after := map[string]any{"theme_key": themeKey, "version": version, "checksum": checksum}
		if oldActive != nil {
			after["from_version"] = oldActive.Version
			after["from_theme_key"] = oldActive.ThemeKey
		} else {
			after["from_version"] = nil
		}
		if err := s.audit(txCtx, tenantID, actorID, ActionActivated, "theme", themeID, requestID, ip, after); err != nil {
			return err
		}
		out, err = s.loadPointers(txCtx, tenantID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// Rollback 交换 active 与 previous，恢复 previous 的 settings_data 快照（请求提供 settings_data 时覆盖）。
func (s *Service) Rollback(ctx context.Context, settingsData json.RawMessage, actorID, requestID, ip string) (*ThemePointers, error) {
	if err := s.requireStore(); err != nil {
		return nil, err
	}
	override, err := normalizeSettingsObject(settingsData, false)
	if err != nil {
		return nil, err
	}
	tenantID := tenantIDFrom(ctx)
	var out *ThemePointers
	err = s.D.InTx(ctx, func(txCtx context.Context) error {
		if err := s.lockTenant(txCtx, tenantID); err != nil {
			return err
		}
		q := s.D.Q(txCtx)
		pointers, err := s.loadPointers(txCtx, tenantID)
		if err != nil {
			return err
		}
		if pointers.Previous == nil {
			return themeErr(CodeConflictNoPreviousVersion, 409, "no previous theme version to roll back to")
		}
		prev := pointers.Previous
		active := pointers.Active
		// 锁定涉及的主题行，保持与 preview/activate 一致的加锁顺序（租户锁已串行化）。
		if _, err := q.Exec(txCtx, `SELECT 1 FROM theme.themes WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, prev.ThemeID); err != nil {
			return err
		}
		rec, err := s.loadVersionRecord(txCtx, tenantID, prev.VersionID)
		if err != nil {
			if db.IsNoRows(err) {
				return themeErr(CodeThemeChecksumMismatch, 409, "previous theme version record is missing")
			}
			return err
		}
		if rec.ThemeID != prev.ThemeID || rec.Version != prev.Version || rec.Checksum != prev.Checksum {
			return themeErr(CodeThemeChecksumMismatch, 409, "previous theme version record mismatch")
		}
		prevFiles, err := s.loadVersionFiles(txCtx, tenantID, prev.ThemeKey, rec, prev.Checksum)
		if err != nil {
			return err
		}
		// 请求带 settings_data 覆盖时，按 previous 版本（即将成为 active）的 schema 深度校验；
		// 省略时恢复 previous 指针保存的快照（写指针时已校验，不再重复校验）。
		if len(override) > 0 {
			if err := validateVersionSettings(prevFiles, override); err != nil {
				return err
			}
		}

		restoredSettings := prev.SettingsData
		if len(bytes.TrimSpace(restoredSettings)) == 0 {
			restoredSettings = json.RawMessage(`{}`)
		}
		if len(override) > 0 {
			restoredSettings = override
		}
		if active != nil {
			if err := s.upsertPointer(txCtx, tenantID, "previous", active, active.UpdatedAt, derefStr(active.UpdatedBy)); err != nil {
				return err
			}
		} else {
			if _, err := q.Exec(txCtx, `DELETE FROM theme.theme_pointers WHERE tenant_id = $1::uuid AND slot = 'previous'`, tenantID); err != nil {
				return err
			}
		}
		restored := &ThemePointer{
			ThemeID: prev.ThemeID, ThemeKey: prev.ThemeKey, Version: prev.Version, VersionID: prev.VersionID,
			Checksum: prev.Checksum, SettingsData: restoredSettings,
		}
		if err := s.upsertPointer(txCtx, tenantID, "active", restored, s.now().UTC(), actorID); err != nil {
			return err
		}
		after := map[string]any{"theme_key": prev.ThemeKey, "version": prev.Version, "checksum": prev.Checksum}
		if active != nil {
			after["from_version"] = active.Version
			after["from_theme_key"] = active.ThemeKey
		} else {
			after["from_version"] = nil
		}
		if err := s.audit(txCtx, tenantID, actorID, ActionRolledBack, "theme", prev.ThemeID, requestID, ip, after); err != nil {
			return err
		}
		out, err = s.loadPointers(txCtx, tenantID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) activePointer(ctx context.Context, tenantID string) (*ThemePointer, error) {
	pointers, err := s.loadPointers(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	return pointers.Active, nil
}

func storageUnavailable(msg string) error {
	return themeErr(CodeThemeStorageUnavailable, 503, msg)
}

// PublicActive 组装当前租户 active 主题的公开响应。
func (s *Service) PublicActive(ctx context.Context) (*ActiveTheme, error) {
	if err := s.requireStore(); err != nil {
		return nil, err
	}
	tenantID := tenantIDFrom(ctx)
	pointer, err := s.activePointer(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if pointer == nil {
		return nil, themeErr(CodeThemeNotActive, 404, "theme is not active")
	}
	rec, err := s.loadVersionRecord(ctx, tenantID, pointer.VersionID)
	if err != nil {
		if db.IsNoRows(err) {
			return nil, storageUnavailable("theme version record is missing")
		}
		return nil, err
	}
	if rec.ThemeID != pointer.ThemeID || rec.Version != pointer.Version || rec.Checksum != pointer.Checksum {
		return nil, storageUnavailable("theme version record mismatch")
	}
	files, err := s.loadVersionFiles(ctx, tenantID, pointer.ThemeKey, rec, pointer.Checksum)
	if err != nil {
		if ae := apperr.As(err); ae != nil && ae.Code == CodeThemeChecksumMismatch {
			return nil, storageUnavailable("active theme content failed integrity check")
		}
		return nil, err
	}

	manifest := rec.Stored.Manifest
	if manifest == nil {
		return nil, storageUnavailable("active theme manifest is missing")
	}

	var settingsSchema any
	if raw, ok := files["config/settings_schema.json"]; ok {
		if err := json.Unmarshal(raw, &settingsSchema); err != nil {
			return nil, storageUnavailable("active theme settings_schema is invalid")
		}
	} else {
		return nil, storageUnavailable("active theme settings_schema is missing")
	}
	settingsData := pointer.SettingsData
	if len(bytes.TrimSpace(settingsData)) == 0 {
		settingsData = json.RawMessage(`{}`)
	}

	templates := make(map[string]any)
	locales := make(map[string]any)
	assets := make([]PublicAsset, 0)
	for rel, data := range files {
		switch {
		case strings.HasPrefix(rel, "templates/"):
			rest := strings.TrimPrefix(rel, "templates/")
			if strings.Contains(rest, "/") || !strings.HasSuffix(rest, ".json") {
				continue
			}
			name := strings.TrimSuffix(rest, ".json")
			var obj any
			if err := json.Unmarshal(data, &obj); err != nil {
				return nil, storageUnavailable("active theme template is invalid")
			}
			templates[name] = obj
		case strings.HasPrefix(rel, "locales/"):
			rest := strings.TrimPrefix(rel, "locales/")
			if strings.Contains(rest, "/") || !strings.HasSuffix(rest, ".json") {
				continue
			}
			code := strings.TrimSuffix(rest, ".json")
			if rest == "en.default.json" {
				code = "en"
			}
			var obj any
			if err := json.Unmarshal(data, &obj); err != nil {
				return nil, storageUnavailable("active theme locale is invalid")
			}
			locales[code] = obj
		case strings.HasPrefix(rel, "assets/"):
			assets = append(assets, PublicAsset{
				Path:      rel,
				SizeBytes: int64(len(data)),
				SHA256:    domain.SHA256Hex(data),
				URL:       "/api/v1/theme/active/assets/" + strings.TrimPrefix(rel, "assets/"),
			})
		}
	}
	sort.Slice(assets, func(i, j int) bool { return assets[i].Path < assets[j].Path })

	return &ActiveTheme{
		ThemeKey: pointer.ThemeKey, Version: pointer.Version, Checksum: pointer.Checksum,
		Manifest: manifest, SettingsSchema: settingsSchema, SettingsData: settingsData,
		Templates: templates, Locales: locales, Assets: assets,
	}, nil
}

// PublicAsset 读取当前租户 active 版本 assets/ 下的单个文件（校验路径白名单与内容摘要）。
func (s *Service) PublicAsset(ctx context.Context, relPath string) (*AssetContent, error) {
	if err := s.requireStore(); err != nil {
		return nil, err
	}
	notFound := apperr.NotFound("theme asset not found")
	if !domain.ValidateAssetRelPath(relPath) {
		return nil, notFound
	}
	tenantID := tenantIDFrom(ctx)
	pointer, err := s.activePointer(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if pointer == nil {
		return nil, notFound
	}
	rec, err := s.loadVersionRecord(ctx, tenantID, pointer.VersionID)
	if err != nil {
		if db.IsNoRows(err) {
			return nil, notFound
		}
		return nil, err
	}
	if rec.ThemeID != pointer.ThemeID || rec.Version != pointer.Version {
		return nil, notFound
	}
	fullRel := "assets/" + relPath
	var expected *domain.FileDigest
	for i := range rec.Stored.Files {
		if rec.Stored.Files[i].Path == fullRel {
			expected = &rec.Stored.Files[i]
			break
		}
	}
	if expected == nil {
		return nil, notFound
	}
	key := objstore.TenantPrefix(tenantID) + "themes/" + pointer.ThemeKey + "/" + pointer.Version + "/" + fullRel
	if err := objstore.ValidateKey(key); err != nil {
		return nil, notFound
	}
	rc, _, err := s.Store.Get(ctx, key)
	if err != nil {
		if errors.Is(err, objstore.ErrNotFound) {
			return nil, notFound
		}
		return nil, storageUnavailable("theme object storage is unavailable")
	}
	data, readErr := io.ReadAll(io.LimitReader(rc, expected.Size+1))
	_ = rc.Close()
	if readErr != nil {
		return nil, storageUnavailable("failed to read theme asset")
	}
	if int64(len(data)) != expected.Size || domain.SHA256Hex(data) != expected.SHA256 {
		return nil, storageUnavailable("theme asset failed integrity check")
	}
	return &AssetContent{
		Data: data, SHA256: expected.SHA256, ContentType: domain.AssetContentType(relPath),
	}, nil
}

func contentTypeForKey(rel string) string {
	if strings.HasSuffix(strings.ToLower(rel), ".json") {
		return "application/json; charset=utf-8"
	}
	if strings.HasPrefix(rel, "assets/") {
		return domain.AssetContentType(rel)
	}
	return "application/octet-stream"
}

func encodeTimeCursor(t time.Time, id string) string {
	raw := t.UTC().Format(time.RFC3339Nano) + "|" + id
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeTimeCursor(cursor string) (time.Time, string, error) {
	b, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return time.Time{}, "", err
	}
	parts := strings.Split(string(b), "|")
	if len(parts) != 2 {
		return time.Time{}, "", errors.New("malformed cursor")
	}
	t, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil {
		return time.Time{}, "", err
	}
	if !ids.Valid(parts[1]) {
		return time.Time{}, "", errors.New("malformed cursor id")
	}
	return t, strings.ToLower(parts[1]), nil
}
