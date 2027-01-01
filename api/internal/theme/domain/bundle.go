// Package domain 实现主题包解析、安全解包、静态校验与 checksum 复算（与服务端主题管理 API 契约 RFC-2027-006 对齐）。
// 校验规则与 storefront/lib/theme/loader.ts、validate.ts 的静态子集保持一致，并与 theme-kit 的产物格式/校验和算法同构。
package domain

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
)

// 主题包大小/数量限制（与 loader.ts 对齐）。
const (
	MaxUploadBytes       = 15 * 1024 * 1024
	MaxFileBytes         = 2 * 1024 * 1024
	MaxSVGBytes          = 100 * 1024
	MaxTotalUncompressed = 15 * 1024 * 1024
	MaxAssetsTotal       = 10 * 1024 * 1024
	MaxFiles             = 500
)

// ArtifactFormat / ArtifactFormatVersion：theme-kit 产物 manifest.json 固定值。
const (
	ArtifactFormat        = "niceshoply-theme-artifact"
	ArtifactFormatVersion = "1"
	SourceArtifactZip     = "artifact_zip"
	SourceThemeZip        = "theme_zip"
)

// TemplateNames v1 白名单模板名（registry.v1.json）。
var TemplateNames = []string{
	"index", "product", "collection", "search", "cart", "page", "blog", "article",
	"404", "order-lookup", "order-status",
}

// LockedTemplates 锁定交易页模板名（不允许主题覆盖）。
var LockedTemplates = []string{
	"checkout", "payment", "payment-result", "payment-callback", "login", "register", "admin",
}

var lockedTemplateSet = func() map[string]bool {
	m := make(map[string]bool, len(LockedTemplates))
	for _, n := range LockedTemplates {
		m[n] = true
	}
	return m
}()

var templateNameSet = func() map[string]bool {
	m := make(map[string]bool, len(TemplateNames))
	for _, n := range TemplateNames {
		m[n] = true
	}
	return m
}()

// ForbiddenExtensions 禁止扩展名（主题只允许 JSON/文案/静态资源）。
var ForbiddenExtensions = map[string]bool{
	".js": true, ".mjs": true, ".cjs": true, ".ts": true, ".tsx": true, ".jsx": true,
	".css": true, ".html": true, ".htm": true, ".php": true, ".py": true, ".go": true,
	".sh": true, ".wasm": true, ".so": true,
}

// AllowedAssetExtensions assets/ 下允许的扩展名。
var AllowedAssetExtensions = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".webp": true, ".avif": true, ".svg": true, ".woff2": true,
}

