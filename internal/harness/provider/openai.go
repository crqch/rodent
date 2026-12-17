// Package provider implements a stdlib-only client for OpenAI-compatible
// Chat Completions endpoints used by the rodent agent harness. It defaults to
// OpenCode Go.
package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// DefaultBaseURL is the OpenCode Go OpenAI-compatible API base URL.
	DefaultBaseURL = "https://opencode.ai/inference/go/openai/v1"
	// DefaultModel is the model the harness uses unless overridden.
	DefaultModel = "deepseek-v4.1-flash"
	// DefaultUserAgent is sent when no User-Agent is configured.
	DefaultUserAgent = "rodent-harness/0.1"

	defaultMaxRetries     = 2
	defaultRetryBaseDelay = 200 * time.Millisecond
	defaultHTTPTimeout    = 120 * time.Second
	maxResponseBodyBytes  = 8 << 20
	maxRetryAfter         = 30 * time.Second
	maxRawErrorLength     = 512
)

var defaultHTTPClient = &http.Client{Timeout: defaultHTTPTimeout}

// ToolCall is a tool invocation requested by the model.
type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"` // raw JSON string as emitted by the model
}

// Message is a single chat message. Role is one of system, user, assistant,
// or tool.
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Name       string     `json:"name,omitempty"`
}

// ToolSpec describes a function tool exposed to the model.
type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

// ChatRequest is a single Chat Completions request.
type ChatRequest struct {
	Model       string
	Messages    []Message
	Tools       []ToolSpec
	MaxTokens   int
	Temperature *float64
	SessionID   string // sent as x-opencode-session
	UserAgent   string // defaults to "rodent-harness/0.1"
}

// Usage reports token usage and optional OpenCode Go billing details.
type Usage struct {
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	TotalTokens      int     `json:"total_tokens"`
	Cost             float64 `json:"cost,omitempty"`      // USD charged to balance, if reported
	Allowance        float64 `json:"allowance,omitempty"` // OpenCode Go allowance counted, if reported
	HasAllowance     bool    `json:"has_allowance,omitempty"`
}

// ChatResponse is the normalized result of a Chat Completions call.
type ChatResponse struct {
	Message      Message `json:"message"`
	FinishReason string  `json:"finish_reason"`
	Usage        Usage   `json:"usage"`
}

// Client is the interface implemented by chat completion providers.
type Client interface {
	Chat(ctx context.Context, req ChatRequest) (*ChatResponse, error)
}

// APIError is returned when the upstream API responds with a non-2xx status.
type APIError struct {
	StatusCode int
	Type       string
	Message    string
}

// Error implements the error interface.
func (e *APIError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "provider: API error (status %d", e.StatusCode)
	if e.Type != "" {
		fmt.Fprintf(&b, ", type %s", e.Type)
	}
	b.WriteByte(')')
	if e.Message != "" {
		b.WriteString(": ")
		b.WriteString(e.Message)
	}
	return b.String()
}

// OpenAIClient calls an OpenAI-compatible Chat Completions endpoint.
type OpenAIClient struct {
	BaseURL        string
	APIKey         string
	HTTPClient     *http.Client
	MaxRetries     int           // retries after the first attempt; default 2 (3 attempts total)
	RetryBaseDelay time.Duration // default 200ms; tests may set small values
	UserAgent      string        // default "rodent-harness/0.1"

	// initialized records that NewOpenAIClient applied defaults. It lets an
	// explicitly configured zero MaxRetries/RetryBaseDelay take effect while
	// keeping the zero value of a struct literal on the documented defaults.
	initialized bool
}

// NewOpenAIClient constructs an OpenAIClient with sensible defaults. A nil
// httpClient gets a client with a 120 second timeout; a provided client is
// used as-is.
func NewOpenAIClient(baseURL, apiKey string, httpClient *http.Client) *OpenAIClient {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = DefaultBaseURL
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultHTTPTimeout}
	}
	return &OpenAIClient{
		BaseURL:        baseURL,
		APIKey:         apiKey,
		HTTPClient:     httpClient,
		MaxRetries:     defaultMaxRetries,
		RetryBaseDelay: defaultRetryBaseDelay,
		UserAgent:      DefaultUserAgent,
		initialized:    true,
	}
}

