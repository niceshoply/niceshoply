package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"niceshoply/api/internal/networkconnector/domain"
	"niceshoply/api/internal/platform/ids"
)

// remoteError 表示 Network 返回的非 2xx 错误（只保留错误码与截断消息，不包含密钥）。
type remoteError struct {
	Status  int
	Code    string
	Message string
}

func (e *remoteError) Error() string {
	return fmt.Sprintf("network response %d %s: %s", e.Status, e.Code, e.Message)
}

func parseRemoteError(status int, body []byte) *remoteError {
	re := &remoteError{Status: status, Code: "HTTP_" + strconv.Itoa(status), Message: http.StatusText(status)}
	var payload domain.ErrorResponse
	if len(bytes.TrimSpace(body)) > 0 && json.Unmarshal(body, &payload) == nil {
		if payload.Code != "" {
			re.Code = payload.Code
		}
		if payload.Message != "" {
			re.Message = truncateText(strings.TrimSpace(payload.Message), 200)
		}
	}
	return re
}

func (s *Service) postJSON(ctx context.Context, target string, rawBody []byte, headers map[string]string, timeout time.Duration) (int, []byte, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(rawBody))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "niceshoply-networkconnector/1")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := s.httpClient().Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, body, nil
}

// registerNode 调用 Network POST /connector/v1/nodes/register（不签名，事务外调用）。
func (s *Service) registerNode(ctx context.Context, baseURL string, in domain.NodeRegisterRequest) (*domain.NodeRegisterResponse, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	status, body, err := s.postJSON(ctx, strings.TrimRight(baseURL, "/")+"/connector/v1/nodes/register", raw, nil, s.registerTimeout())
	if err != nil {
		return nil, err
	}
	if status != http.StatusCreated && status != http.StatusOK {
		return nil, parseRemoteError(status, body)
	}
	var out domain.NodeRegisterResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, errors.New("malformed node register response")
	}
	return &out, nil
}

// signedPost 向 Connector v1 已签名端点发送原始请求体（签名绑定 rawBody 原始字节）。
func (s *Service) signedPost(ctx context.Context, conn *connectionRow, secret, path string, rawBody []byte) (int, []byte, error) {
	ts := s.now().Unix()
	sig := domain.Sign(secret, ts, rawBody)
	headers := map[string]string{
		domain.NodeIDHeader:    conn.NodeID,
		domain.TimestampHeader: strconv.FormatInt(ts, 10),
		domain.SignatureHeader: sig,
	}
	target := strings.TrimRight(conn.NetworkBaseURL, "/") + path
	return s.postJSON(ctx, target, rawBody, headers, 0)
}

// revokeRemoteNode 尽力调用 Network 管理端撤销节点端点（需要配置 NETWORK_CONNECTOR_NETWORK_ADMIN_TOKEN）。
func (s *Service) revokeRemoteNode(ctx context.Context, baseURL, nodeID string) error {
	if s.NetworkAdminToken == "" {
		return nil
	}
	target := strings.TrimRight(baseURL, "/") + "/api/admin/v1/nodes/" + url.PathEscape(nodeID) + "/revoke"
	headers := map[string]string{
		"Authorization":   "Bearer " + s.NetworkAdminToken,
		"Idempotency-Key": ids.New(),
	}
	status, body, err := s.postJSON(ctx, target, []byte(`{}`), headers, s.registerTimeout())
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return parseRemoteError(status, body)
	}
	return nil
}
