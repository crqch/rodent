// Package policy defines the data-plane contract between the rodent daemon
// and agent harnesses. It intentionally contains no admin operations: a
// harness can authorize and complete tool flows, but cannot edit topology,
// firewall rules, or link state.
package policy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/crqch/rodent/internal/engine"
)

// DefaultSocketPath is the default Unix socket used by rodentd.
const DefaultSocketPath = ".rodent/rodentd.sock"

// MaxRequestBodyBytes is the maximum JSON request body accepted by rodentd.
// Harness max_payload_bytes is bounded below this limit.
const MaxRequestBodyBytes = 8 << 20

// AuthorizeRequest asks the network to route one request from an agent to a
// service. The harness never passes raw tool credentials or side effects here.
type AuthorizeRequest struct {
	Agent      string `json:"agent"`
	Target     string `json:"target"`
	Payload    string `json:"payload"`
	Protocol   string `json:"protocol,omitempty"`
	Port       int    `json:"port,omitempty"`
	TTL        int    `json:"ttl,omitempty"`
	MaxPayload int    `json:"max_payload,omitempty"`
}

// HealthResponse is returned by rodentd's GET /v1/health endpoint.
type HealthResponse struct {
	Status  string `json:"status"`
	Version string `json:"version"`
}

// AuthorizeResponse is the network's decision. When Allowed is false the
// Trace is already final and must not be completed.
type AuthorizeResponse struct {
	Allowed bool          `json:"allowed"`
	FlowID  string        `json:"flow_id"`
	Verdict string        `json:"verdict"`
	Code    string        `json:"code"`
	Trace   *engine.Trace `json:"trace,omitempty"`
}

// CompleteRequest reports the result of executing an authorized real tool.
// Synthetic completions are used by the emulator's built-in lab CLI; harnesses
// execute their adapter between Authorize and Complete and pass the real
// response size/preview here.
type CompleteRequest struct {
	FlowID    string `json:"flow_id"`
	Response  string `json:"response"`
	BytesResp int    `json:"bytes_resp"`
	Summary   string `json:"summary,omitempty"`
	Synthetic bool   `json:"synthetic,omitempty"`
}

// CompleteResponse carries the final trace for the completed flow.
type CompleteResponse struct {
	Trace *engine.Trace `json:"trace"`
}

// ErrorBody is the JSON error envelope returned by rodentd.
type ErrorBody struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// ErrorResponse is returned with non-2xx status codes.
type ErrorResponse struct {
	Error ErrorBody `json:"error"`
}

// APIError is returned by Client implementations for non-2xx responses.
type APIError struct {
	StatusCode int
	Type       string
	Message    string
}

func (e *APIError) Error() string {
	if e.Type != "" {
		return fmt.Sprintf("policy API error (HTTP %d, %s): %s", e.StatusCode, e.Type, e.Message)
	}
	return fmt.Sprintf("policy API error (HTTP %d): %s", e.StatusCode, e.Message)
}

// Client is the data-plane interface used by agent harnesses.
type Client interface {
	Authorize(ctx context.Context, req AuthorizeRequest) (*AuthorizeResponse, error)
	Complete(ctx context.Context, req CompleteRequest) (*CompleteResponse, error)
	Close() error
}

// SocketClient is an HTTP-over-Unix-domain-socket client for rodentd.
type SocketClient struct {
	socketPath string
	http       *http.Client
	transport  *http.Transport
}

// NewSocketClient creates a client bound to a rodentd Unix socket.
func NewSocketClient(socketPath string) *SocketClient {
	if socketPath == "" {
		socketPath = DefaultSocketPath
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: 5 * time.Second}
			return d.DialContext(ctx, "unix", socketPath)
		},
		DisableCompression: true,
		MaxIdleConns:       4,
		IdleConnTimeout:    30 * time.Second,
	}
	return &SocketClient{
		socketPath: socketPath,
		transport:  transport,
		http:       &http.Client{Transport: transport},
	}
}

// SocketPath returns the Unix socket path this client dials.
func (c *SocketClient) SocketPath() string { return c.socketPath }

// Close releases idle connections.
func (c *SocketClient) Close() error {
	if c.transport != nil {
		c.transport.CloseIdleConnections()
	}
	return nil
}

func (c *SocketClient) doJSON(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("encode request: %w", err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://rodentd"+path, body)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("rodentd at %s: %w", c.socketPath, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		apiErr := &APIError{StatusCode: resp.StatusCode}
		var env ErrorResponse
		if json.Unmarshal(raw, &env) == nil && (env.Error.Type != "" || env.Error.Message != "") {
			apiErr.Type, apiErr.Message = env.Error.Type, env.Error.Message
		} else {
			apiErr.Message = strings.TrimSpace(string(raw))
			if len(apiErr.Message) > 300 {
				apiErr.Message = apiErr.Message[:300] + "…"
			}
		}
		return apiErr
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}

// Health checks that rodentd is listening and returns its version.
func (c *SocketClient) Health(ctx context.Context) (*HealthResponse, error) {
	var out HealthResponse
	if err := c.doJSON(ctx, http.MethodGet, "/v1/health", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Authorize sends one policy request to rodentd.
func (c *SocketClient) Authorize(ctx context.Context, req AuthorizeRequest) (*AuthorizeResponse, error) {
	var out AuthorizeResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/authorize", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Complete finalizes a previously authorized flow.
func (c *SocketClient) Complete(ctx context.Context, req CompleteRequest) (*CompleteResponse, error) {
	var out CompleteResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/complete", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// IsAPIError reports whether err is a structured policy API error.
func IsAPIError(err error) bool {
	var ae *APIError
	return errors.As(err, &ae)
}

var _ Client = (*SocketClient)(nil)
