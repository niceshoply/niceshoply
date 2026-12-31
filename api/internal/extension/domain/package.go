package domain

import (
	"archive/zip"
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"niceshoply/api/internal/platform/ids"
)

// 扩展包来源类型（与 migration/source_type、API source_type 保持一致）。
const (
	SourceTypeLocalDir  = "local_dir"
	SourceTypeZipFile   = "zip_file"
	SourceTypeGit       = "git"
	SourceTypeRegistry  = "registry"
	SourceTypeManifest  = "manifest"
	SourceTypeUploadRef = "zip_file"
	// SourceTypeMarket 为 Market 在线来源（RFC-2027-008 / M5-03；需 market_listing_id，可选 market_version）。
	SourceTypeMarket = "market"
)

// 版本历史状态。
const (
	VersionStatusActive   = "active"
	VersionStatusPrevious = "previous"
	VersionStatusArchived = "archived"
)

// 签名状态。
const (
	SignatureStatusVerified    = "verified"
	SignatureStatusUnsigned    = "unsigned"
	SignatureStatusNotRequired = "not_required"
	SignatureStatusNone        = "none"
)

// 发布者信任公钥状态/算法。
const (
	PublisherKeyAlgorithmEd25519 = "Ed25519"
	PublisherKeyStatusActive     = "active"
	PublisherKeyStatusRevoked    = "revoked"
)

// 包解析安全限额与常量。
const (
	PackageMaxArchiveBytes = 64 << 20
	PackageMaxFiles        = 2000
	PackageMaxFileBytes    = 10 << 20
	PackageMaxTotalBytes   = 50 << 20
	PackageMaxSignatureLen = 64 << 10
	PackageMaxSourceRefLen = 500
	PackageMaxPublicKeyLen = 16 << 10
	PackageMaxNameLen      = 100
	GitCloneTimeout        = 30 * time.Second
)

// 扩展包管理专属错误码。
const (
	CodeSignatureRequired        = "EXT_SIGNATURE_REQUIRED"
	CodeSignatureInvalid         = "EXT_SIGNATURE_INVALID"
	CodePackageInvalid           = "EXT_PACKAGE_INVALID"
	CodePackageSourceInvalid     = "EXT_PACKAGE_SOURCE_INVALID"
	CodePackageSourceUnavailable = "EXT_PACKAGE_SOURCE_UNAVAILABLE"
	CodePackageNotFound          = "EXT_PACKAGE_NOT_FOUND"
	CodePackageChecksumMismatch  = "EXT_PACKAGE_CHECKSUM_MISMATCH"
	CodeUnsignedNotAllowed       = "EXT_UNSIGNED_NOT_ALLOWED"
	CodeConflictNoPrevious       = "CONFLICT_NO_PREVIOUS_VERSION"
)

// PackageRequest 扩展包安装/升级请求（来源 + 可选签名/授权能力）。
type PackageRequest struct {
	SourceType          string
	Path                string
	URL                 string
	Ref                 string
	Subdir              string
	ID                  string
	Version             string
	MarketListingID     string
	MarketVersion       string
	AllowUnsigned       bool
	Signature           string
	GrantedCapabilities []string
	GrantedProvided     bool
}