var (
	themeIDRe        = regexp.MustCompile(`^[a-z0-9]+(\.[a-z0-9-]+)+$`)
	semverRe         = regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
	bcp47Re          = regexp.MustCompile(`^[a-z]{2,3}(-[A-Za-z0-9]{2,8})*$`)
	hexColorRe       = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	assetBaseNameRe  = regexp.MustCompile(`^[a-z0-9_-]+(?:\.[a-z0-9_-]+)*\.[a-z0-9]+$`)
	checksumValueRe  = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	artifactFileDigR = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// Issue 单条校验错误（对应错误响应 details）。
type Issue struct {
	Field  string `json:"field,omitempty"`
	Reason string `json:"reason"`
}

// ValidationError 主题包校验失败（HTTP 层映射为 400 VALIDATION_FAILED，details 为 Issues）。
type ValidationError struct {
	Issues []Issue
}

func (e *ValidationError) Error() string {
	if len(e.Issues) == 0 {
		return "theme package validation failed"
	}
	return fmt.Sprintf("theme package validation failed: %s: %s", e.Issues[0].Field, e.Issues[0].Reason)
}

// FileDigest 主题包内单个文件的大小与 SHA-256（十六进制小写）。
type FileDigest struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Bundle 解析并校验通过的主题包。
type Bundle struct {
	ThemeKey  string
	Version   string
	Name      string
	Vendor    string
	Checksum  string
	Source    string
	Manifest  map[string]any // 规范化（剥离 checksum/signature）后的 theme.json 对象
	Files     map[string][]byte
	FileList  []FileDigest
	TotalSize int64
}

// ArtifactManifest theme-kit 产物 ZIP 根的 manifest.json。
type ArtifactManifest struct {
	Format        string               `json:"format"`
	FormatVersion string               `json:"formatVersion"`
	ID            string               `json:"id"`
	Version       string               `json:"version"`
	Checksum      string               `json:"checksum"`
	Files         []ArtifactFileRecord `json:"files"`
	CreatedAt     string               `json:"createdAt"`
}

// ArtifactFileRecord 产物 manifest.json 的文件清单项（sha256 形如 `sha256:<hex>`）。
type ArtifactFileRecord struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// ParseBundle 解析 theme-kit 产物 ZIP 或普通主题 ZIP，执行安全解包与静态校验并计算规范化 checksum。
// 任何校验失败返回 *ValidationError（不产生副作用）。
func ParseBundle(zipBytes []byte) (*Bundle, error) {
	if len(zipBytes) == 0 {
		return nil, &ValidationError{Issues: []Issue{{Field: "file", Reason: "empty file"}}}
	}
	if len(zipBytes) > MaxUploadBytes {
		return nil, &ValidationError{Issues: []Issue{{Field: "file", Reason: fmt.Sprintf("file exceeds maximum size of %d bytes", MaxUploadBytes)}}}
	}
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return nil, &ValidationError{Issues: []Issue{{Field: "file", Reason: "malformed zip archive"}}}
	}

	var issues []Issue
	add := func(field, reason string) {
		issues = append(issues, Issue{Field: field, Reason: reason})
	}

	raw := make(map[string][]byte)
	seenLower := make(map[string]string)
	var totalSize int64
	var fileCount int

	for _, f := range zr.File {
		name := f.Name
		if name == "" {
			add("file", "zip entry with empty name")
			continue
		}
		isDir := strings.HasSuffix(name, "/") || f.FileInfo().IsDir()
		// 非常规条目（符号链接、设备、FIFO 等）拒绝。
		mode := f.Mode()
		if mode&os.ModeSymlink != 0 {
			add(name, "symlink entry not allowed")
			continue
		}
		if mode != 0 && !mode.IsRegular() && !mode.IsDir() {
			add(name, "non-regular zip entry not allowed")
			continue
		}
		rel, reason := validateEntryPath(name, isDir)
		if reason != "" {
			add(name, reason)
			continue
		}
		if isDir {
			continue
		}
		lower := strings.ToLower(rel)
		if prev, ok := seenLower[lower]; ok && prev != rel {
			add(rel, "duplicate entry name (case-insensitive) conflicts with "+prev)
			continue
		}
		if _, ok := raw[rel]; ok {
			add(rel, "duplicate zip entry")
			continue
		}
		fileCount++
		if fileCount > MaxFiles {
			add(rel, fmt.Sprintf("theme package exceeds maximum of %d files", MaxFiles))
			continue
		}
		seenLower[lower] = rel

		ext := strings.ToLower(path.Ext(rel))
		if ForbiddenExtensions[ext] {
			add(rel, "forbidden file extension "+ext)
			continue
		}
		if strings.HasPrefix(rel, "assets/") {
			if !AllowedAssetExtensions[ext] {
				add(rel, "assets only allow png/jpg/jpeg/webp/avif/svg/woff2")
				continue
			}
			base := path.Base(rel)
			if !assetBaseNameRe.MatchString(base) {
				add(rel, "asset file name must use lowercase letters, digits, '-' and '_'")
				continue
			}
		}

		limit := int64(MaxFileBytes)
		if rel == "theme.json" || ext == ".json" {
			// JSON 文件仍受单文件 2 MiB 限制（与 MaxFileBytes 一致）。
			limit = MaxFileBytes
		}
		if strings.HasPrefix(rel, "assets/") && ext == ".svg" {
			limit = MaxSVGBytes
		}
		if f.UncompressedSize64 > uint64(limit) {
			if ext == ".svg" && strings.HasPrefix(rel, "assets/") {
				add(rel, fmt.Sprintf("SVG exceeds maximum size of %d bytes", MaxSVGBytes))
			} else {
				add(rel, fmt.Sprintf("file exceeds maximum size of %d bytes", MaxFileBytes))
			}
			continue
		}
		if totalSize+int64(f.UncompressedSize64) > MaxTotalUncompressed {
			add(rel, fmt.Sprintf("theme package exceeds maximum uncompressed size of %d bytes", MaxTotalUncompressed))
			continue
		}
		rc, err := f.Open()
		if err != nil {
			add(rel, "cannot read zip entry")
			continue
		}
		data, readErr := io.ReadAll(io.LimitReader(rc, limit+1))
		_ = rc.Close()
		if readErr != nil {
			add(rel, "cannot read zip entry")
			continue
		}
		if int64(len(data)) > limit {
			if ext == ".svg" && strings.HasPrefix(rel, "assets/") {
				add(rel, fmt.Sprintf("SVG exceeds maximum size of %d bytes", MaxSVGBytes))
			} else {
				add(rel, fmt.Sprintf("file exceeds maximum size of %d bytes", MaxFileBytes))
			}
			continue
		}
		totalSize += int64(len(data))
		if totalSize > MaxTotalUncompressed {
			add(rel, fmt.Sprintf("theme package exceeds maximum uncompressed size of %d bytes", MaxTotalUncompressed))
			continue
		}
		raw[rel] = data
	}

	if len(issues) > 0 {
		return nil, &ValidationError{Issues: issues}
	}
	if len(raw) == 0 {
		return nil, &ValidationError{Issues: []Issue{{Field: "file", Reason: "zip archive contains no files"}}}
	}

	var pkgFiles map[string][]byte
	var source string
	var artifact *ArtifactManifest

	if manifestRaw, ok := raw["manifest.json"]; ok {
		var probe map[string]any
		if err := json.Unmarshal(manifestRaw, &probe); err != nil {
			return nil, &ValidationError{Issues: []Issue{{Field: "manifest.json", Reason: "invalid JSON"}}}
		}
		format, _ := probe["format"].(string)
		artifactIntent := format == ArtifactFormat
		if !artifactIntent {
			for rel := range raw {
				if rel != "manifest.json" && strings.HasPrefix(rel, "theme/") {
					artifactIntent = true
					break
				}
			}
		}
		if artifactIntent {
			var am ArtifactManifest
			if err := json.Unmarshal(manifestRaw, &am); err != nil {
				return nil, &ValidationError{Issues: []Issue{{Field: "manifest.json", Reason: "invalid artifact manifest"}}}
			}
			var aIssues []Issue
			addA := func(field, reason string) {
				aIssues = append(aIssues, Issue{Field: field, Reason: reason})
			}
			if am.Format != ArtifactFormat {
				addA("manifest.json", fmt.Sprintf("unknown artifact format %q", am.Format))
			}
			if am.FormatVersion != ArtifactFormatVersion {
				addA("manifest.json", fmt.Sprintf("unsupported formatVersion %q", am.FormatVersion))
			}
			if am.ID == "" {
				addA("manifest.json", "missing id")
			}
			if am.Version == "" {
				addA("manifest.json", "missing version")
			}
			if !checksumValueRe.MatchString(am.Checksum) {
				addA("manifest.json", "missing/invalid checksum")
			}
			files := make(map[string][]byte, len(raw))
			for rel, data := range raw {
				if rel == "manifest.json" {
					continue
				}
				if !strings.HasPrefix(rel, "theme/") {
					addA(rel, "unexpected artifact entry (must be manifest.json or theme/...)")
					continue
				}
				inner := strings.TrimPrefix(rel, "theme/")
				if reason := unsafeThemePath(inner); reason != "" {
					addA(rel, reason)
					continue
				}
				files[inner] = data
			}
			if len(files) == 0 {
				addA("theme/", "artifact contains no theme files")
			}
			listed := make(map[string]ArtifactFileRecord, len(am.Files))
			for _, rec := range am.Files {
				if _, dup := listed[rec.Path]; dup {
					addA(rec.Path, "duplicate file in manifest.json files")
					continue
				}
				listed[rec.Path] = rec
				data, ok := files[rec.Path]
				if !ok {
					addA(rec.Path, "file listed in manifest.json but missing from artifact")
					continue
				}
				if int64(len(data)) != rec.Size {
					addA(rec.Path, "file size does not match manifest.json")
				}
				if !artifactFileDigR.MatchString(rec.SHA256) || rec.SHA256 != "sha256:"+SHA256Hex(data) {
					addA(rec.Path, "file content does not match manifest.json sha256")
				}
			}
			for rel := range files {
				if _, ok := listed[rel]; !ok {
					addA(rel, "file present in artifact but not listed in manifest.json")
				}
			}
			if len(aIssues) == 0 {
				recomputed, err := ComputeBundleChecksum(files)
				if err != nil {
					addA("theme.json", "invalid theme.json: "+err.Error())
				} else if recomputed != am.Checksum {
					addA("manifest.json", fmt.Sprintf("checksum mismatch: manifest %s, recomputed %s", am.Checksum, recomputed))
				}
			}
			if len(aIssues) > 0 {
				return nil, &ValidationError{Issues: aIssues}
			}
			pkgFiles = files
			source = SourceArtifactZip
			artifact = &am
		}
	}

	if pkgFiles == nil {
		// 普通主题 ZIP：theme.json 位于根或单一顶层目录下。
		if _, ok := raw["theme.json"]; ok {
			pkgFiles = raw
		} else {
			prefix := ""
			for rel := range raw {
				idx := strings.IndexByte(rel, '/')
				if idx <= 0 {
					return nil, &ValidationError{Issues: []Issue{{Field: "theme.json", Reason: "theme.json is missing"}}}
				}
				top := rel[:idx+1]
				if prefix == "" {
					prefix = top
				} else if prefix != top {
					return nil, &ValidationError{Issues: []Issue{{Field: "theme.json", Reason: "theme.json must be at archive root or under a single top-level directory"}}}
				}
			}
			if prefix == "" {
				return nil, &ValidationError{Issues: []Issue{{Field: "theme.json", Reason: "theme.json is missing"}}}
			}
			pkgFiles = make(map[string][]byte, len(raw))
			for rel, data := range raw {
				inner := strings.TrimPrefix(rel, prefix)
				if inner == "" {
					continue
				}
				if reason := unsafeThemePath(inner); reason != "" {
					return nil, &ValidationError{Issues: []Issue{{Field: rel, Reason: reason}}}
				}
				pkgFiles[inner] = data
			}
			if _, ok := pkgFiles["theme.json"]; !ok {
				return nil, &ValidationError{Issues: []Issue{{Field: "theme.json", Reason: "theme.json is missing"}}}
			}
		}
		source = SourceThemeZip
	}

	themeJSON, ok := pkgFiles["theme.json"]
	if !ok {
		return nil, &ValidationError{Issues: []Issue{{Field: "theme.json", Reason: "theme.json is missing"}}}
	}

	issues = append(issues, validatePackageFiles(pkgFiles)...)

	var themeObj map[string]any
	if err := json.Unmarshal(themeJSON, &themeObj); err != nil {
		issues = append(issues, Issue{Field: "theme.json", Reason: "invalid JSON"})
	} else {
		issues = append(issues, validateThemeManifest(themeObj)...)
	}

	if len(issues) > 0 {
		return nil, &ValidationError{Issues: issues}
	}

	canonical, err := CanonicalThemeJSON(themeJSON)
	if err != nil {
		return nil, &ValidationError{Issues: []Issue{{Field: "theme.json", Reason: err.Error()}}}
	}
	var manifestObj map[string]any
	if err := json.Unmarshal(canonical, &manifestObj); err != nil {
		return nil, &ValidationError{Issues: []Issue{{Field: "theme.json", Reason: "invalid theme manifest"}}}
	}
	themeKey := manifestObj["id"].(string)
	version := manifestObj["version"].(string)
	name := strings.TrimSpace(manifestObj["name"].(string))
	vendor := strings.TrimSpace(manifestObj["vendor"].(string))

	if artifact != nil {
		var aIssues []Issue
		if artifact.ID != themeKey {
			aIssues = append(aIssues, Issue{Field: "manifest.json", Reason: "id does not match theme.json id"})
		}
		if artifact.Version != version {
			aIssues = append(aIssues, Issue{Field: "manifest.json", Reason: "version does not match theme.json version"})
		}
		if len(aIssues) > 0 {
			return nil, &ValidationError{Issues: aIssues}
		}
	}

	checksum, err := ComputeBundleChecksum(pkgFiles)
	if err != nil {
		return nil, &ValidationError{Issues: []Issue{{Field: "theme.json", Reason: err.Error()}}}
	}

	fileList := make([]FileDigest, 0, len(pkgFiles))
	var sizeBytes int64
	for rel, data := range pkgFiles {
		fileList = append(fileList, FileDigest{Path: rel, Size: int64(len(data)), SHA256: SHA256Hex(data)})
		sizeBytes += int64(len(data))
	}
	sort.Slice(fileList, func(i, j int) bool { return fileList[i].Path < fileList[j].Path })

	return &Bundle{
		ThemeKey: themeKey, Version: version, Name: name, Vendor: vendor,
		Checksum: checksum, Source: source, Manifest: manifestObj,
		Files: pkgFiles, FileList: fileList, TotalSize: sizeBytes,
	}, nil
}

