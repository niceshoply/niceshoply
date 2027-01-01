package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"niceshoply/api/internal/extension/domain"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/audit"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/marketclient"
	"niceshoply/api/internal/platform/tenant"
)

const versionCols = `id::text, installation_id::text, plugin_id, version, manifest, runtime_type,
	coalesce(checksum, ''), signature_status, coalesce(signature_key_id::text, ''), source_type,
	coalesce(source_ref, ''), status, coalesce(created_by::text, ''), created_at`

const publisherKeyCols = `id::text, name, algorithm, public_key_pem, fingerprint, status,
	coalesce(created_by::text, ''), created_at, revoked_at`

// PackageService 扩展包管理与本地 Registry 应用服务（M2-05）。
// 所有包先完成来源/解包/Manifest/摘要/签名校验后才写入数据库。
// Market 为可选上游客户端（M5-03 / RFC-2027-008）：nil 或未配置时 market 来源返回 503 MARKET_UNAVAILABLE。
type PackageService struct {
	D             *db.DB
	Log           *slog.Logger
	Now           func() time.Time
	RegistryDir   string
	SourceRoots   []string
	AllowUnsigned bool
	Market        *marketclient.Client
}

// NewPackageService 创建扩展包管理服务。
func NewPackageService(d *db.DB, registryDir string, sourceRoots []string, allowUnsigned bool) *PackageService {
	return &PackageService{
		D: d, Log: slog.Default(), Now: time.Now,
		RegistryDir: strings.TrimSpace(registryDir), SourceRoots: sourceRoots, AllowUnsigned: allowUnsigned,
	}
}

func (s *PackageService) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *PackageService) logger() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

func (s *PackageService) audit(ctx context.Context, tenantID, actorID, action, resourceType, resourceID, requestID, ip string, after any) error {
	return audit.Write(ctx, s.D, audit.Entry{
		TenantID: tenantID, ActorType: audit.ActorAdmin, ActorID: actorID,
		Action: action, ResourceType: resourceType, ResourceID: resourceID,
		After: after, RequestID: requestID, IP: ip,
	})
}

func packageErr(code string, status int, msg string) error {
	return &apperr.Error{Code: code, Status: status, Message: msg}
}

func packageValidation(field, reason string) error {
	return apperr.Validation(field, reason)
}

// PackageVersion 扩展版本历史行。
type PackageVersion struct {
	ID              string
	InstallationID  string
	PluginID        string
	Version         string
	Manifest        json.RawMessage
	RuntimeType     string
	Checksum        string
	SignatureStatus string
	SignatureKeyID  string
	SourceType      string
	SourceRef       string
	Status          string
	CreatedBy       string
	CreatedAt       time.Time
}

// PublisherKey 发布者信任公钥。
type PublisherKey struct {
	ID           string
	Name         string
	Algorithm    string
	PublicKeyPEM string
	Fingerprint  string
	Status       string
	CreatedBy    string
	CreatedAt    time.Time
	RevokedAt    *time.Time
}

// PackageOutcome 安装/升级/回滚结果（installation 摘要 + 版本/校验信息）。
type PackageOutcome struct {
	Installation    *Installation
	Version         string
	Checksum        *string
	SignatureStatus string
	SignatureKeyID  *string
}

// PreparedPackage 已通过来源解析、安全解包、Manifest 与签名校验的包。
type PreparedPackage struct {
	Manifest        *domain.Manifest
	ManifestRaw     []byte
	ID              string
	Version         string
	RuntimeType     string
	ZipBytes        []byte
	Checksum        string
	SignatureStatus string
	SignatureKeyID  string
	SourceType      string
	SourceRef       string
}