// ValidatePackageRequest 校验来源类型及按 source_type 必填/禁用字段（不访问文件系统）。
func ValidatePackageRequest(req PackageRequest) []FieldError {
	var errs []FieldError
	add := func(field, reason string) {
		errs = append(errs, FieldError{Field: field, Reason: reason})
	}
	st := strings.TrimSpace(req.SourceType)
	if st == "" {
		add("source_type", "required")
		return errs
	}
	if st != SourceTypeMarket {
		if strings.TrimSpace(req.MarketListingID) != "" {
			add("market_listing_id", "only allowed for source_type market")
		}
		if strings.TrimSpace(req.MarketVersion) != "" {
			add("market_version", "only allowed for source_type market")
		}
	}
	switch st {
	case SourceTypeLocalDir, SourceTypeZipFile:
		p := strings.TrimSpace(req.Path)
		if p == "" {
			add("path", "required for source_type "+st)
		}
		if strings.TrimSpace(req.URL) != "" {
			add("url", "only allowed for source_type git")
		}
		if strings.TrimSpace(req.Ref) != "" {
			add("ref", "only allowed for source_type git")
		}
		if strings.TrimSpace(req.Subdir) != "" {
			add("subdir", "only allowed for source_type git")
		}
		if strings.TrimSpace(req.ID) != "" {
			add("id", "only allowed for source_type registry")
		}
		if strings.TrimSpace(req.Version) != "" {
			add("version", "only allowed for source_type registry")
		}
	case SourceTypeGit:
		u := strings.TrimSpace(req.URL)
		if u == "" {
			add("url", "required for source_type git")
		} else if err := ValidateGitURL(u); err != nil {
			add("url", err.Error())
		}
		if strings.TrimSpace(req.Path) != "" {
			add("path", "only allowed for source_type local_dir/zip_file")
		}
		if strings.TrimSpace(req.ID) != "" {
			add("id", "only allowed for source_type registry")
		}
		if strings.TrimSpace(req.Version) != "" {
			add("version", "only allowed for source_type registry")
		}
		if ref := strings.TrimSpace(req.Ref); len(ref) > 200 {
			add("ref", "must be at most 200 characters")
		} else if ref != "" && strings.HasPrefix(ref, "-") {
			add("ref", "must not start with '-'")
		}
		if sub := strings.TrimSpace(req.Subdir); sub != "" {
			if err := ValidateSubdir(sub); err != nil {
				add("subdir", err.Error())
			}
		}
	case SourceTypeRegistry:
		id := strings.TrimSpace(req.ID)
		if id == "" {
			add("id", "required for source_type registry")
		} else if !PluginIDPattern.MatchString(id) {
			add("id", "must be a reverse-domain lowercase identifier")
		}
		if v := strings.TrimSpace(req.Version); v != "" && !ValidSemVer(v) {
			add("version", "must be a valid SemVer")
		}
		if strings.TrimSpace(req.Path) != "" {
			add("path", "only allowed for source_type local_dir/zip_file")
		}
		if strings.TrimSpace(req.URL) != "" {
			add("url", "only allowed for source_type git")
		}
		if strings.TrimSpace(req.Ref) != "" {
			add("ref", "only allowed for source_type git")
		}
		if strings.TrimSpace(req.Subdir) != "" {
			add("subdir", "only allowed for source_type git")
		}
	case SourceTypeMarket:
		// Market 在线来源（RFC-2027-008）：market_listing_id 必填 UUID，market_version 可选 SemVer。
		lid := strings.TrimSpace(req.MarketListingID)
		if lid == "" {
			add("market_listing_id", "required for source_type market")
		} else if !ids.Valid(lid) {
			add("market_listing_id", "must be a valid UUID")
		}
		if v := strings.TrimSpace(req.MarketVersion); v != "" && !ValidSemVer(v) {
			add("market_version", "must be a valid SemVer")
		}
		if strings.TrimSpace(req.Path) != "" {
			add("path", "only allowed for source_type local_dir/zip_file")
		}
		if strings.TrimSpace(req.URL) != "" {
			add("url", "only allowed for source_type git")
		}
		if strings.TrimSpace(req.Ref) != "" {
			add("ref", "only allowed for source_type git")
		}
		if strings.TrimSpace(req.Subdir) != "" {
			add("subdir", "only allowed for source_type git")
		}
		if strings.TrimSpace(req.ID) != "" {
			add("id", "only allowed for source_type registry")
		}
		if strings.TrimSpace(req.Version) != "" {
			add("version", "only allowed for source_type registry")
		}
	default:
		add("source_type", "must be one of local_dir, zip_file, git, registry, market")
	}
	if len(req.Signature) > PackageMaxSignatureLen {
		add("signature", fmt.Sprintf("must be at most %d bytes", PackageMaxSignatureLen))
	}
	return errs
}