// validateEntryPath 校验 ZIP 条目路径安全并返回规范化主题相对路径。
func validateEntryPath(name string, isDir bool) (string, string) {
	if strings.ContainsRune(name, '\x00') {
		return "", "path contains NUL byte"
	}
	if strings.Contains(name, "\\") {
		return "", "backslash not allowed in path"
	}
	if strings.HasPrefix(name, "/") {
		return "", "absolute path not allowed"
	}
	if len(name) >= 2 && name[1] == ':' && ((name[0] >= 'a' && name[0] <= 'z') || (name[0] >= 'A' && name[0] <= 'Z')) {
		return "", "drive letter not allowed in path"
	}
	if strings.Contains(name, ":") {
		return "", "character ':' not allowed in path"
	}
	rel := name
	if isDir {
		rel = strings.TrimSuffix(rel, "/")
		if rel == "" {
			return "", "empty path"
		}
	}
	if strings.HasSuffix(rel, "/") {
		return "", "empty path segment"
	}
	segs := strings.Split(rel, "/")
	for _, seg := range segs {
		if seg == "" {
			return "", "empty path segment"
		}
		if seg == "." || seg == ".." {
			return "", "path traversal segment not allowed"
		}
		if strings.HasPrefix(seg, ".") {
			return "", "hidden files/directories not allowed"
		}
		if seg == "node_modules" {
			return "", "node_modules directory not allowed"
		}
	}
	if reason := unsafeThemePath(rel); reason != "" {
		return "", reason
	}
	return rel, ""
}

