package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testChatRequest() ChatRequest {
	return ChatRequest{
		Model:    "test-model",
		Messages: []Message{{Role: "user", Content: "hi"}},
	}
}

func TestEndpointResolution(t *testing.T) {
	tests := []struct {
		name string
		base string
		want string
	}{
		{"empty uses default", "", DefaultBaseURL + "/chat/completions"},
		{"default base", DefaultBaseURL, DefaultBaseURL + "/chat/completions"},
		{"trailing slash", "https://example.com/v1/", "https://example.com/v1/chat/completions"},
		{"already complete", "https://example.com/v1/chat/completions", "https://example.com/v1/chat/completions"},
		{"complete with trailing slash", "https://example.com/v1/chat/completions/", "https://example.com/v1/chat/completions"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &OpenAIClient{BaseURL: tt.base}
			if got := client.endpoint(); got != tt.want {
				t.Errorf("endpoint() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestNewOpenAIClientDefaults(t *testing.T) {
	custom := &http.Client{Timeout: 3 * time.Second}
	client := NewOpenAIClient("", "test-key", custom)
	if client.BaseURL != DefaultBaseURL {
		t.Errorf("BaseURL = %q, want %q", client.BaseURL, DefaultBaseURL)
	}
	if client.HTTPClient != custom {
		t.Errorf("HTTPClient was overridden")
	}
	if client.MaxRetries != 2 {
		t.Errorf("MaxRetries = %d, want 2", client.MaxRetries)
	}
	if client.RetryBaseDelay != 200*time.Millisecond {
		t.Errorf("RetryBaseDelay = %v, want 200ms", client.RetryBaseDelay)
	}
	if client.UserAgent != DefaultUserAgent {
		t.Errorf("UserAgent = %q, want %q", client.UserAgent, DefaultUserAgent)
	}

	defaulted := NewOpenAIClient("https://example.com/v1", "key", nil)
	if defaulted.HTTPClient == nil {
		t.Fatal("HTTPClient is nil, want default client")
	}
	if defaulted.HTTPClient.Timeout <= 0 {
		t.Errorf("default HTTPClient timeout = %v, want > 0", defaulted.HTTPClient.Timeout)
	}
	if defaulted.BaseURL != "https://example.com/v1" {
		t.Errorf("BaseURL = %q, want configured URL", defaulted.BaseURL)
	}
}

func TestChatBasicRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %q, want POST", r.Method)
		}
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path = %q, want /v1/chat/completions", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
			t.Errorf("Authorization = %q", got)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type = %q", got)
		}
		if got := r.Header.Get("Accept"); got != "application/json" {
			t.Errorf("Accept = %q", got)
		}
		if got := r.Header.Get("User-Agent"); got != "custom-agent/2.0" {
			t.Errorf("User-Agent = %q", got)
		}
		if got := r.Header.Get("x-opencode-session"); got != "sess-123" {
			t.Errorf("x-opencode-session = %q", got)
		}

		var payload struct {
			Model    string `json:"model"`
			Messages []struct {
				Role      string          `json:"role"`
				Content   json.RawMessage `json:"content"`
				ToolCalls []struct {
					ID       string `json:"id"`
					Type     string `json:"type"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
				ToolCallID string `json:"tool_call_id"`
				Name       string `json:"name"`
			} `json:"messages"`
			Tools []struct {
				Type     string `json:"type"`
				Function struct {
					Name        string          `json:"name"`
					Description string          `json:"description"`
					Parameters  json.RawMessage `json:"parameters"`
				} `json:"function"`
			} `json:"tools"`
			MaxTokens   int      `json:"max_tokens"`
			Temperature *float64 `json:"temperature"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode request body: %v", err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}

		if payload.Model != "test-model" {
			t.Errorf("model = %q", payload.Model)
		}
		if len(payload.Messages) != 4 {
			t.Fatalf("messages len = %d, want 4", len(payload.Messages))
		}
		if payload.Messages[0].Role != "system" {
			t.Errorf("messages[0].role = %q", payload.Messages[0].Role)
		}
		var systemContent string
		if err := json.Unmarshal(payload.Messages[0].Content, &systemContent); err != nil || systemContent != "You are helpful." {
			t.Errorf("system content = %s, err = %v", payload.Messages[0].Content, err)
		}
		if payload.Messages[1].Role != "user" {
			t.Errorf("messages[1].role = %q", payload.Messages[1].Role)
		}
		var userContent string
		if err := json.Unmarshal(payload.Messages[1].Content, &userContent); err != nil || userContent != "What is 2+2?" {
			t.Errorf("user content = %s, err = %v", payload.Messages[1].Content, err)
		}
		assistant := payload.Messages[2]
		if assistant.Role != "assistant" {
			t.Errorf("messages[2].role = %q", assistant.Role)
		}
		if len(assistant.Content) > 0 && string(assistant.Content) != "null" {
			t.Errorf("assistant content = %s, want omitted or null", assistant.Content)
		}
		if len(assistant.ToolCalls) != 1 {
			t.Fatalf("assistant tool_calls len = %d, want 1", len(assistant.ToolCalls))
		}
		call := assistant.ToolCalls[0]
		if call.ID != "call_1" || call.Type != "function" || call.Function.Name != "calc" || call.Function.Arguments != `{"expr":"2+2"}` {
			t.Errorf("assistant tool call = %+v", call)
		}
		toolMsg := payload.Messages[3]
		if toolMsg.Role != "tool" || toolMsg.ToolCallID != "call_1" || toolMsg.Name != "calc" {
			t.Errorf("tool message = %+v", toolMsg)
		}
		var toolContent string
		if err := json.Unmarshal(toolMsg.Content, &toolContent); err != nil || toolContent != "4" {
			t.Errorf("tool content = %s, err = %v", toolMsg.Content, err)
		}

		if len(payload.Tools) != 1 {
			t.Fatalf("tools len = %d, want 1", len(payload.Tools))
		}
		tool := payload.Tools[0]
		if tool.Type != "function" || tool.Function.Name != "calc" || tool.Function.Description != "Evaluate arithmetic" {
			t.Errorf("tool = %+v", tool)
		}
		var gotParams, wantParams any
		if err := json.Unmarshal(tool.Function.Parameters, &gotParams); err != nil {
			t.Errorf("decode tool parameters: %v", err)
		}
		if err := json.Unmarshal([]byte(`{"type":"object","properties":{"expr":{"type":"string"}},"required":["expr"]}`), &wantParams); err != nil {
			t.Fatalf("decode want parameters: %v", err)
		}
		if !reflect.DeepEqual(gotParams, wantParams) {
			t.Errorf("tool parameters = %s, want %v", tool.Function.Parameters, wantParams)
		}
		if payload.MaxTokens != 128 {
			t.Errorf("max_tokens = %d, want 128", payload.MaxTokens)
		}
		if payload.Temperature == nil || *payload.Temperature != 0.25 {
			t.Errorf("temperature = %v, want 0.25", payload.Temperature)
		}

		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{
			"choices":[{"message":{"role":"assistant","content":"The answer is 4."},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":20,"completion_tokens":6,"total_tokens":26}
		}`)
	}))
	defer srv.Close()

	temp := 0.25
	client := NewOpenAIClient(srv.URL+"/v1/", "test-key", srv.Client())
	resp, err := client.Chat(context.Background(), ChatRequest{
		Model: "test-model",
		Messages: []Message{
			{Role: "system", Content: "You are helpful."},
			{Role: "user", Content: "What is 2+2?"},
			{Role: "assistant", ToolCalls: []ToolCall{{ID: "call_1", Name: "calc", Arguments: `{"expr":"2+2"}`}}},
			{Role: "tool", ToolCallID: "call_1", Name: "calc", Content: "4"},
		},
		Tools: []ToolSpec{{
			Name:        "calc",
			Description: "Evaluate arithmetic",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"expr":{"type":"string"}},"required":["expr"]}`),
		}},
		MaxTokens:   128,
		Temperature: &temp,
		SessionID:   "sess-123",
		UserAgent:   "custom-agent/2.0",
	})
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	if resp.Message.Role != "assistant" || resp.Message.Content != "The answer is 4." {
		t.Errorf("message = %+v", resp.Message)
	}
	if len(resp.Message.ToolCalls) != 0 {
		t.Errorf("unexpected tool calls: %+v", resp.Message.ToolCalls)
	}
	if resp.FinishReason != "stop" {
		t.Errorf("finish_reason = %q", resp.FinishReason)
	}
	if resp.Usage != (Usage{PromptTokens: 20, CompletionTokens: 6, TotalTokens: 26}) {
		t.Errorf("usage = %+v", resp.Usage)
	}
}

func TestUserAgentFallbackAndOmittedFields(t *testing.T) {
	tests := []struct {
		name     string
		clientUA string
		reqUA    string
		wantUA   string
	}{
		{"request overrides client", "client-agent/1.0", "request-agent/2.0", "request-agent/2.0"},
		{"client default used", "client-agent/1.0", "", "client-agent/1.0"},
		{"package fallback default", "", "", DefaultUserAgent},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.Header.Get("User-Agent"); got != tt.wantUA {
					t.Errorf("User-Agent = %q, want %q", got, tt.wantUA)
				}
				if got := r.Header.Get("x-opencode-session"); got != "" {
					t.Errorf("x-opencode-session = %q, want absent", got)
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("read body: %v", err)
				}
				var payload map[string]any
				if err := json.Unmarshal(body, &payload); err != nil {
					t.Errorf("decode body: %v", err)
				}
				for _, key := range []string{"tools", "max_tokens", "temperature"} {
					if _, ok := payload[key]; ok {
						t.Errorf("request unexpectedly includes %q", key)
					}
				}
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
			}))
			defer srv.Close()

			client := NewOpenAIClient(srv.URL, "test-key", srv.Client())
			client.UserAgent = tt.clientUA
			req := testChatRequest()
			req.UserAgent = tt.reqUA
			resp, err := client.Chat(context.Background(), req)
			if err != nil {
				t.Fatalf("Chat() error = %v", err)
			}
			if resp.Message.Content != "ok" {
				t.Errorf("content = %q, want ok", resp.Message.Content)
			}
		})
	}
}