// ValidateGitURL 校验 git source url：允许 https://、http://、ssh://、git@、file:// 与本地绝对路径。
func ValidateGitURL(raw string) error {
	if raw == "" {
		return errors.New("required")
	}
	if strings.HasPrefix(raw, "-") || strings.ContainsAny(raw, "\x00\r\n") {
		return errors.New("invalid git url")
	}
	if strings.HasPrefix(raw, "git@") {
		if !strings.Contains(raw, ":") || len(raw) < 6 {
			return errors.New("invalid scp-like git url")
		}
		return nil
	}
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil {
			return errors.New("invalid git url")
		}
		switch strings.ToLower(u.Scheme) {
		case "https", "http", "ssh":
			if u.Host == "" {
				return errors.New("git url must include a host")
			}
			return nil
		case "file":
			if u.Host != "" && u.Host != "localhost" {
				return errors.New("file git url host must be empty or localhost")
			}
			if u.Path == "" || u.Path == "/" {
				return errors.New("file git url must include a path")
			}
			return nil
		default:
			return errors.New("git url scheme must be https, http, ssh or file")
		}
	}
	if !filepath.IsAbs(raw) {
		return errors.New("local git path must be absolute")
	}
	return nil
}

// GitURLIsLocal 判断 git url 是否指向本地文件系统（本地路径或 file://）。
func GitURLIsLocal(raw string) bool {
	if strings.HasPrefix(raw, "git@") || strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		return err == nil && strings.EqualFold(u.Scheme, "file")
	}
	return true
}

// GitLocalPath 从本地路径或 file:// URL 提取本地路径。
func GitLocalPath(raw string) (string, error) {
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || !strings.EqualFold(u.Scheme, "file") {
			return "", errors.New("not a file git url")
		}
		if u.Host != "" && u.Host != "localhost" {
			return "", errors.New("file git url host must be empty or localhost")
		}
		p, err := url.PathUnescape(u.Path)
		if err != nil || p == "" {
			return "", errors.New("invalid file git url path")
		}
		return filepath.FromSlash(p), nil
	}
	return raw, nil
}

// ValidateSubdir 校验 git 子目录：相对路径、禁止 ..、反斜杠与绝对路径。
func ValidateSubdir(sub string) error {
	if sub == "" {
		return errors.New("must not be empty")
	}
	if strings.ContainsAny(sub, "\\\x00") || filepath.IsAbs(sub) || strings.HasPrefix(sub, "/") {
		return errors.New("must be a relative path without backslashes")
	}
	clean := path.Clean(sub)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || clean != sub {
		return errors.New("must be a clean relative path without '..'")
	}
	for _, seg := range strings.Split(sub, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return errors.New("path traversal is not allowed")
		}
	}
	return nil
}

// CanonicalSourceRoots 规范化允许的本地源根目录（绝对路径、存在则解析符号链接）。
func CanonicalSourceRoots(roots []string) []string {
	out := make([]string, 0, len(roots))
	for _, r := range roots {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		abs, err := filepath.Abs(r)
		if err != nil {
			continue
		}
		if resolved, err := filepath.EvalSymlinks(abs); err == nil {
			abs = resolved
		}
		out = append(out, filepath.Clean(abs))
	}
	return out
}