// Chat sends a chat completion request, retrying transient failures.
func (c *OpenAIClient) Chat(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	if c == nil {
		return nil, errors.New("provider: nil client")
	}
	if err := c.validate(req); err != nil {
		return nil, err
	}

	body, err := json.Marshal(buildRequest(req))
	if err != nil {
		return nil, fmt.Errorf("provider: encode request: %w", err)
	}

	endpoint := c.endpoint()
	retries := c.retryCount()
	baseDelay := c.retryBaseDelay()

	var lastErr error
	for attempt := 0; attempt <= retries; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		outcome := c.doAttempt(ctx, endpoint, body, req)
		if outcome.err == nil {
			return outcome.response, nil
		}
		lastErr = outcome.err

		if !outcome.retryable || attempt == retries {
			return nil, outcome.err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		delay := retryDelay(outcome, attempt, baseDelay)
		if err := sleepContext(ctx, delay); err != nil {
			return nil, err
		}
	}
	return nil, lastErr
}

func (c *OpenAIClient) validate(req ChatRequest) error {
	if strings.TrimSpace(c.APIKey) == "" {
		return errors.New("provider: API key is required")
	}
	if strings.TrimSpace(req.Model) == "" {
		return errors.New("provider: model is required")
	}
	if len(req.Messages) == 0 {
		return errors.New("provider: at least one message is required")
	}
	return nil
}

func (c *OpenAIClient) endpoint() string {
	base := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	if base == "" {
		base = DefaultBaseURL
	}
	if strings.HasSuffix(base, "/chat/completions") {
		return base
	}
	return base + "/chat/completions"
}

func (c *OpenAIClient) retryCount() int {
	if c.MaxRetries < 0 {
		return 0
	}
	if c.MaxRetries == 0 && !c.initialized {
		return defaultMaxRetries
	}
	return c.MaxRetries
}

func (c *OpenAIClient) retryBaseDelay() time.Duration {
	if c.RetryBaseDelay < 0 {
		return 0
	}
	if c.RetryBaseDelay == 0 && !c.initialized {
		return defaultRetryBaseDelay
	}
	return c.RetryBaseDelay
}

func (c *OpenAIClient) resolveUserAgent(req ChatRequest) string {
	if req.UserAgent != "" {
		return req.UserAgent
	}
	if c.UserAgent != "" {
		return c.UserAgent
	}
	return DefaultUserAgent
}

type attemptOutcome struct {
	response      *ChatResponse
	err           error
	retryable     bool
	retryAfter    time.Duration
	hasRetryAfter bool
}

func (c *OpenAIClient) doAttempt(ctx context.Context, endpoint string, body []byte, req ChatRequest) attemptOutcome {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return attemptOutcome{err: fmt.Errorf("provider: build request: %w", err)}
	}
	httpReq.Header.Set("Authorization", "Bearer "+c.APIKey)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("User-Agent", c.resolveUserAgent(req))
	if req.SessionID != "" {
		httpReq.Header.Set("x-opencode-session", req.SessionID)
	}

	client := c.HTTPClient
	if client == nil {
		client = defaultHTTPClient
	}

	httpResp, err := client.Do(httpReq)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return attemptOutcome{err: cerr}
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return attemptOutcome{err: err}
		}
		return attemptOutcome{
			err:       fmt.Errorf("provider: request failed: %w", err),
			retryable: true,
		}
	}
	defer httpResp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(httpResp.Body, maxResponseBodyBytes+1))
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return attemptOutcome{err: cerr}
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return attemptOutcome{err: err}
		}
		return attemptOutcome{
			err:       fmt.Errorf("provider: read response: %w", err),
			retryable: true,
		}
	}
	if len(data) > maxResponseBodyBytes {
		return attemptOutcome{
			err: fmt.Errorf("provider: response body exceeds %d byte limit", maxResponseBodyBytes),
		}
	}

	if httpResp.StatusCode < 200 || httpResp.StatusCode >= 300 {
		apiErr := parseAPIError(httpResp.StatusCode, data)
		out := attemptOutcome{
			err:       apiErr,
			retryable: isRetryableStatus(httpResp.StatusCode),
		}
		out.retryAfter, out.hasRetryAfter = parseRetryAfter(httpResp.Header)
		return out
	}

	chatResp, err := parseChatResponse(data)
	if err != nil {
		return attemptOutcome{err: err}
	}
	return attemptOutcome{response: chatResp}
}