func TestToolCallResponseParsing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{
			"choices":[{
				"message":{
					"role":"assistant",
					"content":[{"type":"text","text":"Calling "},{"type":"text","text":"tools."}],
					"tool_calls":[
						{"id":"call_a","type":"function","function":{"name":"calc","arguments":"{\"expr\":\"1+1\"}"}},
						{"id":"call_b","type":"function","function":{"name":"lookup","arguments":{"b": 2, "a": 1}}},
						{"id":"call_c","type":"function","function":{"name":"noop","arguments":""}}
					]
				},
				"finish_reason":"tool_calls"
			}],
			"usage":{
				"prompt_tokens":11,
				"completion_tokens":7,
				"total_tokens":0,
				"cost":0.00125,
				"opencode":{"allowance":0.5}
			}
		}`)
	}))
	defer srv.Close()

	client := NewOpenAIClient(srv.URL+"/v1", "test-key", srv.Client())
	resp, err := client.Chat(context.Background(), testChatRequest())
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	if resp.Message.Role != "assistant" {
		t.Errorf("role = %q, want assistant", resp.Message.Role)
	}
	if resp.Message.Content != "Calling tools." {
		t.Errorf("content = %q, want %q", resp.Message.Content, "Calling tools.")
	}
	if resp.FinishReason != "tool_calls" {
		t.Errorf("finish_reason = %q", resp.FinishReason)
	}
	wantCalls := []ToolCall{
		{ID: "call_a", Name: "calc", Arguments: `{"expr":"1+1"}`},
		{ID: "call_b", Name: "lookup", Arguments: `{"b":2,"a":1}`},
		{ID: "call_c", Name: "noop", Arguments: ""},
	}
	if !reflect.DeepEqual(resp.Message.ToolCalls, wantCalls) {
		t.Errorf("tool calls = %#v, want %#v", resp.Message.ToolCalls, wantCalls)
	}
	wantUsage := Usage{
		PromptTokens:     11,
		CompletionTokens: 7,
		TotalTokens:      18,
		Cost:             0.00125,
		Allowance:        0.5,
		HasAllowance:     true,
	}
	if resp.Usage != wantUsage {
		t.Errorf("usage = %+v, want %+v", resp.Usage, wantUsage)
	}
}

func TestContentAndUsageVariants(t *testing.T) {
	tests := []struct {
		name             string
		response         string
		wantRole         string
		wantContent      string
		wantFinishReason string
		wantUsage        Usage
	}{
		{
			name:             "null content and token total fallback",
			response:         `{"choices":[{"message":{"role":"assistant","content":null},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2}}`,
			wantRole:         "assistant",
			wantContent:      "",
			wantFinishReason: "stop",
			wantUsage:        Usage{PromptTokens: 1, CompletionTokens: 2, TotalTokens: 3},
		},
		{
			name:             "string content and default role",
			response:         `{"choices":[{"message":{"content":"hello"},"finish_reason":"length"}]}`,
			wantRole:         "assistant",
			wantContent:      "hello",
			wantFinishReason: "length",
		},
		{
			name:             "zero allowance still flagged",
			response:         `{"choices":[{"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":0,"completion_tokens":0,"opencode":{"allowance":0}}}`,
			wantRole:         "assistant",
			wantContent:      "hi",
			wantFinishReason: "stop",
			wantUsage:        Usage{Allowance: 0, HasAllowance: true},
		},
		{
			name:             "content parts with ignored non-text part",
			response:         `{"choices":[{"message":{"role":"assistant","content":[{"type":"text","text":"a"},{"type":"image_url","text":"ignored"},{"type":"text","text":"b"}]},"finish_reason":"stop"}]}`,
			wantRole:         "assistant",
			wantContent:      "ab",
			wantFinishReason: "stop",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, tt.response)
			}))
			defer srv.Close()

			client := NewOpenAIClient(srv.URL, "test-key", srv.Client())
			resp, err := client.Chat(context.Background(), testChatRequest())
			if err != nil {
				t.Fatalf("Chat() error = %v", err)
			}
			if resp.Message.Role != tt.wantRole {
				t.Errorf("role = %q, want %q", resp.Message.Role, tt.wantRole)
			}
			if resp.Message.Content != tt.wantContent {
				t.Errorf("content = %q, want %q", resp.Message.Content, tt.wantContent)
			}
			if resp.FinishReason != tt.wantFinishReason {
				t.Errorf("finish_reason = %q, want %q", resp.FinishReason, tt.wantFinishReason)
			}
			if resp.Usage != tt.wantUsage {
				t.Errorf("usage = %+v, want %+v", resp.Usage, tt.wantUsage)
			}
		})
	}
}

func TestRetryAfter429ThenSuccess(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `{"error":{"type":"rate_limit_error","message":"slow down"}}`)
			return
		}
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"recovered"},"finish_reason":"stop"}]}`)
	}))
	defer srv.Close()

	client := NewOpenAIClient(srv.URL, "test-key", srv.Client())
	client.RetryBaseDelay = time.Millisecond
	resp, err := client.Chat(context.Background(), testChatRequest())
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	if calls.Load() != 2 {
		t.Errorf("server calls = %d, want 2", calls.Load())
	}
	if resp.Message.Content != "recovered" {
		t.Errorf("content = %q, want recovered", resp.Message.Content)
	}
}