// ResolveAllowedPath 验证目标路径位于允许根内，返回解析后的绝对路径。
// roots 为空时拒绝（需配置 EXTENSION_SOURCE_ROOTS）。同时解析符号链接与 filepath.Rel 防前缀绕过。
func ResolveAllowedPath(rawPath string, roots []string) (string, error) {
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" {
		return "", errors.New("path is required")
	}
	if strings.ContainsAny(rawPath, "\x00") {
		return "", errors.New("path contains NUL")
	}
	if !filepath.IsAbs(rawPath) {
		return "", errors.New("path must be absolute")
	}
	canonicalRoots := CanonicalSourceRoots(roots)
	if len(canonicalRoots) == 0 {
		return "", errors.New("local package sources are disabled: EXTENSION_SOURCE_ROOTS is not configured")
	}
	abs, err := filepath.Abs(rawPath)
	if err != nil {
		return "", errors.New("invalid path")
	}
	abs = filepath.Clean(abs)
	// 目标存在时解析符号链接，避免通过 symlink 逃出允许根。
	target := abs
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		target = filepath.Clean(resolved)
	}
	for _, root := range canonicalRoots {
		rel, err := filepath.Rel(root, target)
		if err != nil {
			continue
		}
		if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)) {
			return target, nil
		}
	}
	return "", errors.New("path is outside configured extension source roots")
}