func isRetryableStatus(status int) bool {
	switch status {
	case http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func parseRetryAfter(header http.Header) (time.Duration, bool) {
	value := strings.TrimSpace(header.Get("Retry-After"))
	if value == "" {
		return 0, false
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		if seconds < 0 {
			return 0, false
		}
		if seconds > int64(maxRetryAfter/time.Second) {
			return maxRetryAfter, true
		}
		return time.Duration(seconds) * time.Second, true
	}
	if when, err := http.ParseTime(value); err == nil {
		delay := time.Until(when)
		if delay < 0 {
			delay = 0
		}
		if delay > maxRetryAfter {
			delay = maxRetryAfter
		}
		return delay, true
	}
	return 0, false
}

func retryDelay(outcome attemptOutcome, attempt int, base time.Duration) time.Duration {
	if outcome.hasRetryAfter {
		return outcome.retryAfter
	}
	delay := base * time.Duration(attempt+1)
	if delay > maxRetryAfter {
		delay = maxRetryAfter
	}
	return delay
}

func sleepContext(ctx context.Context, delay time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Wire request types matching the OpenAI Chat Completions schema.

type wireChatRequest struct {
	Model       string        `json:"model"`
	Messages    []wireMessage `json:"messages"`
	Tools       []wireTool    `json:"tools,omitempty"`
	MaxTokens   int           `json:"max_tokens,omitempty"`
	Temperature *float64      `json:"temperature,omitempty"`
}

type wireMessage struct {
	Role       string         `json:"role"`
	Content    *string        `json:"content,omitempty"`
	ToolCalls  []wireToolCall `json:"tool_calls,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
	Name       string         `json:"name,omitempty"`
}

type wireToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function wireFunction `json:"function"`
}

type wireFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type wireTool struct {
	Type     string       `json:"type"`
	Function wireToolSpec `json:"function"`
}

type wireToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

func buildRequest(req ChatRequest) wireChatRequest {
	wireReq := wireChatRequest{
		Model:       req.Model,
		Messages:    make([]wireMessage, 0, len(req.Messages)),
		MaxTokens:   req.MaxTokens,
		Temperature: req.Temperature,
	}
	if len(req.Tools) > 0 {
		wireReq.Tools = make([]wireTool, len(req.Tools))
		for i, tool := range req.Tools {
			wireReq.Tools[i] = wireTool{
				Type: "function",
				Function: wireToolSpec{
					Name:        tool.Name,
					Description: tool.Description,
					Parameters:  tool.Parameters,
				},
			}
		}
	}
	for _, msg := range req.Messages {
		wm := wireMessage{
			Role:       msg.Role,
			ToolCallID: msg.ToolCallID,
			Name:       msg.Name,
		}
		// Assistant messages carrying tool calls may have no text; omit
		// content in that case. All other messages keep their content field.
		if !(msg.Role == "assistant" && len(msg.ToolCalls) > 0 && msg.Content == "") {
			content := msg.Content
			wm.Content = &content
		}
		if len(msg.ToolCalls) > 0 {
			wm.ToolCalls = make([]wireToolCall, len(msg.ToolCalls))
			for i, call := range msg.ToolCalls {
				wm.ToolCalls[i] = wireToolCall{
					ID:   call.ID,
					Type: "function",
					Function: wireFunction{
						Name:      call.Name,
						Arguments: call.Arguments,
					},
				}
			}
		}
		wireReq.Messages = append(wireReq.Messages, wm)
	}
	return wireReq
}

// Response types.

type rawChatResponse struct {
	Choices []rawChoice `json:"choices"`
	Usage   *rawUsage   `json:"usage"`
}

type rawChoice struct {
	Message      rawResponseMessage `json:"message"`
	FinishReason string             `json:"finish_reason"`
}

type rawResponseMessage struct {
	Role      string          `json:"role"`
	Content   json.RawMessage `json:"content"`
	ToolCalls []rawToolCall   `json:"tool_calls"`
	Name      string          `json:"name"`
}

type rawToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

type rawUsage struct {
	PromptTokens     int      `json:"prompt_tokens"`
	CompletionTokens int      `json:"completion_tokens"`
	TotalTokens      int      `json:"total_tokens"`
	Cost             *float64 `json:"cost"`
	OpenCode         *struct {
		Allowance *float64 `json:"allowance"`
	} `json:"opencode"`
}

func parseChatResponse(data []byte) (*ChatResponse, error) {
	var raw rawChatResponse
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("provider: decode response: %w", err)
	}
	if len(raw.Choices) == 0 {
		return nil, errors.New("provider: response contained no choices")
	}

	choice := raw.Choices[0]
	content, err := parseContent(choice.Message.Content)
	if err != nil {
		return nil, fmt.Errorf("provider: decode response content: %w", err)
	}
	message := Message{
		Role:    choice.Message.Role,
		Content: content,
		Name:    choice.Message.Name,
	}
	if message.Role == "" {
		message.Role = "assistant"
	}
	if len(choice.Message.ToolCalls) > 0 {
		message.ToolCalls = make([]ToolCall, 0, len(choice.Message.ToolCalls))
		for i, call := range choice.Message.ToolCalls {
			args, err := parseToolArguments(call.Function.Arguments)
			if err != nil {
				return nil, fmt.Errorf("provider: decode tool call %d arguments: %w", i, err)
			}
			message.ToolCalls = append(message.ToolCalls, ToolCall{
				ID:        call.ID,
				Name:      call.Function.Name,
				Arguments: args,
			})
		}
	}

	resp := &ChatResponse{
		Message:      message,
		FinishReason: choice.FinishReason,
	}
	if raw.Usage != nil {
		usage := Usage{
			PromptTokens:     raw.Usage.PromptTokens,
			CompletionTokens: raw.Usage.CompletionTokens,
			TotalTokens:      raw.Usage.TotalTokens,
		}
		if usage.TotalTokens == 0 {
			usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
		}
		if raw.Usage.Cost != nil {
			usage.Cost = *raw.Usage.Cost
		}
		if raw.Usage.OpenCode != nil && raw.Usage.OpenCode.Allowance != nil {
			usage.Allowance = *raw.Usage.OpenCode.Allowance
			usage.HasAllowance = true
		}
		resp.Usage = usage
	}
	return resp, nil
}

// parseContent normalizes OpenAI message content, which may be null, a plain
// string, or an array of content parts.
func parseContent(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", nil
	}
	switch trimmed[0] {
	case '"':
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return "", fmt.Errorf("decode string content: %w", err)
		}
		return text, nil
	case '[':
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if err := json.Unmarshal(trimmed, &parts); err != nil {
			return "", fmt.Errorf("decode content parts: %w", err)
		}
		var b strings.Builder
		for _, part := range parts {
			if part.Type == "text" || part.Type == "" {
				b.WriteString(part.Text)
			}
		}
		return b.String(), nil
	default:
		return "", fmt.Errorf("unexpected content type: %.32s", trimmed)
	}
}

// parseToolArguments preserves string arguments verbatim and compacts
// non-string JSON values (such as objects) into a JSON string.
func parseToolArguments(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", nil
	}
	if trimmed[0] == '"' {
		var args string
		if err := json.Unmarshal(trimmed, &args); err != nil {
			return "", fmt.Errorf("decode string arguments: %w", err)
		}
		return args, nil
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, trimmed); err != nil {
		return "", fmt.Errorf("compact arguments: %w", err)
	}
	return compact.String(), nil
}

type errorEnvelope struct {
	Error *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
		Code    any    `json:"code"`
	} `json:"error"`
}

func parseAPIError(statusCode int, body []byte) *APIError {
	apiErr := &APIError{StatusCode: statusCode}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 {
		var env errorEnvelope
		if err := json.Unmarshal(trimmed, &env); err == nil && env.Error != nil {
			apiErr.Type = env.Error.Type
			apiErr.Message = env.Error.Message
			if apiErr.Type == "" {
				if code, ok := env.Error.Code.(string); ok {
					apiErr.Type = code
				}
			}
		}
	}
	if apiErr.Type == "" && apiErr.Message == "" {
		if len(trimmed) == 0 {
			apiErr.Message = http.StatusText(statusCode)
		} else {
			apiErr.Message = truncateRawError(trimmed)
		}
	} else if apiErr.Message == "" {
		apiErr.Message = http.StatusText(statusCode)
	}
	return apiErr
}

func truncateRawError(body []byte) string {
	text := strings.TrimSpace(string(body))
	if len(text) <= maxRawErrorLength {
		return text
	}
	cut := maxRawErrorLength
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "..."
}