func TestRetry500ThenSuccess(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			io.WriteString(w, `{"error":{"type":"server_error","message":"temporary"}}`)
			return
		}
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"recovered"},"finish_reason":"stop"}]}`)
	}))
	defer srv.Close()

	client := NewOpenAIClient(srv.URL, "test-key", srv.Client())
	client.RetryBaseDelay = time.Millisecond
	resp, err := client.Chat(context.Background(), testChatRequest())
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	if calls.Load() != 2 {
		t.Errorf("server calls = %d, want 2", calls.Load())
	}
	if resp.Message.Content != "recovered" {
		t.Errorf("content = %q, want recovered", resp.Message.Content)
	}
}

func TestRetriesExhausted(t *testing.T) {
	tests := []struct {
		name      string
		newClient func(url string, httpClient *http.Client) *OpenAIClient
		wantCalls int32
	}{
		{
			name: "configured retries exhausted",
			newClient: func(url string, hc *http.Client) *OpenAIClient {
				c := NewOpenAIClient(url, "test-key", hc)
				c.MaxRetries = 2
				c.RetryBaseDelay = time.Millisecond
				return c
			},
			wantCalls: 3,
		},
		{
			name: "explicit zero disables retries",
			newClient: func(url string, hc *http.Client) *OpenAIClient {
				c := NewOpenAIClient(url, "test-key", hc)
				c.MaxRetries = 0
				c.RetryBaseDelay = time.Millisecond
				return c
			},
			wantCalls: 1,
		},
		{
			name: "struct literal zero uses default retries",
			newClient: func(url string, hc *http.Client) *OpenAIClient {
				return &OpenAIClient{
					BaseURL:        url,
					APIKey:         "test-key",
					HTTPClient:     hc,
					RetryBaseDelay: time.Millisecond,
				}
			},
			wantCalls: 3,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusInternalServerError)
				io.WriteString(w, `{"error":{"type":"server_error","message":"boom"}}`)
			}))
			defer srv.Close()

			client := tt.newClient(srv.URL, srv.Client())
			_, err := client.Chat(context.Background(), testChatRequest())
			if err == nil {
				t.Fatal("Chat() error = nil, want error")
			}
			if calls.Load() != tt.wantCalls {
				t.Errorf("server calls = %d, want %d", calls.Load(), tt.wantCalls)
			}
			var apiErr *APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("error type = %T, want *APIError", err)
			}
			if apiErr.StatusCode != http.StatusInternalServerError {
				t.Errorf("StatusCode = %d, want 500", apiErr.StatusCode)
			}
			if apiErr.Type != "server_error" {
				t.Errorf("Type = %q, want server_error", apiErr.Type)
			}
			if apiErr.Message != "boom" {
				t.Errorf("Message = %q, want boom", apiErr.Message)
			}
			if msg := apiErr.Error(); !strings.Contains(msg, "500") || !strings.Contains(msg, "server_error") || !strings.Contains(msg, "boom") {
				t.Errorf("APIError.Error() = %q", msg)
			}
		})
	}
}

func TestStatus401NotRetried(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"error":{"type":"authentication_error","message":"invalid api key"}}`)
	}))
	defer srv.Close()

	client := NewOpenAIClient(srv.URL, "test-key", srv.Client())
	client.RetryBaseDelay = time.Millisecond
	_, err := client.Chat(context.Background(), testChatRequest())
	if err == nil {
		t.Fatal("Chat() error = nil, want error")
	}
	if calls.Load() != 1 {
		t.Errorf("server calls = %d, want 1", calls.Load())
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("error type = %T, want *APIError", err)
	}
	if apiErr.StatusCode != http.StatusUnauthorized || apiErr.Type != "authentication_error" || apiErr.Message != "invalid api key" {
		t.Errorf("APIError = %+v", apiErr)
	}
}

