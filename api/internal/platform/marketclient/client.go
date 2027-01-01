// Package marketclient 实现 NiceShoply 访问 Market Public API（RFC-2027-008，契约
// niceshoply-market-public-v1.yaml）的最小 HTTP 客户端：公开浏览/条目详情/版本元数据/制品下载。
//
// 边界：
//   - 不承载业务逻辑（不读写本地数据库、不做 Manifest/主题包校验），只负责 HTTP 请求、响应解析、
//     大小上限与超时，以及下载制品的 checksum 一致性校验辅助；
//   - Market 是 NiceShoply 的可选上游：未配置（BaseURL 为空）/网络错误/超时/5xx/429/非预期响应
//     统一包装为 ErrUnavailable（调用方映射 503 MARKET_UNAVAILABLE）；
//   - 404 → ErrNotFound，410 MARKET_VERSION_GONE → ErrGone（调用方映射 404 MARKET_LISTING_NOT_FOUND）；
//     400 → ErrBadRequest（列表代理映射 400 VALIDATION_FAILED）；下载超过大小上限 → ErrArtifactTooLarge。
package marketclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// 默认值（可通过 config 环境变量覆盖：MARKET_HTTP_TIMEOUT_SECONDS / MARKET_DOWNLOAD_TIMEOUT_SECONDS /
// MARKET_MAX_ARTIFACT_BYTES）。
const (
	DefaultTimeout          = 5 * time.Second
	DefaultDownloadTimeout  = 30 * time.Second
	DefaultMaxArtifactBytes = int64(16 << 20) // 16 MiB（略大于 Market 上传上限 15 MiB）
	maxJSONResponseBytes    = int64(4 << 20)  // JSON 响应体读取上限（列表/详情/版本元数据）
	maxErrorResponseBytes   = int64(64 << 10) // 错误响应体读取上限
	marketListingsPath      = "/api/v1/listings"
	headerMarketChecksum    = "X-Market-Checksum"
	headerETag              = "ETag"
	contentTypeJSON         = "application/json"
	contentTypeZip          = "application/zip"
)

var (
	// ErrUnavailable 表示 Market 未配置/不可达/超时/5xx/429/响应不符合契约；调用方应映射 503 MARKET_UNAVAILABLE。
	ErrUnavailable = errors.New("market is unavailable")
	// ErrNotConfigured 表示 MARKET_BASE_URL 未配置（其本身也是 ErrUnavailable 的包装，errors.Is(err, ErrUnavailable) 为真）。
	ErrNotConfigured = fmt.Errorf("market is not configured (MARKET_BASE_URL): %w", ErrUnavailable)
	// ErrNotFound 表示 Market 返回 404（条目/版本不存在或未发布）。
	ErrNotFound = errors.New("market resource not found")
	// ErrGone 表示 Market 返回 410 MARKET_VERSION_GONE（条目曾发布但已下架）。
	ErrGone = errors.New("market version is gone")
	// ErrBadRequest 表示 Market 返回 400（请求参数被 Market 拒绝）。
	ErrBadRequest = errors.New("market rejected the request")
	// ErrRateLimited 表示 Market 返回 429 RATE_LIMITED。
	ErrRateLimited = errors.New("market rate limited the request")
	// ErrArtifactTooLarge 表示下载制品超过 MARKET_MAX_ARTIFACT_BYTES 上限。
	ErrArtifactTooLarge = errors.New("market artifact exceeds size limit")
	// ErrChecksumMismatch 表示 X-Market-Checksum 响应头缺失/非法，或与实际字节/版本元数据 checksum 不一致。
	ErrChecksumMismatch = errors.New("market artifact checksum mismatch")
)

