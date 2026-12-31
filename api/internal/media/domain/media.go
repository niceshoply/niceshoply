// Package domain 定义媒体库域纯规则：内容类型白名单识别、文件名清洗、存储 key 与路径安全、图片尺寸解码。
package domain

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/ids"
)

// 媒体库常量。
const (
	PermMediaWrite        = "media:write"
	DefaultMaxBytes int64 = 10 << 20 // 10 MiB
	MaxFilenameLen        = 200
)

// ErrDimensionsUnsupported 表示该内容类型不支持标准库尺寸解码（如 image/webp）。
var ErrDimensionsUnsupported = errors.New("image dimensions unsupported for content type")

var allowedExt = map[string]string{
	"image/jpeg": "jpg",
	"image/png":  "png",
	"image/webp": "webp",
	"image/gif":  "gif",
}

var extContentType = map[string]string{
	"jpg":  "image/jpeg",
	"png":  "image/png",
	"webp": "image/webp",
	"gif":  "image/gif",
}

var fileNameRE = regexp.MustCompile(`^([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\.(jpg|png|webp|gif)$`)

// Asset 媒体资产实体。
type Asset struct {
	ID          string
	Filename    string
	ContentType string
	SizeBytes   int64
	SHA256      string
	Width       *int
	Height      *int
	StorageKey  string
	URL         string
	Status      string
	UploadedBy  *string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// AllowedContentTypes 返回允许上传的内容类型（按稳定顺序）。
func AllowedContentTypes() []string {
	return []string{"image/jpeg", "image/png", "image/webp", "image/gif"}
}

// ExtForContentType 返回规范存储扩展名；未知类型返回空串。
func ExtForContentType(contentType string) string { return allowedExt[contentType] }

// ContentTypeForExt 返回扩展名对应内容类型；未知扩展名返回空串。
func ContentTypeForExt(ext string) string { return extContentType[ext] }

// DetectContentType 基于内容魔数识别图片类型，仅接受白名单：image/jpeg、image/png、image/webp、image/gif。
// 不信任客户端 Content-Type 与文件扩展名；SVG/HTML/文本等一律拒绝。
func DetectContentType(data []byte) (contentType, ext string, ok bool) {
	if len(data) == 0 {
		return "", "", false
	}
	// WebP：RIFF....WEBP
	if len(data) >= 12 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		return "image/webp", "webp", true
	}
	ct := http.DetectContentType(data)
	ext, ok = allowedExt[ct]
	if !ok || ct == "image/webp" {
		return "", "", false
	}
	return ct, ext, true
}

// Dimensions 解码图片宽高：jpeg/png/gif 使用标准库 DecodeConfig，解码失败返回错误；
// webp 不支持则返回 ErrDimensionsUnsupported（调用方将宽高存 NULL）。
func Dimensions(contentType string, data []byte) (*int, *int, error) {
	switch contentType {
	case "image/jpeg", "image/png", "image/gif":
		cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			return nil, nil, fmt.Errorf("decode image config: %w", err)
		}
		if cfg.Width <= 0 || cfg.Height <= 0 {
			return nil, nil, errors.New("invalid image dimensions")
		}
		w, h := cfg.Width, cfg.Height
		return &w, &h, nil
	case "image/webp":
		return nil, nil, ErrDimensionsUnsupported
	default:
		return nil, nil, ErrDimensionsUnsupported
	}
}

// SanitizeFilename 清洗上传文件名（仅用于展示，绝不参与存储路径）：
// 去目录部分（`/` 与 `\`）、控制字符、首尾空白与点；按 rune 限长 200；空结果回退 `asset.<ext>`。
func SanitizeFilename(name, ext string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	var b strings.Builder
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	s := strings.Trim(strings.TrimSpace(b.String()), ". ")
	if r := []rune(s); len(r) > MaxFilenameLen {
		s = strings.Trim(string(r[:MaxFilenameLen]), ". ")
	}
	if s == "" || s == "." || s == ".." {
		if _, ok := extContentType[ext]; !ok {
			ext = "bin"
		}
		return "asset." + ext
	}
	return s
}

// StorageKey 生成租户前缀存储 key：`t/{tenant_id}/media/{asset_id}.{ext}`。
// tenant/asset 必须为合法 UUID（规范化为小写）；ext 仅允许白名单扩展名。
func StorageKey(tenantID, assetID, ext string) (string, error) {
	tid := ids.Normalize(tenantID)
	aid := ids.Normalize(assetID)
	if tid == "" || aid == "" {
		return "", errors.New("invalid tenant or asset id")
	}
	if _, ok := extContentType[ext]; !ok {
		return "", fmt.Errorf("unsupported extension %q", ext)
	}
	return "t/" + tid + "/media/" + aid + "." + ext, nil
}

// SafeJoin 将相对存储 key 安全拼接到 root 内；拒绝绝对路径、反斜杠、空段、`.`/`..` 段与逃逸 root 的结果。
func SafeJoin(root, key string) (string, error) {
	if key == "" || strings.ContainsRune(key, 0) || strings.Contains(key, "\\") {
		return "", errors.New("invalid storage key")
	}
	if strings.HasPrefix(key, "/") {
		return "", errors.New("invalid storage key")
	}
	for _, seg := range strings.Split(key, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", errors.New("invalid storage key")
		}
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	joined := filepath.Join(rootAbs, filepath.FromSlash(key))
	rel, err := filepath.Rel(rootAbs, joined)
	if err != nil {
		return "", err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", errors.New("storage key escapes media root")
	}
	return joined, nil
}

// ParseFileName 解析公开访问文件名 `{asset_uuid}.{ext}`，返回资产 ID 与扩展名；非法格式返回 false。
func ParseFileName(fileName string) (assetID, ext string, ok bool) {
	m := fileNameRE.FindStringSubmatch(fileName)
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// ValidateSize 校验上传字节数：空文件返回 400 VALIDATION_REQUIRED_FIELD（file）；超过 max 返回 400 VALIDATION_FAILED。
func ValidateSize(n, max int64) error {
	if n <= 0 {
		return apperr.Required("file")
	}
	if max > 0 && n > max {
		return apperr.Validation("file", fmt.Sprintf("file exceeds maximum size of %d bytes", max))
	}
	return nil
}

// SHA256Hex 计算内容 SHA-256 小写十六进制。
func SHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