// unsafeThemePath 校验主题相对路径安全性（不含隐藏/路径穿越/非法字符）。
func unsafeThemePath(rel string) string {
	if rel == "" {
		return "empty path"
	}
	if strings.ContainsRune(rel, '\x00') {
		return "path contains NUL byte"
	}
	if strings.Contains(rel, "\\") {
		return "backslash not allowed in path"
	}
	if strings.HasPrefix(rel, "/") {
		return "absolute path not allowed"
	}
	if len(rel) >= 2 && rel[1] == ':' {
		return "drive letter not allowed in path"
	}
	for i := 0; i < len(rel); i++ {
		c := rel[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '.', c == '/':
		case c == '%':
			return "percent-encoding not allowed in path"
		default:
			return fmt.Sprintf("character %q not allowed in path", c)
		}
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" {
			return "empty path segment"
		}
		if seg == "." || seg == ".." {
			return "path traversal segment not allowed"
		}
		if strings.HasPrefix(seg, ".") {
			return "hidden files/directories not allowed"
		}
		if seg == "node_modules" {
			return "node_modules directory not allowed"
		}
	}
	return ""
}

func validatePackageFiles(files map[string][]byte) []Issue {
	var issues []Issue
	add := func(field, reason string) {
		issues = append(issues, Issue{Field: field, Reason: reason})
	}

	// config/settings_schema.json 必需：JSON 对象，且按 theme-kit theme-settings.schema.json 校验结构
	// （type=="object"、additionalProperties===false、properties 字段定义与 default 合法性）；
	// schema 形状合法时再校验每个字段的 labelKey 存在于 locales/en.default.json（theme-kit Rule 8 LABELKEY_MISSING；
	// schema 形状非法时提前返回、不做 labelKey 检查）。
	// config/settings_data.json 可选：存在时须为 JSON 对象，并在 schema 合法时按其深度校验
	// （字段类型/范围/HTML/URL/图片资源存在性/未知 key；image 资源按包内文件判断存在）。
	hasAsset := func(rel string) bool {
		_, ok := files[rel]
		return ok
	}
	schemaRaw, hasSchema := files["config/settings_schema.json"]
	var settingsSchema *SettingsSchema
	var schemaIssues []Issue
	if !hasSchema {
		add("config/settings_schema.json", "required file is missing")
	} else {
		settingsSchema, schemaIssues = ValidateSettingsSchemaShape(schemaRaw, hasAsset)
		issues = append(issues, schemaIssues...)
		if len(schemaIssues) == 0 {
			// 默认语言文件缺失/非法时 FlattenLocaleKeys 返回空集合，声明了 labelKey 的字段仍会报缺失
			// （与 theme-kit 在 locales/en.default.json 缺失时同时报 LOCALE_MISSING 与 LABELKEY_MISSING 一致）。
			issues = append(issues, ValidateSettingsLabelKeys(settingsSchema, FlattenLocaleKeys(files[DefaultLocalePath]), SettingsSchemaPath)...)
		}
	}
	if dataRaw, ok := files["config/settings_data.json"]; ok {
		var dataVal any
		if err := json.Unmarshal(dataRaw, &dataVal); err != nil {
			add("config/settings_data.json", "invalid JSON")
		} else if dataObj, isObj := dataVal.(map[string]any); !isObj || dataObj == nil {
			add("config/settings_data.json", "must be a JSON object")
		} else if hasSchema && len(schemaIssues) == 0 {
			issues = append(issues, ValidateSettingsData(settingsSchema, dataObj, hasAsset, "config/settings_data.json")...)
		}
	}

	// templates/: 只允许直接子级 .json，且必须在 v1 白名单内、不得为锁定交易页。
	tplCount := 0
	tplPaths := make([]string, 0)
	for rel := range files {
		if strings.HasPrefix(rel, "templates/") {
			tplPaths = append(tplPaths, rel)
		}
	}
	sort.Strings(tplPaths)
	for _, rel := range tplPaths {
		rest := strings.TrimPrefix(rel, "templates/")
		if strings.Contains(rest, "/") {
			add(rel, "template directory only allows .json files at top level")
			continue
		}
		if !strings.HasSuffix(rest, ".json") {
			add(rel, "template directory only allows .json files")
			continue
		}
		name := strings.TrimSuffix(rest, ".json")
		if lockedTemplateSet[name] {
			add(rel, fmt.Sprintf("template %q is a locked commerce page and cannot be provided by a theme", name))
			continue
		}
		if !templateNameSet[name] {
			add(rel, fmt.Sprintf("template %q is not in the v1 whitelist", name))
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal(files[rel], &obj); err != nil {
			add(rel, "invalid JSON")
			continue
		}
		tplCount++
	}
	if tplCount == 0 && len(tplPaths) == 0 {
		add("templates/", "templates directory is required")
	}

	// locales/: 至少一个 .json，直接子级，JSON 对象；必须包含默认语言 en.default.json。
	hasDefaultEn := false
	locPaths := make([]string, 0)
	for rel := range files {
		if strings.HasPrefix(rel, "locales/") {
			locPaths = append(locPaths, rel)
		}
	}
	sort.Strings(locPaths)
	for _, rel := range locPaths {
		rest := strings.TrimPrefix(rel, "locales/")
		if strings.Contains(rest, "/") {
			add(rel, "locales directory only allows .json files at top level")
			continue
		}
		if !strings.HasSuffix(rest, ".json") {
			add(rel, "locales directory only allows .json files")
			continue
		}
		fname := rest
		code := strings.TrimSuffix(fname, ".json")
		if fname == "en.default.json" {
			code = "en"
			hasDefaultEn = true
		}
		if !bcp47Re.MatchString(code) {
			add(rel, "invalid locale code (must be BCP47 such as zh-CN)")
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal(files[rel], &obj); err != nil {
			add(rel, "invalid JSON")
			continue
		}
	}
	if len(locPaths) == 0 {
		add("locales/", "locales directory is required")
	} else if !hasDefaultEn {
		add("locales/en.default.json", "default locale file is required")
	}

	// assets 总量限制（10 MiB）。
	var assetsTotal int64
	for rel, data := range files {
		if strings.HasPrefix(rel, "assets/") {
			assetsTotal += int64(len(data))
		}
	}
	if assetsTotal > MaxAssetsTotal {
		add("assets/", fmt.Sprintf("assets total size exceeds %d bytes", MaxAssetsTotal))
	}
	return issues
}

func validateThemeManifest(m map[string]any) []Issue {
	var issues []Issue
	add := func(field, reason string) {
		issues = append(issues, Issue{Field: field, Reason: reason})
	}
	if v, ok := m["schemaVersion"]; !ok || v != "1" {
		add("theme.json.schemaVersion", `must be "1"`)
	}
	id, _ := m["id"].(string)
	if !themeIDRe.MatchString(id) {
		add("theme.json.id", "must be reverse-domain style (^[a-z0-9]+(\\.[a-z0-9-]+)+$)")
	}
	version, _ := m["version"].(string)
	if !semverRe.MatchString(version) {
		add("theme.json.version", "must be SemVer")
	}
	for _, k := range []string{"name", "vendor"} {
		v, ok := m[k]
		if !ok {
			add("theme.json."+k, "required field is missing")
			continue
		}
		str, ok := v.(string)
		if !ok {
			add("theme.json."+k, "must be a string")
			continue
		}
		if strings.TrimSpace(str) == "" {
			add("theme.json."+k, "must not be empty")
		}
		if strings.ContainsAny(str, "<>") {
			add("theme.json."+k, "must not contain < or >")
		}
	}
	for _, k := range []string{"description", "license"} {
		if v, ok := m[k]; ok {
			if str, isStr := v.(string); !isStr || strings.TrimSpace(str) == "" || strings.ContainsAny(str, "<>") {
				add("theme.json."+k, "must be a non-empty string without < or >")
			}
		}
	}
	compat, ok := m["compatibility"].(map[string]any)
	if !ok {
		add("theme.json.compatibility", "required object is missing")
	} else {
		if compat["themeApi"] != "1" {
			add("theme.json.compatibility.themeApi", `must be "1"`)
		}
		if ns, ok := compat["niceshoply"].(string); !ok || strings.TrimSpace(ns) == "" {
			add("theme.json.compatibility.niceshoply", "must be a non-empty version range string")
		}
	}
	locales, ok := m["locales"].([]any)
	if !ok {
		add("theme.json.locales", "must be an array of locale codes")
	} else if len(locales) == 0 {
		add("theme.json.locales", "must not be empty")
	} else {
		hasEn := false
		for _, item := range locales {
			code, ok := item.(string)
			if !ok || code == "" || !bcp47Re.MatchString(code) {
				add("theme.json.locales", fmt.Sprintf("invalid locale code %q", fmt.Sprint(item)))
				continue
			}
			if code == "en" {
				hasEn = true
			}
		}
		if !hasEn {
			add("theme.json.locales", `must include "en"`)
		}
	}
	issues = append(issues, validateTokens(m["tokens"])...)
	return issues
}

func validateTokens(tokens any) []Issue {
	var issues []Issue
	add := func(field, reason string) {
		issues = append(issues, Issue{Field: field, Reason: reason})
	}
	t, ok := tokens.(map[string]any)
	if !ok {
		add("theme.json.tokens", "required object is missing")
		return issues
	}
	color, ok := t["color"].(map[string]any)
	if !ok {
		add("theme.json.tokens.color", "must be an object")
	} else {
		for _, k := range []string{"background", "surface", "text", "muted", "primary", "onPrimary", "border"} {
			v, ok := color[k].(string)
			if !ok || !hexColorRe.MatchString(v) {
				add("theme.json.tokens.color."+k, "must be a #RRGGBB color")
			}
		}
	}
	typo, ok := t["typography"].(map[string]any)
	if !ok {
		add("theme.json.tokens.typography", "must be an object")
	} else {
		if ff, ok := typo["fontFamily"].(string); !ok || strings.TrimSpace(ff) == "" {
			add("theme.json.tokens.typography.fontFamily", "must be a non-empty font stack string")
		}
		if _, ok := typo["baseSize"].(float64); !ok {
			add("theme.json.tokens.typography.baseSize", "must be a number")
		}
		if _, ok := typo["headingScale"].(float64); !ok {
			add("theme.json.tokens.typography.headingScale", "must be a number")
		}
	}
	if radius, ok := t["radius"].(map[string]any); !ok {
		add("theme.json.tokens.radius", "must be an object")
	} else {
		for _, k := range []string{"small", "medium", "large"} {
			if _, ok := radius[k].(float64); !ok {
				add("theme.json.tokens.radius."+k, "must be a number")
			}
		}
	}
	if spacing, ok := t["spacing"].(map[string]any); !ok {
		add("theme.json.tokens.spacing", "must be an object")
	} else {
		for _, k := range []string{"unit", "sectionGap"} {
			if _, ok := spacing[k].(float64); !ok {
				add("theme.json.tokens.spacing."+k, "must be a number")
			}
		}
	}
	if layout, ok := t["layout"].(map[string]any); !ok {
		add("theme.json.tokens.layout", "must be an object")
	} else {
		if _, ok := layout["pageWidth"].(float64); !ok {
			add("theme.json.tokens.layout.pageWidth", "must be a number")
		}
	}
	return issues
}

// SHA256Hex 返回内容 SHA-256 小写十六进制（不带算法前缀）。
func SHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// CanonicalThemeJSON 生成规范化 theme.json 字节：删除 checksum/signature 字段，按键名排序 stableStringify 后补 "\n"。
func CanonicalThemeJSON(raw []byte) ([]byte, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, errors.New("invalid JSON")
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("must be a JSON object")
	}
	delete(m, "checksum")
	delete(m, "signature")
	s, err := StableStringify(m)
	if err != nil {
		return nil, err
	}
	return []byte(s + "\n"), nil
}

// ComputeBundleChecksum 复刻 theme-kit computeThemeChecksum：
// 对路径字典序排序，计算 "<sha256(content)>  <relpath>\n" 记录拼接后的 SHA-256，
// 其中 theme.json 先经 CanonicalThemeJSON 规范化；返回 "sha256:<hex>"。
func ComputeBundleChecksum(files map[string][]byte) (string, error) {
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, rel := range keys {
		content := files[rel]
		if rel == "theme.json" {
			c, err := CanonicalThemeJSON(content)
			if err != nil {
				return "", err
			}
			content = c
		}
		record := SHA256Hex(content) + "  " + rel + "\n"
		h.Write([]byte(record))
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// StableStringify 复刻 theme-kit/JS stableStringify：对象键递归排序、无空白、字符串不转义 HTML、
// 数字按 JS JSON.stringify 语义格式化。
func StableStringify(v any) (string, error) {
	var b strings.Builder
	if err := writeStable(&b, v); err != nil {
		return "", err
	}
	return b.String(), nil
}

func writeStable(b *strings.Builder, v any) error {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if x {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case float64:
		b.WriteString(FormatJSNumber(x))
	case float32:
		b.WriteString(FormatJSNumber(float64(x)))
	case int:
		b.WriteString(FormatJSNumber(float64(x)))
	case int64:
		b.WriteString(FormatJSNumber(float64(x)))
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return err
		}
		b.WriteString(FormatJSNumber(f))
	case string:
		writeJSString(b, x)
	case []any:
		b.WriteByte('[')
		for i, item := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := writeStable(b, item); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return jsStringLess(keys[i], keys[j]) })
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			writeJSString(b, k)
			b.WriteByte(':')
			if err := writeStable(b, x[k]); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	default:
		return fmt.Errorf("unsupported JSON value type %T", v)
	}
	return nil
}