// Error 是携带上游状态码/Market 错误码的客户端错误；Unwrap 返回对应哨兵（errors.Is 可用）。
type Error struct {
	Kind    error
	Status  int
	Code    string // Market ErrorResponse.code（若可解析）
	Message string
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	msg := e.Message
	if msg == "" {
		msg = e.Kind.Error()
	}
	if e.Status > 0 {
		return fmt.Sprintf("market client: %s (status=%d code=%s)", msg, e.Status, e.Code)
	}
	return "market client: " + msg
}

// Unwrap 返回哨兵错误，支持 errors.Is(err, ErrUnavailable/ErrNotFound/...) 判断。
func (e *Error) Unwrap() error { return e.Kind }

func errf(kind error, status int, format string, args ...any) *Error {
	return &Error{Kind: kind, Status: status, Message: fmt.Sprintf(format, args...)}
}

// 契约响应结构（Market Public API `ListingSummary`/`ListingDetail`/`ListingVersion`/`ListingList` 的最小映射）。
// 时间字段以原始 RFC3339 文本透传，避免二次格式化改变精度；未知字段忽略以保持前向兼容。

// DeveloperRef 条目开发者摘要。
type DeveloperRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// ListingSummary Market 已发布条目摘要。
type ListingSummary struct {
	ID            string       `json:"id"`
	Type          string       `json:"type"`
	Identifier    string       `json:"identifier"`
	Name          string       `json:"name"`
	Summary       string       `json:"summary"`
	Category      string       `json:"category"`
	Developer     DeveloperRef `json:"developer"`
	Status        string       `json:"status"`
	License       string       `json:"license"`
	CompatRange   string       `json:"compat_range"`
	LatestVersion *string      `json:"latest_version"`
	UpdatedAt     string       `json:"updated_at"`
}

// ListingList 游标分页条目列表。
type ListingList struct {
	Items      []ListingSummary `json:"items"`
	NextCursor *string          `json:"next_cursor"`
}

// ListingVersion Market 版本元数据（公开接口仅已发布版本）。
type ListingVersion struct {
	ID              string  `json:"id"`
	ListingID       string  `json:"listing_id"`
	Version         string  `json:"version"`
	Checksum        string  `json:"checksum"`
	SignatureStatus string  `json:"signature_status"`
	Signature       *string `json:"signature"`
	SizeBytes       int64   `json:"size_bytes"`
	Changelog       string  `json:"changelog"`
	CompatRange     string  `json:"compat_range"`
	ReviewStatus    string  `json:"review_status"`
	ReviewReason    *string `json:"review_reason"`
	CreatedAt       string  `json:"created_at"`
	PublishedAt     *string `json:"published_at"`
}

// ListingDetail Market 条目详情（versions 为已发布版本摘要）。
type ListingDetail struct {
	ID            string           `json:"id"`
	Type          string           `json:"type"`
	Identifier    string           `json:"identifier"`
	Name          string           `json:"name"`
	Summary       string           `json:"summary"`
	Description   string           `json:"description"`
	Category      string           `json:"category"`
	Developer     DeveloperRef     `json:"developer"`
	Status        string           `json:"status"`
	License       string           `json:"license"`
	Tags          []string         `json:"tags"`
	CompatRange   string           `json:"compat_range"`
	Capabilities  []string         `json:"capabilities"`
	Screenshots   []string         `json:"screenshots"`
	Versions      []ListingVersion `json:"versions"`
	LatestVersion *string          `json:"latest_version"`
	CreatedAt     string           `json:"created_at"`
	UpdatedAt     string           `json:"updated_at"`
	PublishedAt   *string          `json:"published_at"`
}

// Artifact 下载得到的原始制品字节与响应头。
type Artifact struct {
	Bytes       []byte
	Checksum    string // X-Market-Checksum 响应头原值（已去空白；缺失时为空，由 VerifyArtifact 判为不一致）
	ETag        string
	ContentType string
}

// ListQuery Market 公开列表查询参数（admin 代理仅透传 type/q/cursor/limit）。
type ListQuery struct {
	Type   string
	Q      string
	Cursor string
	Limit  int
}