func TestRawErrorBodyFallback(t *testing.T) {
	tests := []struct {
		name     string
		body     string
		wantMsg  string
		truncate bool
	}{
		{
			name:    "plain text body",
			body:    "upstream is on fire",
			wantMsg: "upstream is on fire",
		},
		{
			name:     "long body truncated",
			body:     strings.Repeat("x", 2000),
			truncate: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(http.StatusBadRequest)
				io.WriteString(w, tt.body)
			}))
			defer srv.Close()

			client := NewOpenAIClient(srv.URL, "test-key", srv.Client())
			client.RetryBaseDelay = time.Millisecond
			_, err := client.Chat(context.Background(), testChatRequest())
			var apiErr *APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("error = %v (%T), want *APIError", err, err)
			}
			if calls.Load() != 1 {
				t.Errorf("server calls = %d, want 1", calls.Load())
			}
			if apiErr.StatusCode != http.StatusBadRequest {
				t.Errorf("StatusCode = %d, want 400", apiErr.StatusCode)
			}
			if apiErr.Type != "" {
				t.Errorf("Type = %q, want empty", apiErr.Type)
			}
			if tt.truncate {
				if !strings.HasSuffix(apiErr.Message, "...") {
					t.Errorf("Message = %q, want truncated with ...", apiErr.Message)
				}
				if len(apiErr.Message) > maxRawErrorLength+3 {
					t.Errorf("Message len = %d, want <= %d", len(apiErr.Message), maxRawErrorLength+3)
				}
				if !strings.HasPrefix(apiErr.Message, strings.Repeat("x", maxRawErrorLength)) {
					t.Errorf("Message prefix did not preserve raw body")
				}
			} else if apiErr.Message != tt.wantMsg {
				t.Errorf("Message = %q, want %q", apiErr.Message, tt.wantMsg)
			}
		})
	}
}