// writeJSString 按 JS JSON.stringify 规则引用字符串（关闭 HTML escaping）。
func writeJSString(b *strings.Builder, s string) {
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				fmt.Fprintf(b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
}

// jsStringLess 按 UTF-16 code unit 字典序比较（与 JS Array.prototype.sort 默认比较一致）。
func jsStringLess(a, b string) bool {
	ua := utf16.Encode([]rune(a))
	ub := utf16.Encode([]rune(b))
	for i := 0; i < len(ua) && i < len(ub); i++ {
		if ua[i] != ub[i] {
			return ua[i] < ub[i]
		}
	}
	return len(ua) < len(ub)
}

// FormatJSNumber 按 ECMAScript Number::toString / JSON.stringify 语义格式化数字。
func FormatJSNumber(f float64) string {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return "null"
	}
	if f == 0 {
		return "0"
	}
	neg := f < 0
	if neg {
		f = -f
	}
	s := strconv.FormatFloat(f, 'e', -1, 64)
	idx := strings.IndexByte(s, 'e')
	if idx < 0 {
		if neg {
			return "-" + s
		}
		return s
	}
	mant := s[:idx]
	exp, _ := strconv.Atoi(s[idx+1:])
	digits := strings.Replace(mant, ".", "", 1)
	k := len(digits)
	n := exp + 1
	var out string
	switch {
	case k <= n && n <= 21:
		out = digits + strings.Repeat("0", n-k)
	case 0 < n && n <= 21:
		out = digits[:n] + "." + digits[n:]
	case -6 < n && n <= 0:
		out = "0." + strings.Repeat("0", -n) + digits
	default:
		if k == 1 {
			out = digits
		} else {
			out = digits[:1] + "." + digits[1:]
		}
		e := n - 1
		if e >= 0 {
			out += "e+" + strconv.Itoa(e)
		} else {
			out += "e-" + strconv.Itoa(-e)
		}
	}
	if neg {
		out = "-" + out
	}
	return out
}