// Client Market Public API 客户端。字段可在装配后按需覆盖（测试注入自定义 HTTP client / 超时）。
type Client struct {
	BaseURL          string
	HTTP             *http.Client
	Timeout          time.Duration
	DownloadTimeout  time.Duration
	MaxArtifactBytes int64
}

// New 创建 Market 客户端：baseURL 为空表示未配置（不阻止服务启动，调用时返回 ErrNotConfigured）。
// timeout <= 0 时使用 DefaultTimeout（5s）；
// downloadTimeout > 0 时使用显式配置的下载超时（MARKET_DOWNLOAD_TIMEOUT_SECONDS，独立于元数据请求超时）；
// downloadTimeout <= 0 时使用默认 max(DefaultDownloadTimeout(30s), timeout)（保持旧行为，向后兼容）；
// maxArtifactBytes <= 0 时使用 DefaultMaxArtifactBytes（16 MiB）。
func New(baseURL string, timeout, downloadTimeout time.Duration, maxArtifactBytes int64) *Client {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	if downloadTimeout <= 0 {
		downloadTimeout = DefaultDownloadTimeout
		if timeout > downloadTimeout {
			downloadTimeout = timeout
		}
	}
	if maxArtifactBytes <= 0 {
		maxArtifactBytes = DefaultMaxArtifactBytes
	}
	return &Client{
		BaseURL:          strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		HTTP:             &http.Client{},
		Timeout:          timeout,
		DownloadTimeout:  downloadTimeout,
		MaxArtifactBytes: maxArtifactBytes,
	}
}

// Configured 判断是否配置了 MARKET_BASE_URL（未配置视为 Market 不可用 → 503 MARKET_UNAVAILABLE）。
func (c *Client) Configured() bool {
	return c != nil && strings.TrimSpace(c.BaseURL) != ""
}

func (c *Client) httpClient() *http.Client {
	if c != nil && c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

func (c *Client) requestTimeout() time.Duration {
	if c != nil && c.Timeout > 0 {
		return c.Timeout
	}
	return DefaultTimeout
}

func (c *Client) downloadTimeout() time.Duration {
	if c != nil && c.DownloadTimeout > 0 {
		return c.DownloadTimeout
	}
	return DefaultDownloadTimeout
}

func (c *Client) maxArtifactBytes() int64 {
	if c != nil && c.MaxArtifactBytes > 0 {
		return c.MaxArtifactBytes
	}
	return DefaultMaxArtifactBytes
}

// transportError 将网络/超时/上下文取消错误包装为 ErrUnavailable。
func transportError(err error) *Error {
	if err == nil {
		return nil
	}
	msg := "market request failed"
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || isTimeout(err) {
		msg = "market request timed out"
	}
	return &Error{Kind: ErrUnavailable, Message: msg + ": " + err.Error()}
}

func isTimeout(err error) bool {
	type timeout interface{ Timeout() bool }
	var t timeout
	return errors.As(err, &t) && t.Timeout()
}

type marketErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// errorFromResponse 按 Market 契约将非 200 响应映射到错误类别（404/410/400/429/其余不可用）。
func errorFromResponse(resp *http.Response, body []byte) *Error {
	var mb marketErrorBody
	_ = json.Unmarshal(body, &mb)
	e := &Error{Status: resp.StatusCode, Code: mb.Code, Message: mb.Message}
	switch resp.StatusCode {
	case http.StatusNotFound:
		e.Kind = ErrNotFound
	case http.StatusGone:
		e.Kind = ErrGone
	case http.StatusBadRequest:
		e.Kind = ErrBadRequest
	case http.StatusTooManyRequests:
		e.Kind = ErrRateLimited
	default:
		e.Kind = ErrUnavailable
	}
	if e.Message == "" {
		if e.Code != "" {
			e.Message = "market returned " + e.Code
		} else {
			e.Message = "market returned status " + strconv.Itoa(resp.StatusCode)
		}
	}
	return e
}

// getJSON 发起 GET 请求并解析 200 JSON 响应；非 200 映射为 *Error。
func (c *Client) getJSON(ctx context.Context, path string, out any) error {
	if !c.Configured() {
		return &Error{Kind: ErrNotConfigured, Message: "market is not configured (MARKET_BASE_URL)"}
	}
	reqCtx, cancel := context.WithTimeout(ctx, c.requestTimeout())
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, c.BaseURL+path, nil)
	if err != nil {
		return errf(ErrUnavailable, 0, "invalid market request: %v", err)
	}
	req.Header.Set("Accept", contentTypeJSON)
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return transportError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxJSONResponseBytes+1))
	if err != nil {
		return transportError(err)
	}
	if resp.StatusCode != http.StatusOK {
		return errorFromResponse(resp, body)
	}
	if int64(len(body)) > maxJSONResponseBytes {
		return errf(ErrUnavailable, resp.StatusCode, "market response exceeds %d bytes", maxJSONResponseBytes)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return errf(ErrUnavailable, resp.StatusCode, "market returned malformed JSON: %v", err)
	}
	return nil
}