func TestMalformedAndEmptyResponses(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantSubstr string
	}{
		{"malformed json", `{"choices":`, "decode response"},
		{"empty choices", `{"choices":[]}`, "no choices"},
		{"unexpected content type", `{"choices":[{"message":{"role":"assistant","content":42},"finish_reason":"stop"}]}`, "decode response content"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, tt.body)
			}))
			defer srv.Close()

			client := NewOpenAIClient(srv.URL, "test-key", srv.Client())
			client.RetryBaseDelay = time.Millisecond
			_, err := client.Chat(context.Background(), testChatRequest())
			if err == nil {
				t.Fatal("Chat() error = nil, want error")
			}
			if !strings.Contains(err.Error(), tt.wantSubstr) {
				t.Errorf("error = %q, want substring %q", err.Error(), tt.wantSubstr)
			}
			if calls.Load() != 1 {
				t.Errorf("server calls = %d, want 1 (response errors must not be retried)", calls.Load())
			}
			var apiErr *APIError
			if errors.As(err, &apiErr) {
				t.Errorf("error = %T, want non-APIError response parse error", err)
			}
		})
	}
}

func TestValidationErrors(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "should not be called", http.StatusInternalServerError)
	}))
	defer srv.Close()

	baseClient := NewOpenAIClient(srv.URL, "test-key", srv.Client())
	tests := []struct {
		name       string
		client     *OpenAIClient
		req        ChatRequest
		wantSubstr string
	}{
		{"missing api key", NewOpenAIClient(srv.URL, "", srv.Client()), testChatRequest(), "API key"},
		{"whitespace api key", NewOpenAIClient(srv.URL, "   ", srv.Client()), testChatRequest(), "API key"},
		{"missing model", baseClient, ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}}, "model"},
		{"whitespace model", baseClient, ChatRequest{Model: "  ", Messages: []Message{{Role: "user", Content: "hi"}}}, "model"},
		{"missing messages", baseClient, ChatRequest{Model: "test-model"}, "message"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.client.Chat(context.Background(), tt.req)
			if err == nil {
				t.Fatal("Chat() error = nil, want validation error")
			}
			if !strings.Contains(err.Error(), tt.wantSubstr) {
				t.Errorf("error = %q, want substring %q", err.Error(), tt.wantSubstr)
			}
		})
	}
	if calls.Load() != 0 {
		t.Errorf("server calls = %d, want 0 for validation failures", calls.Load())
	}
}