// PackageChecksum 返回 "sha256:<lowercase hex>"。
func PackageChecksum(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// CompareSemVer 比较两个合法 SemVer（仅 major.minor.patch，与宿主兼容性规则一致）。
func CompareSemVer(a, b string) (int, error) {
	va, ok := parseSemVer(a)
	if !ok {
		return 0, fmt.Errorf("invalid semver: %q", a)
	}
	vb, ok := parseSemVer(b)
	if !ok {
		return 0, fmt.Errorf("invalid semver: %q", b)
	}
	return va.compare(vb), nil
}

// PackDirectory 按 plugin-kit Package 的确定性规则打包目录为 ZIP 字节：
// 排除 .git/node_modules/dist/build 目录与符号链接（非 regular 文件报错）；文件路径排序；
// ZIP entry 使用 '/' 相对路径、Deflate 默认压缩参数、固定 1980-01-01 UTC 时间戳、不写目录 entry。
func PackDirectory(dir string) ([]byte, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve package dir: %w", err)
	}
	info, err := os.Stat(absDir)
	if err != nil {
		return nil, fmt.Errorf("stat package dir: %w", err)
	}
	if !info.IsDir() {
		return nil, errors.New("package dir is not a directory")
	}
	var files []string
	err = filepath.WalkDir(absDir, func(p string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if p != absDir {
				switch entry.Name() {
				case ".git", "node_modules", "dist", "build":
					return filepath.SkipDir
				}
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 || !entry.Type().IsRegular() {
			return fmt.Errorf("only regular files can be packaged: %s", filepath.Base(p))
		}
		rel, err := filepath.Rel(absDir, p)
		if err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, errors.New("package directory is empty")
	}
	if len(files) > PackageMaxFiles {
		return nil, fmt.Errorf("package contains too many files (max %d)", PackageMaxFiles)
	}
	sort.Strings(files)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, rel := range files {
		data, err := os.ReadFile(filepath.Join(absDir, filepath.FromSlash(rel)))
		if err != nil {
			return nil, fmt.Errorf("read package file: %w", err)
		}
		if len(data) > PackageMaxFileBytes {
			return nil, fmt.Errorf("package file too large: %s", rel)
		}
		header := &zip.FileHeader{Name: rel, Method: zip.Deflate}
		header.SetModTime(time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC))
		w, err := zw.CreateHeader(header)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(data); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	if buf.Len() > PackageMaxArchiveBytes {
		return nil, fmt.Errorf("package archive too large (max %d bytes)", PackageMaxArchiveBytes)
	}
	return buf.Bytes(), nil
}

// ExtractZipSafe 校验 ZIP 条目安全性并解压到 destDir。
// 拒绝：绝对路径、.. 段、反斜杠、符号链接/非普通文件、重名/大小写冲突、
// 超过条目数/单文件/总解压大小限制（按实际解压字节计数）。
func ExtractZipSafe(data []byte, destDir string) error {
	if int64(len(data)) > PackageMaxArchiveBytes {
		return fmt.Errorf("archive too large (max %d bytes)", PackageMaxArchiveBytes)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return fmt.Errorf("invalid zip archive: %w", err)
	}
	if len(zr.File) == 0 {
		return errors.New("zip archive is empty")
	}
	if len(zr.File) > PackageMaxFiles {
		return fmt.Errorf("zip archive contains too many entries (max %d)", PackageMaxFiles)
	}
	absDest, err := filepath.Abs(destDir)
	if err != nil {
		return err
	}
	seen := make(map[string]string, len(zr.File))
	var total int64
	for _, f := range zr.File {
		name := f.Name
		if name == "" || strings.ContainsAny(name, "\\\x00") || strings.HasPrefix(name, "/") {
			return fmt.Errorf("unsafe zip entry path: %q", name)
		}
		if len(name) >= 2 && name[1] == ':' {
			return fmt.Errorf("unsafe zip entry path: %q", name)
		}
		isDir := strings.HasSuffix(name, "/")
		trimmed := strings.TrimSuffix(name, "/")
		if trimmed == "" {
			return fmt.Errorf("unsafe zip entry path: %q", name)
		}
		parts := strings.Split(trimmed, "/")
		for _, seg := range parts {
			if seg == "" || seg == "." || seg == ".." {
				return fmt.Errorf("unsafe zip entry path: %q", name)
			}
		}
		clean := path.Clean(trimmed)
		if clean != trimmed {
			return fmt.Errorf("unsafe zip entry path: %q", name)
		}
		lower := strings.ToLower(clean)
		if prev, exists := seen[lower]; exists {
			return fmt.Errorf("duplicate or case-colliding zip entry: %q conflicts with %q", name, prev)
		}
		seen[lower] = name
		if f.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlink zip entry not allowed: %q", name)
		}
		if isDir {
			if !f.FileInfo().IsDir() {
				return fmt.Errorf("invalid directory entry: %q", name)
			}
			continue
		}
		if !f.Mode().IsRegular() {
			return fmt.Errorf("non-regular zip entry not allowed: %q", name)
		}
		if f.UncompressedSize64 > PackageMaxFileBytes {
			return fmt.Errorf("zip entry too large: %q", name)
		}
		target := filepath.Join(absDest, filepath.FromSlash(clean))
		rel, err := filepath.Rel(absDest, target)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return fmt.Errorf("unsafe zip entry path: %q", name)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return fmt.Errorf("create zip entry parent: %w", err)
		}
		rc, err := f.Open()
		if err != nil {
			return fmt.Errorf("open zip entry %q: %w", name, err)
		}
		out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			_ = rc.Close()
			return fmt.Errorf("create extracted file %q: %w", name, err)
		}
		remaining := int64(PackageMaxTotalBytes) - total
		if remaining > PackageMaxFileBytes {
			remaining = PackageMaxFileBytes
		}
		written, copyErr := io.Copy(out, io.LimitReader(rc, remaining+1))
		closeErr := out.Close()
		_ = rc.Close()
		if copyErr != nil {
			return fmt.Errorf("extract zip entry %q: %w", name, copyErr)
		}
		if closeErr != nil {
			return fmt.Errorf("write zip entry %q: %w", name, closeErr)
		}
		if written > PackageMaxFileBytes {
			return fmt.Errorf("zip entry exceeds size limit: %q", name)
		}
		total += written
		if total > PackageMaxTotalBytes {
			return fmt.Errorf("zip total extracted size exceeds %d bytes", PackageMaxTotalBytes)
		}
	}
	return nil
}

// PackageSignature plugin-kit .sig JSON 格式（Ed25519 覆盖 ZIP 原始字节）。
type PackageSignature struct {
	Algorithm string `json:"algorithm"`
	Artifact  string `json:"artifact"`
	Checksum  string `json:"checksum"`
	Signature string `json:"signature"`
}