func strPtr(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

func truncateSourceRef(s string) string {
	if len(s) <= domain.PackageMaxSourceRefLen {
		return s
	}
	return s[:domain.PackageMaxSourceRefLen]
}

type registryRelease struct {
	ID       string `json:"id"`
	Version  string `json:"version"`
	Runtime  string `json:"runtime"`
	Artifact string `json:"artifact"`
	Checksum string `json:"checksum"`
}

type registryIndex struct {
	Plugins []registryRelease `json:"plugins"`
}

type packageMetadata struct {
	ID       string `json:"id"`
	Version  string `json:"version"`
	Runtime  string `json:"runtime"`
	Artifact string `json:"artifact"`
	Checksum string `json:"checksum"`
}

func (s *PackageService) resolvePackage(ctx context.Context, req domain.PackageRequest) (*PreparedPackage, error) {
	if errs := domain.ValidatePackageRequest(req); len(errs) > 0 {
		return nil, errValidation("package request validation failed", errs)
	}
	if req.AllowUnsigned && !s.AllowUnsigned {
		return nil, packageErr(domain.CodeUnsignedNotAllowed, http.StatusBadRequest, "allow_unsigned is disabled on this server (EXTENSION_ALLOW_UNSIGNED=false)")
	}
	sourceType := strings.TrimSpace(req.SourceType)
	var zipBytes []byte
	var sourceRef string
	sigInput := req.Signature
	expectedID, expectedVersion := "", ""
	var err error
	switch sourceType {
	case domain.SourceTypeZipFile:
		resolved, err := domain.ResolveAllowedPath(req.Path, s.SourceRoots)
		if err != nil {
			return nil, packageErr(domain.CodePackageSourceInvalid, http.StatusBadRequest, "invalid zip_file path: "+err.Error())
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.Mode().IsRegular() {
			return nil, packageErr(domain.CodePackageSourceInvalid, http.StatusBadRequest, "zip_file path must be an existing regular file")
		}
		if info.Size() > domain.PackageMaxArchiveBytes {
			return nil, packageErr(domain.CodePackageInvalid, http.StatusBadRequest, "zip archive exceeds size limit")
		}
		zipBytes, err = os.ReadFile(resolved)
		if err != nil {
			return nil, packageErr(domain.CodePackageSourceInvalid, http.StatusBadRequest, "cannot read zip_file path")
		}
		sourceRef = resolved
	case domain.SourceTypeLocalDir:
		resolved, err := domain.ResolveAllowedPath(req.Path, s.SourceRoots)
		if err != nil {
			return nil, packageErr(domain.CodePackageSourceInvalid, http.StatusBadRequest, "invalid local_dir path: "+err.Error())
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.IsDir() {
			return nil, packageErr(domain.CodePackageSourceInvalid, http.StatusBadRequest, "local_dir path must be an existing directory")
		}
		zipBytes, err = domain.PackDirectory(resolved)
		if err != nil {
			return nil, packageErr(domain.CodePackageInvalid, http.StatusBadRequest, "package local_dir failed: "+err.Error())
		}
		sourceRef = resolved
	case domain.SourceTypeGit:
		zipBytes, sourceRef, err = s.prepareGit(ctx, req)
		if err != nil {
			return nil, err
		}
	case domain.SourceTypeRegistry:
		var regSig string
		zipBytes, regSig, sourceRef, expectedID, expectedVersion, err = s.resolveRegistry(req)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(sigInput) == "" {
			sigInput = regSig
		}
	case domain.SourceTypeMarket:
		// Market 在线来源（RFC-2027-008）：外部 HTTP 下载在这单次调用内完成（不写数据库）；
		// 请求体显式 signature 优先，否则使用 Market 版本元数据 signature（在下方统一按既有 Ed25519 策略校验）。
		var marketSig string
		zipBytes, marketSig, sourceRef, expectedID, expectedVersion, err = s.resolveMarket(ctx, req)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(sigInput) == "" {
			sigInput = marketSig
		}
	}
	return s.prepareFromZip(ctx, zipBytes, sourceType, sourceRef, sigInput, req.AllowUnsigned, expectedID, expectedVersion)
}

// resolveMarket 通过 Market Public API 解析并下载扩展制品：
//  1. GET /api/v1/listings/{id} 获取条目（须 type=plugin 且已发布）；
//  2. 目标版本：显式 market_version，或省略时取满足当前 NiceShoply 核心版本兼容范围的最高已发布版本；
//  3. GET /api/v1/listings/{id}/versions/{version} 获取版本元数据（checksum 与可选 signature）；
//  4. GET .../download 下载 ZIP（受 MARKET_MAX_ARTIFACT_BYTES 上限保护）；
//  5. 校验 X-Market-Checksum 响应头格式/实际字节 sha256/版本元数据 checksum 三者一致。
//
// 本方法只执行外部 HTTP 与内存校验，不写数据库；调用方（Install/Upgrade/Resolve）须确保不在数据库事务内调用。
func (s *PackageService) resolveMarket(ctx context.Context, req domain.PackageRequest) ([]byte, string, string, string, string, error) {
	if s.Market == nil || !s.Market.Configured() {
		return nil, "", "", "", "", apperr.MarketUnavailable("market is not configured (MARKET_BASE_URL)")
	}
	listingID := ids.Normalize(req.MarketListingID)
	detail, err := s.Market.GetListing(ctx, listingID)
	if err != nil {
		return nil, "", "", "", "", s.marketResolveError(err)
	}
	if detail.Type != "plugin" {
		return nil, "", "", "", "", apperr.MarketListingNotFound("market listing is not a plugin listing")
	}
	version := strings.TrimSpace(req.MarketVersion)
	if version == "" {
		v, ok := selectLatestCompatibleMarketVersion(detail.Versions)
		if !ok {
			return nil, "", "", "", "", apperr.MarketListingNotFound("market listing has no published version compatible with NiceShoply " + domain.CurrentCoreVersion)
		}
		version = v
	}
	meta, err := s.Market.GetVersion(ctx, listingID, version)
	if err != nil {
		return nil, "", "", "", "", s.marketResolveError(err)
	}
	if meta.PublishedAt == nil || strings.TrimSpace(*meta.PublishedAt) == "" {
		return nil, "", "", "", "", apperr.MarketListingNotFound("market version is not published")
	}
	artifact, err := s.Market.DownloadVersion(ctx, listingID, version)
	if err != nil {
		return nil, "", "", "", "", s.marketResolveError(err)
	}
	if err := marketclient.VerifyArtifact(artifact, meta.Checksum); err != nil {
		s.logger().Warn("extension_package_market_checksum_mismatch", "listing_id", listingID, "version", version, "error", err.Error())
		return nil, "", "", "", "", packageErr(domain.CodePackageChecksumMismatch, http.StatusBadRequest, "market artifact failed checksum verification")
	}
	sig := ""
	if meta.Signature != nil {
		sig = *meta.Signature
	}
	actual := domain.PackageChecksum(artifact.Bytes)
	sourceRef := listingID + "@" + version + "#" + actual
	return artifact.Bytes, sig, sourceRef, detail.Identifier, version, nil
}

// selectLatestCompatibleMarketVersion 在 Market 已发布版本中选取满足当前核心版本兼容范围的最高 SemVer
// （market_version 省略时的候选选择规则，与 Market 更新检查候选选择一致）。
func selectLatestCompatibleMarketVersion(versions []marketclient.ListingVersion) (string, bool) {
	best := ""
	for i := range versions {
		v := versions[i]
		if v.PublishedAt == nil || strings.TrimSpace(*v.PublishedAt) == "" {
			continue
		}
		if !domain.ValidSemVer(v.Version) || !domain.SatisfiesCurrentCoreRange(v.CompatRange) {
			continue
		}
		if best == "" {
			best = v.Version
			continue
		}
		if cmp, err := domain.CompareSemVer(v.Version, best); err == nil && cmp > 0 {
			best = v.Version
		}
	}
	return best, best != ""
}

// marketResolveError 将 Market 客户端错误映射为扩展包管理错误码（RFC-2027-008 §5）：
// 404/410 → 404 MARKET_LISTING_NOT_FOUND；制品超限 → 400 EXT_PACKAGE_INVALID；其余（未配置/不可达/超时/5xx/429/非预期响应）→ 503 MARKET_UNAVAILABLE。
func (s *PackageService) marketResolveError(err error) error {
	switch {
	case errors.Is(err, marketclient.ErrNotFound), errors.Is(err, marketclient.ErrGone):
		return apperr.MarketListingNotFound("market listing or version not found")
	case errors.Is(err, marketclient.ErrArtifactTooLarge):
		return packageErr(domain.CodePackageInvalid, http.StatusBadRequest, "market artifact exceeds size limit")
	default:
		s.logger().Warn("extension_package_market_unavailable", "error", err.Error())
		return apperr.MarketUnavailable("market is unavailable")
	}
}

func readRootManifest(extractDir string) ([]byte, error) {
	for _, name := range []string{"plugin.json", "manifest.json"} {
		p := filepath.Join(extractDir, name)
		info, err := os.Stat(p)
		if err == nil && info.Mode().IsRegular() {
			return os.ReadFile(p)
		}
	}
	return nil, fmt.Errorf("package must contain plugin.json (or manifest.json) at archive root")
}

func (s *PackageService) prepareFromZip(ctx context.Context, zipBytes []byte, sourceType, sourceRef, sigInput string, allowUnsigned bool, expectedID, expectedVersion string) (*PreparedPackage, error) {
	if len(zipBytes) == 0 {
		return nil, packageErr(domain.CodePackageInvalid, http.StatusBadRequest, "package archive is empty")
	}
	if len(zipBytes) > domain.PackageMaxArchiveBytes {
		return nil, packageErr(domain.CodePackageInvalid, http.StatusBadRequest, "package archive exceeds size limit")
	}
	tmpDir, err := os.MkdirTemp("", "niceshoply-ext-pkg-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	if err := domain.ExtractZipSafe(zipBytes, tmpDir); err != nil {
		return nil, packageErr(domain.CodePackageInvalid, http.StatusBadRequest, "unsafe or invalid package archive: "+err.Error())
	}
	manifestRaw, err := readRootManifest(tmpDir)
	if err != nil {
		return nil, packageErr(domain.CodePackageInvalid, http.StatusBadRequest, err.Error())
	}
	m, verrs := domain.ValidateManifest(manifestRaw)
	if len(verrs) > 0 {
		return nil, errValidation("manifest validation failed", verrs)
	}
	if expectedID != "" {
		if m.ID != expectedID || (expectedVersion != "" && m.Version != expectedVersion) {
			return nil, packageErr(domain.CodePackageInvalid, http.StatusBadRequest, "manifest id/version does not match source metadata")
		}
	}
	checksum := domain.PackageChecksum(zipBytes)
	sigStatus, keyID, err := s.verifyPackageSignature(ctx, checksum, zipBytes, m.Runtime.Type, sigInput, allowUnsigned)
	if err != nil {
		return nil, err
	}
	return &PreparedPackage{
		Manifest: m, ManifestRaw: append([]byte(nil), manifestRaw...),
		ID: m.ID, Version: m.Version, RuntimeType: m.Runtime.Type,
		ZipBytes: zipBytes, Checksum: checksum,
		SignatureStatus: sigStatus, SignatureKeyID: keyID,
		SourceType: sourceType, SourceRef: truncateSourceRef(sourceRef),
	}, nil
}

func (s *PackageService) verifyPackageSignature(ctx context.Context, checksum string, zipBytes []byte, runtimeType, sigInput string, allowUnsigned bool) (string, string, error) {
	tenantID := tenant.FromContext(ctx)
	if strings.TrimSpace(sigInput) != "" {
		sig, err := domain.ParsePackageSignature(sigInput, checksum)
		if err != nil {
			return "", "", packageErr(domain.CodeSignatureInvalid, http.StatusUnprocessableEntity, "invalid package signature: "+err.Error())
		}
		rows, err := s.D.Q(ctx).Query(ctx, `SELECT id::text, public_key_pem FROM extension.publisher_keys WHERE tenant_id = $1::uuid AND status = 'active' ORDER BY created_at, id`, tenantID)
		if err != nil {
			return "", "", err
		}
		defer rows.Close()
		for rows.Next() {
			var keyID, pemText string
			if err := rows.Scan(&keyID, &pemText); err != nil {
				return "", "", err
			}
			pub, _, _, perr := domain.ParsePublisherKeyPEM(pemText)
			if perr != nil {
				continue
			}
			if domain.VerifyPackageSignature(sig, zipBytes, pub) == nil {
				return domain.SignatureStatusVerified, keyID, nil
			}
		}
		if err := rows.Err(); err != nil {
			return "", "", err
		}
		return "", "", packageErr(domain.CodeSignatureInvalid, http.StatusUnprocessableEntity, "package signature does not match any active publisher key")
	}
	if runtimeType == "remote" {
		return domain.SignatureStatusNotRequired, "", nil
	}
	if allowUnsigned {
		if !s.AllowUnsigned {
			return "", "", packageErr(domain.CodeUnsignedNotAllowed, http.StatusBadRequest, "allow_unsigned is disabled on this server")
		}
		return domain.SignatureStatusUnsigned, "", nil
	}
	return "", "", packageErr(domain.CodeSignatureRequired, http.StatusUnprocessableEntity, "sidecar/wasm packages require a valid Ed25519 signature")
}

func (s *PackageService) resolveRegistry(req domain.PackageRequest) ([]byte, string, string, string, string, error) {
	dir := strings.TrimSpace(s.RegistryDir)
	if dir == "" {
		return nil, "", "", "", "", packageErr(domain.CodePackageSourceUnavailable, http.StatusServiceUnavailable, "extension registry is not configured (EXTENSION_REGISTRY_DIR)")
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, "", "", "", "", packageErr(domain.CodePackageSourceUnavailable, http.StatusServiceUnavailable, "invalid extension registry directory")
	}
	indexData, err := os.ReadFile(filepath.Join(absDir, "index.json"))
	if err != nil {
		return nil, "", "", "", "", packageErr(domain.CodePackageSourceUnavailable, http.StatusServiceUnavailable, "extension registry index is unavailable")
	}
	var idx registryIndex
	if err := json.Unmarshal(indexData, &idx); err != nil {
		return nil, "", "", "", "", packageErr(domain.CodePackageSourceUnavailable, http.StatusServiceUnavailable, "extension registry index is malformed")
	}
	id := strings.TrimSpace(req.ID)
	var candidates []registryRelease
	for _, r := range idx.Plugins {
		if r.ID == id {
			candidates = append(candidates, r)
		}
	}
	if len(candidates) == 0 {
		return nil, "", "", "", "", packageErr(domain.CodePackageNotFound, http.StatusNotFound, "extension not found in registry: "+id)
	}
	var selected *registryRelease
	if v := strings.TrimSpace(req.Version); v != "" {
		for i := range candidates {
			if candidates[i].Version == v {
				selected = &candidates[i]
				break
			}
		}
	} else {
		for i := range candidates {
			if selected == nil {
				selected = &candidates[i]
				continue
			}
			cmp, err := domain.CompareSemVer(candidates[i].Version, selected.Version)
			if err == nil && cmp > 0 {
				selected = &candidates[i]
			}
		}
	}
	if selected == nil {
		return nil, "", "", "", "", packageErr(domain.CodePackageNotFound, http.StatusNotFound, "extension version not found in registry")
	}
	artifact := selected.Artifact
	if artifact == "" || filepath.Base(artifact) != artifact || strings.ContainsAny(artifact, `/\`) || artifact == "." || artifact == ".." {
		return nil, "", "", "", "", packageErr(domain.CodePackageInvalid, http.StatusBadRequest, "invalid registry artifact name")
	}
	zipPath := filepath.Join(absDir, artifact)
	zipBytes, err := os.ReadFile(zipPath)
	if err != nil {
		return nil, "", "", "", "", packageErr(domain.CodePackageSourceUnavailable, http.StatusServiceUnavailable, "registry artifact is unavailable")
	}
	actual := domain.PackageChecksum(zipBytes)
	if selected.Checksum == "" || selected.Checksum != actual {
		return nil, "", "", "", "", packageErr(domain.CodePackageChecksumMismatch, http.StatusBadRequest, "registry checksum does not match artifact")
	}
	metaPath := strings.TrimSuffix(zipPath, filepath.Ext(zipPath)) + ".manifest.json"
	metaData, err := os.ReadFile(metaPath)
	if err != nil {
		return nil, "", "", "", "", packageErr(domain.CodePackageSourceUnavailable, http.StatusServiceUnavailable, "registry metadata is unavailable")
	}
	var meta packageMetadata
	if err := json.Unmarshal(metaData, &meta); err != nil {
		return nil, "", "", "", "", packageErr(domain.CodePackageInvalid, http.StatusBadRequest, "registry metadata is malformed")
	}
	if meta.ID != selected.ID || meta.Version != selected.Version || meta.Checksum != actual || (meta.Runtime != "" && selected.Runtime != "" && meta.Runtime != selected.Runtime) {
		return nil, "", "", "", "", packageErr(domain.CodePackageInvalid, http.StatusBadRequest, "registry metadata does not match index/artifact")
	}
	var sigText string
	if data, err := os.ReadFile(zipPath + ".sig"); err == nil {
		sigText = string(data)
	} else if !os.IsNotExist(err) {
		return nil, "", "", "", "", packageErr(domain.CodePackageSourceUnavailable, http.StatusServiceUnavailable, "registry signature is unreadable")
	}
	return zipBytes, sigText, truncateSourceRef(selected.ID + "@" + selected.Version), selected.ID, selected.Version, nil
}

func (s *PackageService) prepareGit(ctx context.Context, req domain.PackageRequest) ([]byte, string, error) {
	rawURL := strings.TrimSpace(req.URL)
	cloneURL := rawURL
	if domain.GitURLIsLocal(rawURL) {
		local, err := domain.GitLocalPath(rawURL)
		if err != nil {
			return nil, "", packageErr(domain.CodePackageSourceInvalid, http.StatusBadRequest, err.Error())
		}
		resolved, err := domain.ResolveAllowedPath(local, s.SourceRoots)
		if err != nil {
			return nil, "", packageErr(domain.CodePackageSourceInvalid, http.StatusBadRequest, "invalid local git path: "+err.Error())
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.IsDir() {
			return nil, "", packageErr(domain.CodePackageSourceInvalid, http.StatusBadRequest, "local git path must be an existing directory")
		}
		cloneURL = resolved
	}
	if _, err := exec.LookPath("git"); err != nil {
		s.logger().Warn("extension_package_git_unavailable", "error", err.Error())
		return nil, "", packageErr(domain.CodePackageSourceUnavailable, http.StatusServiceUnavailable, "git executable is unavailable")
	}
	tmpDir, err := os.MkdirTemp("", "niceshoply-ext-git-*")
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	cloneDir := filepath.Join(tmpDir, "repo")
	timeoutCtx, cancel := context.WithTimeout(ctx, domain.GitCloneTimeout)
	defer cancel()
	args := []string{"clone", "--depth", "1"}
	if ref := strings.TrimSpace(req.Ref); ref != "" {
		args = append(args, "--branch", ref)
	}
	args = append(args, cloneURL, cloneDir)
	cmd := exec.CommandContext(timeoutCtx, "git", args...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	output, runErr := cmd.CombinedOutput()
	if runErr != nil {
		summary := strings.ReplaceAll(string(output), "\n", " ")
		if len(summary) > 300 {
			summary = summary[:300]
		}
		s.logger().Warn("extension_package_git_clone_failed", "ref", strings.TrimSpace(req.Ref), "error", runErr.Error(), "output", summary)
		if timeoutCtx.Err() != nil {
			return nil, "", packageErr(domain.CodePackageSourceUnavailable, http.StatusServiceUnavailable, "git clone timed out")
		}
		return nil, "", packageErr(domain.CodePackageSourceUnavailable, http.StatusServiceUnavailable, "git clone failed")
	}
	targetDir := cloneDir
	if sub := strings.TrimSpace(req.Subdir); sub != "" {
		if err := domain.ValidateSubdir(sub); err != nil {
			return nil, "", packageErr(domain.CodePackageSourceInvalid, http.StatusBadRequest, "invalid subdir: "+err.Error())
		}
		candidate := filepath.Join(cloneDir, filepath.FromSlash(sub))
		resolved, err := domain.ResolveAllowedPath(candidate, []string{cloneDir})
		if err != nil {
			return nil, "", packageErr(domain.CodePackageSourceInvalid, http.StatusBadRequest, "subdir escapes cloned repository")
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.IsDir() {
			return nil, "", packageErr(domain.CodePackageSourceInvalid, http.StatusBadRequest, "subdir does not exist in cloned repository")
		}
		targetDir = resolved
	}
	zipBytes, err := domain.PackDirectory(targetDir)
	if err != nil {
		return nil, "", packageErr(domain.CodePackageInvalid, http.StatusBadRequest, "package git source failed: "+err.Error())
	}
	ref := strings.TrimSpace(req.Ref)
	sub := strings.TrimSpace(req.Subdir)
	refDesc := rawURL
	if ref != "" {
		refDesc += "@" + ref
	}
	if sub != "" {
		refDesc += "#" + sub
	}
	return zipBytes, truncateSourceRef(refDesc), nil
}

func normalizeGranted(caps, granted []string, provided bool) ([]string, error) {
	if !provided {
		return append([]string(nil), caps...), nil
	}
	g := uniqueStrings(granted)
	if len(g) == 0 {
		return nil, packageValidation("granted_capabilities", "must not be empty")
	}
	if missing, ok := domain.ScopesSubset(g, caps); !ok {
		return nil, packageValidation("granted_capabilities", "not declared in manifest capabilities: "+missing)
	}
	return g, nil
}

func intersectionStrings(a, b []string) []string {
	out := make([]string, 0, len(a))
	for _, x := range a {
		if domain.HasScope(b, x) {
			out = append(out, x)
		}
	}
	return uniqueStrings(out)
}

func insertVersionRow(ctx context.Context, q db.Querier, tenantID, installationID string, p *PreparedPackage, status, actorID string) error {
	_, err := q.Exec(ctx, `
		INSERT INTO extension.installation_versions
			(tenant_id, id, installation_id, plugin_id, version, manifest, runtime_type, checksum,
			 signature_status, signature_key_id, source_type, source_ref, status, created_by, created_at)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6::jsonb, $7, $8, $9, $10::uuid, $11, $12, $13, $14::uuid, clock_timestamp())`,
		tenantID, ids.New(), installationID, p.ID, p.Version, string(p.ManifestRaw), p.RuntimeType,
		p.Checksum, p.SignatureStatus, nullableUUID(p.SignatureKeyID), p.SourceType, p.SourceRef, status, nullableUUID(actorID))
	return err
}

func insertSnapshotVersion(ctx context.Context, q db.Querier, tenantID string, inst *Installation, status string) error {
	var createdBy any
	if inst.InstalledBy != "" {
		createdBy = nullableUUID(inst.InstalledBy)
	}
	_, err := q.Exec(ctx, `
		INSERT INTO extension.installation_versions
			(tenant_id, id, installation_id, plugin_id, version, manifest, runtime_type, checksum,
			 signature_status, signature_key_id, source_type, source_ref, status, created_by, created_at)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6::jsonb, $7, NULL, 'none', NULL, 'manifest', $8, $9, $10::uuid, clock_timestamp())`,
		tenantID, ids.New(), inst.ID, inst.PluginID, inst.Version, string(inst.Manifest), inst.RuntimeType,
		inst.Source, status, createdBy)
	return err
}

func (s *PackageService) auditUnsigned(ctx context.Context, tenantID, instID, operation, actorID, requestID, ip string, p *PreparedPackage) error {
	s.logger().Warn("extension_unsigned_package_accepted",
		"tenant_id", tenantID, "installation_id", instID, "plugin_id", p.ID,
		"version", p.Version, "runtime_type", p.RuntimeType, "operation", operation,
		"risk", "unsigned sidecar/wasm package accepted via explicit administrator override",
	)
	return s.audit(ctx, tenantID, actorID, "extension.package.unsigned_installed", "extension", instID, requestID, ip, map[string]any{
		"plugin_id": p.ID, "version": p.Version, "runtime_type": p.RuntimeType,
		"checksum": p.Checksum, "source_type": p.SourceType, "operation": operation,
		"risk": "unsigned sidecar/wasm package accepted via explicit allow_unsigned override",
	})
}

func (s *PackageService) installPrepared(ctx context.Context, p *PreparedPackage, granted []string, grantedProvided bool, actorID, requestID, ip string) (*PackageOutcome, error) {
	tenantID := tenant.FromContext(ctx)
	caps := uniqueStrings(p.Manifest.Capabilities)
	finalGranted, err := normalizeGranted(caps, granted, grantedProvided)
	if err != nil {
		return nil, err
	}
	manifestRaw := string(p.ManifestRaw)
	disposition := p.Manifest.EffectiveDisposition()
	source := "package:" + p.SourceType
	var out *PackageOutcome
	err = s.D.InTx(ctx, func(ctx context.Context) error {
		q := s.D.Q(ctx)
		var existingID, existingStatus, existingVersion string
		err := q.QueryRow(ctx, `SELECT id::text, status, version FROM extension.installations WHERE tenant_id = $1::uuid AND plugin_id = $2 FOR UPDATE`, tenantID, p.ID).Scan(&existingID, &existingStatus, &existingVersion)
		reinstalled := false
		var inst *Installation
		switch {
		case err == nil:
			if existingStatus != domain.StatusUninstalled {
				if existingVersion == p.Version {
					return apperr.New(apperr.CodeConflictDuplicate, fmt.Sprintf("extension package %s@%s is already installed", p.ID, p.Version))
				}
				return apperr.New(apperr.CodeConflictState, fmt.Sprintf("extension %s version %s is already installed; use upgrade endpoint", p.ID, existingVersion))
			}
			reinstalled = true
			for _, sql := range []string{
				`DELETE FROM extension.kv_entries WHERE tenant_id = $1::uuid AND installation_id = $2::uuid`,
				`DELETE FROM extension.records WHERE tenant_id = $1::uuid AND installation_id = $2::uuid`,
				`DELETE FROM extension.oauth_codes WHERE tenant_id = $1::uuid AND installation_id = $2::uuid`,
				`DELETE FROM extension.tokens WHERE tenant_id = $1::uuid AND installation_id = $2::uuid`,
			} {
				if _, err := q.Exec(ctx, sql, tenantID, existingID); err != nil {
					return err
				}
			}
			if _, err := q.Exec(ctx, `UPDATE extension.installation_versions SET status = 'archived' WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND status IN ('active', 'previous')`, tenantID, existingID); err != nil {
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
				tenantID, existingID, p.Manifest.Name, p.Version, p.RuntimeType, manifestRaw,
				mustJSON(caps), mustJSON(finalGranted), disposition, source, nullableUUID(actorID))
			inst, err = scanInstallation(row)
			if err != nil {
				return err
			}
		case db.IsNoRows(err):
			row := q.QueryRow(ctx, `
				INSERT INTO extension.installations (tenant_id, id, plugin_id, name, version, runtime_type, status,
					manifest, capabilities, granted_capabilities, data_disposition, source, installed_by)
				VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, 'installed', $7::jsonb, $8::jsonb, $9::jsonb, $10, $11, $12::uuid)
				RETURNING `+installationCols,
				tenantID, ids.New(), p.ID, p.Manifest.Name, p.Version, p.RuntimeType, manifestRaw,
				mustJSON(caps), mustJSON(finalGranted), disposition, source, nullableUUID(actorID))
			inst, err = scanInstallation(row)
			if err != nil {
				return db.MapUniqueErr(err, "extension already installed: "+p.ID)
			}
		default:
			return err
		}
		if err := insertVersionRow(ctx, q, tenantID, inst.ID, p, domain.VersionStatusActive, actorID); err != nil {
			return err
		}
		if err := s.audit(ctx, tenantID, actorID, "extension.package.installed", "extension", inst.ID, requestID, ip, map[string]any{
			"plugin_id": p.ID, "version": p.Version, "runtime_type": p.RuntimeType,
			"capabilities": caps, "granted_capabilities": finalGranted, "source_type": p.SourceType,
			"source_ref": p.SourceRef, "checksum": p.Checksum, "signature_status": p.SignatureStatus,
			"signature_key_id": p.SignatureKeyID, "reinstalled": reinstalled,
		}); err != nil {
			return err
		}
		if p.SignatureStatus == domain.SignatureStatusUnsigned {
			if err := s.auditUnsigned(ctx, tenantID, inst.ID, "install", actorID, requestID, ip, p); err != nil {
				return err
			}
		}
		out = &PackageOutcome{
			Installation: inst, Version: p.Version, Checksum: strPtr(p.Checksum),
			SignatureStatus: p.SignatureStatus, SignatureKeyID: strPtr(p.SignatureKeyID),
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Install 从本地目录/ZIP/Git/Registry/Market 安装扩展包。
func (s *PackageService) Install(ctx context.Context, req domain.PackageRequest, actorID, requestID, ip string) (*PackageOutcome, error) {
	prepared, err := s.resolvePackage(ctx, req)
	if err != nil {
		return nil, err
	}
	return s.installPrepared(ctx, prepared, req.GrantedCapabilities, req.GrantedProvided, actorID, requestID, ip)
}

// Resolve 解析并校验包来源（含 market 的外部 HTTP 下载与 checksum 校验），返回 PreparedPackage，不写数据库。
// HTTP 处理器可在幂等事务外先调用 Resolve（market 来源），再在事务内调用 InstallPrepared/UpgradePrepared，
// 保证数据库事务内不执行外部 HTTP（RFC-2027-008 §4.8.1 / 平台硬约束）。
func (s *PackageService) Resolve(ctx context.Context, req domain.PackageRequest) (*PreparedPackage, error) {
	return s.resolvePackage(ctx, req)
}

// InstallPrepared 使用已通过 Resolve 的包执行安装写入（与 Install 相同的写入逻辑）。
func (s *PackageService) InstallPrepared(ctx context.Context, prepared *PreparedPackage, granted []string, grantedProvided bool, actorID, requestID, ip string) (*PackageOutcome, error) {
	return s.installPrepared(ctx, prepared, granted, grantedProvided, actorID, requestID, ip)
}

// UpgradePrepared 使用已通过 Resolve 的包升级已有安装（与 Upgrade 相同的写入逻辑）。
func (s *PackageService) UpgradePrepared(ctx context.Context, installationID string, prepared *PreparedPackage, granted []string, grantedProvided bool, actorID, requestID, ip string) (*PackageOutcome, error) {
	return s.upgradePrepared(ctx, installationID, prepared, granted, grantedProvided, actorID, requestID, ip)
}

// InstallUploadedZip 安装后台上传的 ZIP 包（source_type 记录为 zip_file，source_ref=upload:<checksum>）。
func (s *PackageService) InstallUploadedZip(ctx context.Context, zipBytes []byte, signature string, allowUnsigned bool, granted []string, grantedProvided bool, actorID, requestID, ip string) (*PackageOutcome, error) {
	if allowUnsigned && !s.AllowUnsigned {
		return nil, packageErr(domain.CodeUnsignedNotAllowed, http.StatusBadRequest, "allow_unsigned is disabled on this server (EXTENSION_ALLOW_UNSIGNED=false)")
	}
	if len(signature) > domain.PackageMaxSignatureLen {
		return nil, packageValidation("signature", fmt.Sprintf("must be at most %d bytes", domain.PackageMaxSignatureLen))
	}
	prepared, err := s.prepareFromZip(ctx, zipBytes, domain.SourceTypeUploadRef, "upload:"+domain.PackageChecksum(zipBytes), signature, allowUnsigned, "", "")
	if err != nil {
		return nil, err
	}
	return s.installPrepared(ctx, prepared, granted, grantedProvided, actorID, requestID, ip)
}

// Upgrade 升级已有安装：校验通过后原子更新 installation、版本历史、授权与令牌。
func (s *PackageService) Upgrade(ctx context.Context, installationID string, req domain.PackageRequest, actorID, requestID, ip string) (*PackageOutcome, error) {
	prepared, err := s.resolvePackage(ctx, req)
	if err != nil {
		return nil, err
	}
	return s.upgradePrepared(ctx, installationID, prepared, req.GrantedCapabilities, req.GrantedProvided, actorID, requestID, ip)
}

func (s *PackageService) upgradePrepared(ctx context.Context, installationID string, prepared *PreparedPackage, granted []string, grantedProvided bool, actorID, requestID, ip string) (*PackageOutcome, error) {
	tenantID := tenant.FromContext(ctx)
	caps := uniqueStrings(prepared.Manifest.Capabilities)
	var out *PackageOutcome
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		q := s.D.Q(ctx)
		inst, err := scanInstallation(q.QueryRow(ctx, `SELECT `+installationCols+` FROM extension.installations WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, installationID))
		if err != nil {
			if db.IsNoRows(err) {
				return apperr.NotFound("extension installation not found")
			}
			return err
		}
		if inst.Status == domain.StatusUninstalled {
			return apperr.New(apperr.CodeConflictState, "cannot upgrade an uninstalled extension")
		}
		if inst.Status != domain.StatusInstalled && inst.Status != domain.StatusEnabled && inst.Status != domain.StatusDisabled {
			return apperr.New(apperr.CodeConflictState, fmt.Sprintf("cannot upgrade extension in status %s", inst.Status))
		}
		if prepared.ID != inst.PluginID {
			return packageValidation("plugin_id", fmt.Sprintf("package plugin_id %s does not match installation plugin_id %s", prepared.ID, inst.PluginID))
		}
		cmp, err := domain.CompareSemVer(prepared.Version, inst.Version)
		if err != nil {
			return packageValidation("version", err.Error())
		}
		if cmp == 0 {
			return apperr.New(apperr.CodeConflictDuplicate, fmt.Sprintf("extension package %s@%s is already installed", prepared.ID, prepared.Version))
		}
		if cmp < 0 {
			return packageValidation("version", fmt.Sprintf("upgrade version %s must be greater than current version %s", prepared.Version, inst.Version))
		}
		oldGranted := uniqueStrings(inst.GrantedCapabilities)
		oldStatus := inst.Status
		var newGranted []string
		newStatus := oldStatus
		explicitGrant := grantedProvided
		if explicitGrant {
			newGranted, err = normalizeGranted(caps, granted, true)
			if err != nil {
				return err
			}
		} else if _, ok := domain.ScopesSubset(caps, oldGranted); ok {
			newGranted = append([]string(nil), oldGranted...)
		} else {
			newGranted = intersectionStrings(oldGranted, caps)
			newStatus = domain.StatusInstalled
		}
		if _, err := q.Exec(ctx, `UPDATE extension.installation_versions SET status = 'archived' WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND status = 'previous'`, tenantID, inst.ID); err != nil {
			return err
		}
		tagActive, err := q.Exec(ctx, `UPDATE extension.installation_versions SET status = 'previous' WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND status = 'active'`, tenantID, inst.ID)
		if err != nil {
			return err
		}
		if tagActive.RowsAffected() == 0 {
			if err := insertSnapshotVersion(ctx, q, tenantID, inst, domain.VersionStatusPrevious); err != nil {
				return err
			}
		}
		if err := insertVersionRow(ctx, q, tenantID, inst.ID, prepared, domain.VersionStatusActive, actorID); err != nil {
			return err
		}
		row := q.QueryRow(ctx, `
			UPDATE extension.installations SET
				name = $3, version = $4, runtime_type = $5, manifest = $6::jsonb,
				capabilities = $7::jsonb, granted_capabilities = $8::jsonb, data_disposition = $9,
				source = $10, status = $11, updated_at = now(),
				enabled_at = CASE WHEN $11 = 'installed' THEN NULL ELSE enabled_at END,
				disabled_at = CASE WHEN $11 = 'installed' THEN NULL ELSE disabled_at END
			WHERE tenant_id = $1::uuid AND id = $2::uuid
			RETURNING `+installationCols,
			tenantID, inst.ID, prepared.Manifest.Name, prepared.Version, prepared.RuntimeType, string(prepared.ManifestRaw),
			mustJSON(caps), mustJSON(newGranted), prepared.Manifest.EffectiveDisposition(), "package:"+prepared.SourceType, newStatus)
		updated, err := scanInstallation(row)
		if err != nil {
			return err
		}
		tagTokens, err := q.Exec(ctx, `UPDATE extension.tokens SET revoked_at = now() WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND revoked_at IS NULL`, tenantID, inst.ID)
		if err != nil {
			return err
		}
		// 与 installation/令牌更新同一事务内同步 Webhook 订阅与 Admin Slot / Theme Block session：
		// enabled 按新 manifest 重建/更新/停用订阅并轮换 secret；installed/disabled 则停用订阅、取消未完成投递并撤销两类 session。
		webhookSynced, deactivatedWebhooks, cancelledDeliveries, revokedSlotSessions, revokedThemeBlockSessions, err := s.syncPackageWebhookStateTx(ctx, q, tenantID, updated)
		if err != nil {
			return err
		}
		if err := s.audit(ctx, tenantID, actorID, "extension.upgraded", "extension", inst.ID, requestID, ip, map[string]any{
			"plugin_id": inst.PluginID, "from_version": inst.Version, "to_version": prepared.Version,
			"runtime_type": prepared.RuntimeType, "checksum": prepared.Checksum, "signature_status": prepared.SignatureStatus,
			"signature_key_id": prepared.SignatureKeyID, "source_type": prepared.SourceType, "source_ref": prepared.SourceRef,
			"from_status": oldStatus, "to_status": updated.Status, "granted_capabilities": newGranted,
			"granted_explicit": explicitGrant, "revoked_tokens": tagTokens.RowsAffected(),
			"webhook_subscriptions": webhookSynced, "deactivated_webhooks": deactivatedWebhooks,
			"cancelled_deliveries": cancelledDeliveries, "revoked_slot_sessions": revokedSlotSessions,
			"revoked_theme_block_sessions": revokedThemeBlockSessions,
		}); err != nil {
			return err
		}
		if prepared.SignatureStatus == domain.SignatureStatusUnsigned {
			if err := s.auditUnsigned(ctx, tenantID, inst.ID, "upgrade", actorID, requestID, ip, prepared); err != nil {
				return err
			}
		}
		out = &PackageOutcome{
			Installation: updated, Version: prepared.Version, Checksum: strPtr(prepared.Checksum),
			SignatureStatus: prepared.SignatureStatus, SignatureKeyID: strPtr(prepared.SignatureKeyID),
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Rollback 回滚到最近 previous 版本；active 与 previous 交换（连续 rollback 可交替）；撤销全部令牌。
func (s *PackageService) Rollback(ctx context.Context, installationID string, granted []string, grantedProvided bool, actorID, requestID, ip string) (*PackageOutcome, error) {
	tenantID := tenant.FromContext(ctx)
	var out *PackageOutcome
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		q := s.D.Q(ctx)
		inst, err := scanInstallation(q.QueryRow(ctx, `SELECT `+installationCols+` FROM extension.installations WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, installationID))
		if err != nil {
			if db.IsNoRows(err) {
				return apperr.NotFound("extension installation not found")
			}
			return err
		}
		if inst.Status == domain.StatusUninstalled {
			return apperr.New(apperr.CodeConflictState, "cannot rollback an uninstalled extension")
		}
		if inst.Status != domain.StatusInstalled && inst.Status != domain.StatusEnabled && inst.Status != domain.StatusDisabled {
			return apperr.New(apperr.CodeConflictState, fmt.Sprintf("cannot rollback extension in status %s", inst.Status))
		}
		target, err := scanVersion(q.QueryRow(ctx, `SELECT `+versionCols+` FROM extension.installation_versions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND status = 'previous' ORDER BY created_at DESC, id DESC LIMIT 1 FOR UPDATE`, tenantID, inst.ID))
		if err != nil {
			if db.IsNoRows(err) {
				return packageErr(domain.CodeConflictNoPrevious, http.StatusConflict, "no previous version to roll back to")
			}
			return err
		}
		var m domain.Manifest
		if err := json.Unmarshal(target.Manifest, &m); err != nil {
			return fmt.Errorf("parse previous version manifest: %w", err)
		}
		caps := uniqueStrings(m.Capabilities)
		oldGranted := uniqueStrings(inst.GrantedCapabilities)
		oldStatus := inst.Status
		var newGranted []string
		newStatus := oldStatus
		explicitGrant := grantedProvided
		if explicitGrant {
			newGranted, err = normalizeGranted(caps, granted, true)
			if err != nil {
				return err
			}
		} else {
			newGranted = intersectionStrings(oldGranted, caps)
			if _, ok := domain.ScopesSubset(caps, oldGranted); !ok {
				newStatus = domain.StatusInstalled
			}
		}
		if _, err := q.Exec(ctx, `UPDATE extension.installation_versions SET status = 'archived' WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND status = 'previous' AND id <> $3::uuid`, tenantID, inst.ID, target.ID); err != nil {
			return err
		}
		if _, err := q.Exec(ctx, `UPDATE extension.installation_versions SET status = 'previous' WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND status = 'active'`, tenantID, inst.ID); err != nil {
			return err
		}
		if _, err := q.Exec(ctx, `UPDATE extension.installation_versions SET status = 'active' WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, target.ID); err != nil {
			return err
		}
		source := "package:" + target.SourceType
		if target.SourceType == domain.SourceTypeManifest {
			source = "manifest"
		}
		row := q.QueryRow(ctx, `
			UPDATE extension.installations SET
				name = $3, version = $4, runtime_type = $5, manifest = $6::jsonb,
				capabilities = $7::jsonb, granted_capabilities = $8::jsonb, data_disposition = $9,
				source = $10, status = $11, updated_at = now(),
				enabled_at = CASE WHEN $11 = 'installed' THEN NULL ELSE enabled_at END,
				disabled_at = CASE WHEN $11 = 'installed' THEN NULL ELSE disabled_at END
			WHERE tenant_id = $1::uuid AND id = $2::uuid
			RETURNING `+installationCols,
			tenantID, inst.ID, m.Name, target.Version, target.RuntimeType, string(target.Manifest),
			mustJSON(caps), mustJSON(newGranted), m.EffectiveDisposition(), source, newStatus)
		updated, err := scanInstallation(row)
		if err != nil {
			return err
		}
		tagTokens, err := q.Exec(ctx, `UPDATE extension.tokens SET revoked_at = now() WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND revoked_at IS NULL`, tenantID, inst.ID)
		if err != nil {
			return err
		}
		// 与 installation/令牌恢复同一事务内同步 Webhook 订阅与 Admin Slot / Theme Block session：
		// 目标状态 enabled 按目标 manifest 重建/更新/停用订阅并轮换 secret；installed/disabled 则停用订阅、取消未完成投递并撤销两类 session。
		webhookSynced, deactivatedWebhooks, cancelledDeliveries, revokedSlotSessions, revokedThemeBlockSessions, err := s.syncPackageWebhookStateTx(ctx, q, tenantID, updated)
		if err != nil {
			return err
		}
		if err := s.audit(ctx, tenantID, actorID, "extension.rolled_back", "extension", inst.ID, requestID, ip, map[string]any{
			"plugin_id": inst.PluginID, "from_version": inst.Version, "to_version": target.Version,
			"checksum": target.Checksum, "signature_status": target.SignatureStatus,
			"signature_key_id": target.SignatureKeyID, "source_type": target.SourceType,
			"from_status": oldStatus, "to_status": updated.Status, "granted_capabilities": newGranted,
			"granted_explicit": explicitGrant, "revoked_tokens": tagTokens.RowsAffected(),
			"webhook_subscriptions": webhookSynced, "deactivated_webhooks": deactivatedWebhooks,
			"cancelled_deliveries": cancelledDeliveries, "revoked_slot_sessions": revokedSlotSessions,
			"revoked_theme_block_sessions": revokedThemeBlockSessions,
		}); err != nil {
			return err
		}
		out = &PackageOutcome{
			Installation: updated, Version: target.Version, Checksum: strPtr(target.Checksum),
			SignatureStatus: target.SignatureStatus, SignatureKeyID: strPtr(target.SignatureKeyID),
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// syncPackageWebhookStateTx 在升级/回滚事务内根据 installation 的目标状态同步扩展 Webhook 订阅、
// Admin Slot session 与 Theme Block session。
//   - enabled：与 enable 语义一致，按当前 manifest 同步订阅（新增/更新/停用多余订阅、轮换 secret、更新 url/event_types）；
//     若目标 manifest 不再声明 webhooks[]，syncExtensionWebhooksTx 会停用该 installation 的全部扩展订阅并取消未完成投递。
//   - installed / disabled：停用全部扩展订阅，pending/retrying 投递置 dead（subscription_disabled），
//     并撤销未撤销的 slot session 与 theme block session。
func (s *PackageService) syncPackageWebhookStateTx(ctx context.Context, q db.Querier, tenantID string, inst *Installation) (synced int, deactivated, cancelled, revokedSlot, revokedThemeBlock int64, err error) {
	if inst.Status == domain.StatusEnabled {
		synced, err = syncExtensionWebhooksTx(ctx, q, tenantID, inst)
		return synced, 0, 0, 0, 0, err
	}
	deactivated, cancelled, err = deactivateExtensionWebhooksTx(ctx, q, tenantID, inst.ID)
	if err != nil {
		return 0, deactivated, cancelled, 0, 0, err
	}
	revokedSlot, err = revokeSlotSessionsTx(ctx, q, tenantID, inst.ID)
	if err != nil {
		return 0, deactivated, cancelled, 0, 0, err
	}
	revokedThemeBlock, err = revokeThemeBlockSessionsTx(ctx, q, tenantID, inst.ID)
	if err != nil {
		return 0, deactivated, cancelled, revokedSlot, 0, err
	}
	return 0, deactivated, cancelled, revokedSlot, revokedThemeBlock, nil
}

func scanVersion(row pgx.Row) (*PackageVersion, error) {
	var v PackageVersion
	var manifest []byte
	if err := row.Scan(&v.ID, &v.InstallationID, &v.PluginID, &v.Version, &manifest, &v.RuntimeType,
		&v.Checksum, &v.SignatureStatus, &v.SignatureKeyID, &v.SourceType, &v.SourceRef, &v.Status, &v.CreatedBy, &v.CreatedAt); err != nil {
		return nil, err
	}
	v.Manifest = json.RawMessage(append([]byte(nil), manifest...))
	return &v, nil
}

// ListVersions 返回 installation 的版本历史（created_at DESC, id DESC 游标分页）。
func (s *PackageService) ListVersions(ctx context.Context, installationID string, limit int, cursor string) ([]*PackageVersion, *string, error) {
	tenantID := tenant.FromContext(ctx)
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	var exists int
	if err := s.D.Q(ctx).QueryRow(ctx, `SELECT 1 FROM extension.installations WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, installationID).Scan(&exists); err != nil {
		if db.IsNoRows(err) {
			return nil, nil, apperr.NotFound("extension installation not found")
		}
		return nil, nil, err
	}
	args := []any{tenantID, installationID}
	where := "tenant_id = $1::uuid AND installation_id = $2::uuid"
	if cursor != "" {
		t, id, err := decodeTimeCursor(cursor)
		if err != nil {
			return nil, nil, apperr.InvalidFormat("cursor", "invalid cursor")
		}
		args = append(args, t, id)
		where += fmt.Sprintf(" AND (created_at, id) < ($%d::timestamptz, $%d::uuid)", len(args)-1, len(args))
	}
	args = append(args, limit+1)
	rows, err := s.D.Q(ctx).Query(ctx, fmt.Sprintf(`SELECT %s FROM extension.installation_versions WHERE %s ORDER BY created_at DESC, id DESC LIMIT $%d`, versionCols, where, len(args)), args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	items := make([]*PackageVersion, 0, limit)
	for rows.Next() {
		v, err := scanVersion(rows)
		if err != nil {
			return nil, nil, err
		}
		items = append(items, v)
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

func scanPublisherKey(row pgx.Row) (*PublisherKey, error) {
	var k PublisherKey
	if err := row.Scan(&k.ID, &k.Name, &k.Algorithm, &k.PublicKeyPEM, &k.Fingerprint, &k.Status,
		&k.CreatedBy, &k.CreatedAt, &k.RevokedAt); err != nil {
		return nil, err
	}
	return &k, nil
}

// CreatePublisherKey 创建发布者信任公钥（校验 Ed25519 PKIX PEM；重名/重复指纹 409）。
func (s *PackageService) CreatePublisherKey(ctx context.Context, name, publicKeyPEM, actorID, requestID, ip string) (*PublisherKey, error) {
	tenantID := tenant.FromContext(ctx)
	var errs []domain.FieldError
	name = strings.TrimSpace(name)
	if err := domain.ValidatePublisherKeyName(name); err != nil {
		errs = append(errs, domain.FieldError{Field: "name", Reason: err.Error()})
	}
	if len(publicKeyPEM) > domain.PackageMaxPublicKeyLen {
		errs = append(errs, domain.FieldError{Field: "public_key_pem", Reason: "too large"})
	}
	_, normalized, fingerprint, keyErr := domain.ParsePublisherKeyPEM(publicKeyPEM)
	if keyErr != nil {
		errs = append(errs, domain.FieldError{Field: "public_key_pem", Reason: keyErr.Error()})
	}
	if len(errs) > 0 {
		return nil, errValidation("publisher key validation failed", errs)
	}
	var out *PublisherKey
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		q := s.D.Q(ctx)
		row := q.QueryRow(ctx, `
			INSERT INTO extension.publisher_keys (tenant_id, id, name, algorithm, public_key_pem, fingerprint, status, created_by)
			VALUES ($1::uuid, $2::uuid, $3, 'Ed25519', $4, $5, 'active', $6::uuid)
			RETURNING `+publisherKeyCols,
			tenantID, ids.New(), name, normalized, fingerprint, nullableUUID(actorID))
		key, err := scanPublisherKey(row)
		if err != nil {
			return db.MapUniqueErr(err, "publisher key name or fingerprint already exists")
		}
		out = key
		return s.audit(ctx, tenantID, actorID, "extension.publisher_key.created", "extension_publisher_key", key.ID, requestID, ip, map[string]any{
			"name": key.Name, "algorithm": key.Algorithm, "fingerprint": key.Fingerprint, "status": key.Status,
		})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListPublisherKeys 返回当前租户信任公钥（created_at DESC, id DESC 游标分页）。
func (s *PackageService) ListPublisherKeys(ctx context.Context, limit int, cursor string) ([]*PublisherKey, *string, error) {
	tenantID := tenant.FromContext(ctx)
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	args := []any{tenantID}
	where := "tenant_id = $1::uuid"
	if cursor != "" {
		t, id, err := decodeTimeCursor(cursor)
		if err != nil {
			return nil, nil, apperr.InvalidFormat("cursor", "invalid cursor")
		}
		args = append(args, t, id)
		where += fmt.Sprintf(" AND (created_at, id) < ($%d::timestamptz, $%d::uuid)", len(args)-1, len(args))
	}
	args = append(args, limit+1)
	rows, err := s.D.Q(ctx).Query(ctx, fmt.Sprintf(`SELECT %s FROM extension.publisher_keys WHERE %s ORDER BY created_at DESC, id DESC LIMIT $%d`, publisherKeyCols, where, len(args)), args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	items := make([]*PublisherKey, 0, limit)
	for rows.Next() {
		k, err := scanPublisherKey(rows)
		if err != nil {
			return nil, nil, err
		}
		items = append(items, k)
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

// RevokePublisherKey 撤销当前租户的信任公钥（幂等：已撤销直接返回原记录，不再写审计）。
func (s *PackageService) RevokePublisherKey(ctx context.Context, keyID, actorID, requestID, ip string) (*PublisherKey, error) {
	tenantID := tenant.FromContext(ctx)
	var out *PublisherKey
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		q := s.D.Q(ctx)
		key, err := scanPublisherKey(q.QueryRow(ctx, `SELECT `+publisherKeyCols+` FROM extension.publisher_keys WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, keyID))
		if err != nil {
			if db.IsNoRows(err) {
				return apperr.NotFound("extension publisher key not found")
			}
			return err
		}
		if key.Status == domain.PublisherKeyStatusRevoked {
			out = key
			return nil
		}
		row := q.QueryRow(ctx, `UPDATE extension.publisher_keys SET status = 'revoked', revoked_at = now() WHERE tenant_id = $1::uuid AND id = $2::uuid RETURNING `+publisherKeyCols, tenantID, keyID)
		updated, err := scanPublisherKey(row)
		if err != nil {
			return err
		}
		out = updated
		return s.audit(ctx, tenantID, actorID, "extension.publisher_key.revoked", "extension_publisher_key", updated.ID, requestID, ip, map[string]any{
			"name": updated.Name, "algorithm": updated.Algorithm, "fingerprint": updated.Fingerprint, "status": updated.Status,
		})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