func TestRetryHelpers(t *testing.T) {
	statuses := map[int]bool{
		http.StatusTooManyRequests:     true,
		http.StatusInternalServerError: true,
		http.StatusBadGateway:          true,
		http.StatusServiceUnavailable:  true,
		http.StatusGatewayTimeout:      true,
		http.StatusBadRequest:          false,
		http.StatusUnauthorized:        false,
		http.StatusForbidden:           false,
		http.StatusNotFound:            false,
		http.StatusRequestTimeout:      false,
		http.StatusNotImplemented:      false,
	}
	for status, want := range statuses {
		if got := isRetryableStatus(status); got != want {
			t.Errorf("isRetryableStatus(%d) = %v, want %v", status, got, want)
		}
	}

	retryAfterTests := []struct {
		value string
		want  time.Duration
		ok    bool
	}{
		{"", 0, false},
		{"0", 0, true},
		{"3", 3 * time.Second, true},
		{"120", 30 * time.Second, true},
		{"-1", 0, false},
		{"abc", 0, false},
		{"1.5", 0, false},
	}
	for _, tt := range retryAfterTests {
		header := http.Header{}
		if tt.value != "" {
			header.Set("Retry-After", tt.value)
		}
		got, ok := parseRetryAfter(header)
		if got != tt.want || ok != tt.ok {
			t.Errorf("parseRetryAfter(%q) = (%v, %v), want (%v, %v)", tt.value, got, ok, tt.want, tt.ok)
		}
	}
	// HTTP-date form (RFC 7231): a past date means retry immediately.
	header := http.Header{}
	header.Set("Retry-After", time.Now().Add(-5*time.Second).UTC().Format(http.TimeFormat))
	if got, ok := parseRetryAfter(header); !ok || got != 0 {
		t.Errorf("parseRetryAfter(past HTTP date) = (%v, %v), want (0, true)", got, ok)
	}
	header.Set("Retry-After", time.Now().Add(5*time.Second).UTC().Format(http.TimeFormat))
	if got, ok := parseRetryAfter(header); !ok || got < 3*time.Second || got > 6*time.Second {
		t.Errorf("parseRetryAfter(future HTTP date) = (%v, %v), want ~5s true", got, ok)
	}
}

