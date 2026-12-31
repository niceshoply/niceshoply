package sidecar

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// Sidecar RPC v1 wire contract (mirrors niceshoply-plugin-kit sdk/sidecar-go; this package
// must not import the plugin-kit module, so the types are re-declared with identical JSON
// field names).
const (
	rpcPathPrefix      = "/sidecar.v1.SidecarExtension/"
	methodHealth       = "Health"
	methodInvokeHook   = "InvokeHook"
	methodDeliverEvent = "DeliverEvent"
	methodShutdown     = "Shutdown"
)

// HealthRequest is the empty Health request body.
type HealthRequest struct{}

// HealthResponse is returned by POST /sidecar.v1.SidecarExtension/Health.
type HealthResponse struct {
	Status  string `json:"status"`
	Version string `json:"version"`
}

// Explanation is a structured, user-facing explanation attached to a hook output.
type Explanation struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// InvokeHookRequest is the InvokeHook request body.
type InvokeHookRequest struct {
	Hook         string          `json:"hook"`
	InvocationID string          `json:"invocationId"`
	DeadlineMS   int             `json:"deadlineMs"`
	Token        string          `json:"token"`
	Input        json.RawMessage `json:"input"`
}

// InvokeHookResponse is the InvokeHook response body.
type InvokeHookResponse struct {
	Output      json.RawMessage `json:"output"`
	Explanation []Explanation   `json:"explanation"`
}

// EventEnvelope is the event payload delivered through DeliverEvent.
type EventEnvelope struct {
	ID          string          `json:"id"`
	Type        string          `json:"type"`
	Source      string          `json:"source"`
	Time        string          `json:"time"`
	Subject     string          `json:"subject"`
	DataVersion int             `json:"data_version"`
	TenantID    string          `json:"tenant_id"`
	Data        json.RawMessage `json:"data"`
}

// DeliverEventRequest is the DeliverEvent request body.
type DeliverEventRequest struct {
	Event      EventEnvelope `json:"event"`
	DeliveryID string        `json:"deliveryId"`
	Token      string        `json:"token"`
}

// DeliverEventResponse is the DeliverEvent response body.
type DeliverEventResponse struct {
	Accepted bool `json:"accepted"`
}

// ShutdownRequest is the empty Shutdown request body.
type ShutdownRequest struct{}

// ShutdownResponse is the Shutdown response body.
type ShutdownResponse struct {
	Accepted bool `json:"accepted"`
}

// ErrorResponse is the Sidecar RPC v1 error body.
type ErrorResponse struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// rpcClient is the supervisor's Sidecar RPC v1 HTTP JSON client for one child process.
type rpcClient struct {
	baseURL   string
	token     string
	http      *http.Client
	transport *http.Transport
}

func (c *rpcClient) close() {
	if c.transport != nil {
		c.transport.CloseIdleConnections()
	}
}

// call POSTs a JSON request to /sidecar.v1.SidecarExtension/<method> with the instance's
// short-lived Bearer token and decodes the response into out.
func (c *rpcClient) call(ctx context.Context, method string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("%w: encode %s request: %v", ErrInvalidArgument, method, err)
	}
	url := c.baseURL + rpcPathPrefix + method
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return &transportError{err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return mapClientError(ctx, method, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxRPCResponseBytes+1))
	if err != nil {
		return mapClientError(ctx, method, err)
	}
	if len(data) > maxRPCResponseBytes {
		return &protocolError{msg: method + " response exceeds size limit"}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var rpcErr ErrorResponse
		if jerr := json.Unmarshal(data, &rpcErr); jerr == nil && rpcErr.Code != "" {
			return &RPCError{Code: rpcErr.Code, Message: rpcErr.Message, Status: resp.StatusCode}
		}
		return &RPCError{
			Code:    fmt.Sprintf("HTTP_%d", resp.StatusCode),
			Message: http.StatusText(resp.StatusCode),
			Status:  resp.StatusCode,
		}
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return &protocolError{msg: method + " returned invalid JSON: " + err.Error()}
		}
	}
	return nil
}

func mapClientError(ctx context.Context, method string, err error) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%w: %s", ErrTimeout, method)
	}
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return context.Canceled
	}
	return &transportError{err: err}
}