// ParsePackageSignature 解析 .sig JSON 文本或裸 base64 Ed25519 签名，并校验算法与 checksum。
// 裸 base64 签名（非 JSON）隐含 algorithm=Ed25519、checksum=actualChecksum。
func ParsePackageSignature(input, actualChecksum string) (PackageSignature, error) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return PackageSignature{}, errors.New("signature is empty")
	}
	if strings.HasPrefix(trimmed, "{") {
		var sig PackageSignature
		if err := json.Unmarshal([]byte(trimmed), &sig); err != nil {
			return PackageSignature{}, fmt.Errorf("malformed signature JSON: %w", err)
		}
		if sig.Algorithm != "Ed25519" {
			return PackageSignature{}, fmt.Errorf("unsupported signature algorithm: %q", sig.Algorithm)
		}
		if sig.Checksum != actualChecksum {
			return PackageSignature{}, errors.New("signature checksum does not match artifact checksum")
		}
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(sig.Signature))
		if err != nil || len(raw) != ed25519.SignatureSize {
			return PackageSignature{}, errors.New("invalid base64 Ed25519 signature")
		}
		sig.Signature = strings.TrimSpace(sig.Signature)
		return sig, nil
	}
	raw, err := base64.StdEncoding.DecodeString(trimmed)
	if err != nil || len(raw) != ed25519.SignatureSize {
		return PackageSignature{}, errors.New("signature must be .sig JSON or base64 Ed25519 signature")
	}
	return PackageSignature{
		Algorithm: "Ed25519",
		Checksum:  actualChecksum,
		Signature: trimmed,
	}, nil
}

// VerifyPackageSignature 用给定 Ed25519 公钥校验已解析签名与 ZIP 原始字节。
func VerifyPackageSignature(sig PackageSignature, zipBytes []byte, publicKey ed25519.PublicKey) error {
	if sig.Algorithm != "Ed25519" {
		return errors.New("unsupported signature algorithm")
	}
	actual := PackageChecksum(zipBytes)
	if sig.Checksum != actual {
		return errors.New("artifact checksum mismatch")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(sig.Signature))
	if err != nil || len(raw) != ed25519.SignatureSize {
		return errors.New("invalid signature encoding")
	}
	if len(publicKey) != ed25519.PublicKeySize || !ed25519.Verify(publicKey, zipBytes, raw) {
		return errors.New("Ed25519 signature verification failed")
	}
	return nil
}

// ParsePublisherKeyPEM 解析 Ed25519 PKIX 公钥 PEM，返回公钥、规范化 PEM 与 SHA-256(DER) 指纹（小写 hex）。
func ParsePublisherKeyPEM(pemText string) (ed25519.PublicKey, string, string, error) {
	block, rest := pem.Decode([]byte(pemText))
	if block == nil {
		return nil, "", "", errors.New("public key must be a PEM block")
	}
	if strings.TrimSpace(string(rest)) != "" {
		return nil, "", "", errors.New("unexpected trailing data after PEM block")
	}
	if block.Type != "PUBLIC KEY" {
		return nil, "", "", errors.New("public key must be PKIX PEM (PUBLIC KEY)")
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, "", "", errors.New("invalid PKIX public key")
	}
	pub, ok := parsed.(ed25519.PublicKey)
	if !ok || len(pub) != ed25519.PublicKeySize {
		return nil, "", "", errors.New("public key is not Ed25519")
	}
	normalized := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: block.Bytes}))
	fp := sha256.Sum256(block.Bytes)
	return pub, normalized, hex.EncodeToString(fp[:]), nil
}

// ValidatePublisherKeyName 校验信任公钥名称。
func ValidatePublisherKeyName(name string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("required")
	}
	if len(strings.TrimSpace(name)) > PackageMaxNameLen {
		return fmt.Errorf("must be at most %d characters", PackageMaxNameLen)
	}
	return nil
}