// ValidateAssetRelPath 校验公开资产读取路径（相对主题 assets/ 目录）：
// 仅允许小写字母、数字、'-'、'_'、'.' 与 '/'；无空段、无 '.'/'..'、无隐藏段、无控制/编码字符；
// 扩展名必须属于资源白名单且文件名满足 loader 规则。
func ValidateAssetRelPath(rel string) bool {
	if rel == "" || len(rel) > 512 {
		return false
	}
	if strings.ContainsRune(rel, '\x00') || strings.Contains(rel, "\\") || strings.HasPrefix(rel, "/") || strings.Contains(rel, ":") {
		return false
	}
	if strings.Contains(rel, "%") {
		return false
	}
	segs := strings.Split(rel, "/")
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, ".") {
			return false
		}
		if seg == "node_modules" {
			return false
		}
	}
	ext := strings.ToLower(path.Ext(rel))
	if !AllowedAssetExtensions[ext] {
		return false
	}
	// 所有路径段中的文件名也需满足小写资源命名规则（与 loader.walk 对 entry.name 的校验一致）。
	if !assetBaseNameRe.MatchString(path.Base(rel)) {
		return false
	}
	for i := 0; i < len(rel); i++ {
		c := rel[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '.', c == '/':
		default:
			return false
		}
	}
	return true
}

// AssetContentType 按扩展名返回公开资产 Content-Type。
func AssetContentType(rel string) string {
	switch strings.ToLower(path.Ext(rel)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".avif":
		return "image/avif"
	case ".svg":
		return "image/svg+xml"
	case ".woff2":
		return "font/woff2"
	default:
		return "application/octet-stream"
	}
}

// IsTemplateName 判断是否为 v1 白名单模板名。
func IsTemplateName(name string) bool { return templateNameSet[name] }

// ValidSemVer 判断字符串是否为合法 SemVer（major.minor.patch[-pre][+build]），
// 供主题管理 HTTP 层校验请求参数（如 POST /api/admin/v1/themes/market 的 version）。
func ValidSemVer(s string) bool { return semverRe.MatchString(s) }

// IsLockedTemplate 判断是否为锁定交易页模板名。
func IsLockedTemplate(name string) bool { return lockedTemplateSet[name] }