// ListListings 代理调用 GET /api/v1/listings（仅返回已发布条目；q/type/cursor/limit 透传）。
func (c *Client) ListListings(ctx context.Context, q ListQuery) (*ListingList, error) {
	vals := url.Values{}
	if v := strings.TrimSpace(q.Type); v != "" {
		vals.Set("type", v)
	}
	if v := strings.TrimSpace(q.Q); v != "" {
		vals.Set("q", v)
	}
	if v := strings.TrimSpace(q.Cursor); v != "" {
		vals.Set("cursor", v)
	}
	if q.Limit > 0 {
		vals.Set("limit", strconv.Itoa(q.Limit))
	}
	path := marketListingsPath
	if enc := vals.Encode(); enc != "" {
		path += "?" + enc
	}
	var out ListingList
	if err := c.getJSON(ctx, path, &out); err != nil {
		return nil, err
	}
	if out.Items == nil {
		out.Items = []ListingSummary{}
	}
	return &out, nil
}

// GetListing 调用 GET /api/v1/listings/{listingId} 返回条目详情（未发布/已下架由 Market 统一 404）。
func (c *Client) GetListing(ctx context.Context, listingID string) (*ListingDetail, error) {
	var out ListingDetail
	if err := c.getJSON(ctx, marketListingsPath+"/"+url.PathEscape(strings.TrimSpace(listingID)), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetVersion 调用 GET /api/v1/listings/{listingId}/versions/{version} 返回指定已发布版本元数据。
func (c *Client) GetVersion(ctx context.Context, listingID, version string) (*ListingVersion, error) {
	var out ListingVersion
	path := marketListingsPath + "/" + url.PathEscape(strings.TrimSpace(listingID)) +
		"/versions/" + url.PathEscape(strings.TrimSpace(version))
	if err := c.getJSON(ctx, path, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ResolveLatestVersion 调 GetListing 返回 Market 声明的最高已发布版本（latest_version）。
// 注意：`source_type=market` 省略 market_version 时的选择规则还要求 compat_range 匹配当前 NiceShoply 版本，
// 该带兼容过滤的选择由 extension/app 基于 ListingDetail.versions 完成；本方法为无语义过滤的便捷入口。
func (c *Client) ResolveLatestVersion(ctx context.Context, listingID string) (string, error) {
	detail, err := c.GetListing(ctx, listingID)
	if err != nil {
		return "", err
	}
	if detail.LatestVersion == nil || strings.TrimSpace(*detail.LatestVersion) == "" {
		return "", &Error{Kind: ErrNotFound, Status: http.StatusNotFound, Message: "market listing has no published version"}
	}
	return strings.TrimSpace(*detail.LatestVersion), nil
}

// DownloadVersion 调用 GET /api/v1/listings/{listingId}/versions/{version}/download 流式读取制品 ZIP：
// 读取上限为 MaxArtifactBytes（默认 16 MiB，超过返回 ErrArtifactTooLarge）；返回字节与 X-Market-Checksum/ETag 头。
// 调用方必须再用 VerifyArtifact 校验 checksum 后才可进入解包/安装流程。
func (c *Client) DownloadVersion(ctx context.Context, listingID, version string) (*Artifact, error) {
	if !c.Configured() {
		return nil, &Error{Kind: ErrNotConfigured, Message: "market is not configured (MARKET_BASE_URL)"}
	}
	reqCtx, cancel := context.WithTimeout(ctx, c.downloadTimeout())
	defer cancel()
	path := marketListingsPath + "/" + url.PathEscape(strings.TrimSpace(listingID)) +
		"/versions/" + url.PathEscape(strings.TrimSpace(version)) + "/download"
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, c.BaseURL+path, nil)
	if err != nil {
		return nil, errf(ErrUnavailable, 0, "invalid market download request: %v", err)
	}
	req.Header.Set("Accept", contentTypeZip)
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, transportError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorResponseBytes))
		return nil, errorFromResponse(resp, body)
	}
	limit := c.maxArtifactBytes()
	if resp.ContentLength > limit {
		return nil, errf(ErrArtifactTooLarge, resp.StatusCode, "market artifact exceeds maximum allowed size of %d bytes", limit)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, transportError(err)
	}
	if int64(len(data)) > limit {
		return nil, errf(ErrArtifactTooLarge, resp.StatusCode, "market artifact exceeds maximum allowed size of %d bytes", limit)
	}
	return &Artifact{
		Bytes:       data,
		Checksum:    strings.TrimSpace(resp.Header.Get(headerMarketChecksum)),
		ETag:        strings.TrimSpace(resp.Header.Get(headerETag)),
		ContentType: resp.Header.Get("Content-Type"),
	}, nil
}

var checksumPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// ValidChecksum 判断字符串是否为 Market 契约格式的 checksum（`sha256:<64 位小写 hex>`）。
func ValidChecksum(s string) bool { return checksumPattern.MatchString(s) }

// ChecksumBytes 计算 ZIP 原始字节的 `sha256:<lowercase hex>`。
func ChecksumBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// VerifyArtifact 校验下载制品完整性（RFC-2027-008 §4.7/§4.8）：
//  1. 响应头 X-Market-Checksum 必须存在且符合 `sha256:<64 hex>` 格式；
//  2. 响应头值必须等于下载字节的 SHA-256；
//  3. Market 版本元数据声明的 checksum（declaredChecksum）必须合法且等于下载字节的 SHA-256。
//
// 任一不满足返回包装 ErrChecksumMismatch 的错误（调用方映射 EXT_PACKAGE_CHECKSUM_MISMATCH /
// THEME_CHECKSUM_MISMATCH，且不写入任何本地状态）。
func VerifyArtifact(a *Artifact, declaredChecksum string) error {
	if a == nil {
		return &Error{Kind: ErrChecksumMismatch, Message: "market artifact is missing"}
	}
	actual := ChecksumBytes(a.Bytes)
	header := strings.TrimSpace(a.Checksum)
	if !ValidChecksum(header) {
		return &Error{Kind: ErrChecksumMismatch, Message: "market download response is missing a valid X-Market-Checksum header"}
	}
	if header != actual {
		return &Error{Kind: ErrChecksumMismatch, Message: "market artifact bytes do not match X-Market-Checksum"}
	}
	declared := strings.TrimSpace(declaredChecksum)
	if !ValidChecksum(declared) {
		return &Error{Kind: ErrChecksumMismatch, Message: "market version metadata has a missing or invalid checksum"}
	}
	if declared != actual {
		return &Error{Kind: ErrChecksumMismatch, Message: "market artifact bytes do not match market version checksum"}
	}
	return nil
}