func TestContextCancellationDuringRequest(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)

	client := NewOpenAIClient(srv.URL, "test-key", srv.Client())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-started
		cancel()
	}()

	_, err := client.Chat(ctx, testChatRequest())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Chat() error = %v, want context.Canceled", err)
	}
}

func TestContextCancellationDuringBackoff(t *testing.T) {
	var calls atomic.Int32
	first := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, `{"error":{"type":"unavailable","message":"try later"}}`)
		select {
		case first <- struct{}{}:
		default:
		}
	}))
	defer srv.Close()

	client := NewOpenAIClient(srv.URL, "test-key", srv.Client())
	client.MaxRetries = 2
	client.RetryBaseDelay = 10 * time.Second

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		_, err := client.Chat(ctx, testChatRequest())
		errCh <- err
	}()

	select {
	case <-first:
	case <-time.After(2 * time.Second):
		t.Fatal("server was not called")
	}
	cancel()

	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Chat() error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Chat did not return after context cancellation during backoff")
	}
	if calls.Load() != 1 {
		t.Errorf("server calls = %d, want 1", calls.Load())
	}
}

func TestSleepContextCancellation(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sleepContext(canceled, time.Second); !errors.Is(err, context.Canceled) {
		t.Errorf("sleepContext canceled = %v, want context.Canceled", err)
	}

	ctx, cancelTimeout := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancelTimeout()
	start := time.Now()
	err := sleepContext(ctx, 5*time.Second)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("sleepContext deadline = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("sleepContext took %v, want prompt return", elapsed)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestTransientNetworkErrorRetried(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer srv.Close()

	baseTransport := srv.Client().Transport
	if baseTransport == nil {
		baseTransport = http.DefaultTransport
	}
	var calls atomic.Int32
	httpClient := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			return nil, errors.New("connection reset by peer")
		}
		return baseTransport.RoundTrip(r)
	})}

	client := NewOpenAIClient(srv.URL, "test-key", httpClient)
	client.RetryBaseDelay = time.Millisecond
	resp, err := client.Chat(context.Background(), testChatRequest())
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	if calls.Load() != 2 {
		t.Errorf("transport calls = %d, want 2", calls.Load())
	}
	if resp.Message.Content != "ok" {
		t.Errorf("content = %q, want ok", resp.Message.Content)
	}
}

func TestResponseBodyLimit(t *testing.T) {
	var calls atomic.Int32
	httpClient := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		body := bytes.Repeat([]byte("a"), maxResponseBodyBytes+1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     "200 OK",
			Header:     make(http.Header),
			Body:       io.NopCloser(bytes.NewReader(body)),
			Request:    r,
		}, nil
	})}

	client := NewOpenAIClient("http://example.invalid", "test-key", httpClient)
	client.RetryBaseDelay = time.Millisecond
	_, err := client.Chat(context.Background(), testChatRequest())
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("Chat() error = %v, want response size limit error", err)
	}
	if calls.Load() != 1 {
		t.Errorf("transport calls = %d, want 1", calls.Load())
	}
}
