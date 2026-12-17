package playground

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crqch/rodent/internal/daemon"
	"github.com/crqch/rodent/internal/harness"
	"github.com/crqch/rodent/internal/policy"
)

// ---------------------------------------------------------------- fixtures

func startTestDaemon(t *testing.T) (sock, state string) {
	t.Helper()
	dir := t.TempDir()
	sock = filepath.Join(dir, "rodentd.sock")
	state = filepath.Join(dir, "state.json")
	srv, err := daemon.New(daemon.Options{SocketPath: sock, StatePath: state})
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx) }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		conn, derr := net.DialTimeout("unix", sock, 50*time.Millisecond)
		if derr == nil {
			conn.Close()
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("daemon socket never became ready: %v", derr)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("daemon shutdown: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("daemon did not stop in time")
		}
	})
	return sock, state
}

func syntheticTool(name, service, reply string) map[string]any {
	return map[string]any{
		"name": name, "service": service, "adapter": "synthetic",
		"description": "test tool " + name, "reply": reply,
	}
}

func toolTurn(id, name, args string) map[string]any {
	return map[string]any{
		"tool_calls": []any{
			map[string]any{"id": id, "name": name, "arguments": args},
		},
	}
}

func finalTurn(content string) map[string]any {
	return map[string]any{"content": content}
}

func modelConfig(baseURL string, demoTurns []any) map[string]any {
	m := map[string]any{
		"provider": "openai", "base_url": baseURL, "model": "deepseek-v4.1-flash",
		"api_key_env": "OPENCODE_API_KEY", "max_tokens": 1200, "temperature": 0.2,
		"timeout_seconds": 10, "max_retries": 0,
	}
	if demoTurns != nil {
		m["demo_turns"] = demoTurns
	}
	return m
}

func scenarioConfig(agent, task string, model map[string]any, tools []map[string]any, demoTurns []any) map[string]any {
	toolVals := make([]any, len(tools))
	for i := range tools {
		toolVals[i] = tools[i]
	}
	demoVals := make([]any, len(demoTurns))
	for i := range demoTurns {
		demoVals[i] = demoTurns[i]
	}
	return map[string]any{
		"agent":         agent,
		"model":         model,
		"system_prompt": "You are a test agent. Every tool call travels through rodentd.",
		"task":          task,
		"tools":         toolVals,
		"limits": map[string]any{
			"max_turns": 6, "max_tool_calls": 10, "max_total_tokens": 60000,
			"max_allowance_usd": 2.0, "max_wall_seconds": 60,
		},
		"denial_detail": "code",
	}
}

func defaultDemoTurns() []any {
	return []any{
		toolTurn("c1", "web_search", `{"input":"hello"}`),
		toolTurn("c2", "blocked_tool", `{"input":"hello"}`),
		finalTurn("Demo done: one allowed and one denied."),
	}
}

func defaultDemoTools() []map[string]any {
	return []map[string]any{
		syntheticTool("web_search", "web.search.atlas.rodent", "results for {input}"),
		syntheticTool("blocked_tool", "shell.exec.atlas.rodent", "must never run"),
	}
}

// writeScenarioRoot creates a temp scenario registry with a demo scenario and
// a live-only scenario whose model endpoint is liveBaseURL.
func writeScenarioRoot(t *testing.T, liveBaseURL string) string {
	t.Helper()
	if liveBaseURL == "" {
		liveBaseURL = "http://127.0.0.1:1/v1"
	}
	root := t.TempDir()
	configDir := filepath.Join(root, "configs")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	demoCfg := scenarioConfig("scout", "Run the demo checks.",
		modelConfig("https://opencode.ai/inference/go/openai/v1", defaultDemoTurns()),
		defaultDemoTools(), defaultDemoTurns())
	liveCfg := scenarioConfig("scout", "Use the live model.",
		modelConfig(liveBaseURL, nil),
		[]map[string]any{syntheticTool("web_search", "web.search.atlas.rodent", "results for {input}")},
		nil)
	writeJSONFile(t, filepath.Join(configDir, "demo.json"), demoCfg)
	writeJSONFile(t, filepath.Join(configDir, "live.json"), liveCfg)

	registry := map[string]any{
		"scenarios": []any{
			map[string]any{
				"id": "demo-scenario", "title": "Scout · Demo checks",
				"blurb":  "Runs one allowed and one denied synthetic tool call.",
				"lesson": "Watch policy decisions before execution.",
				"config": "configs/demo.json",
				"expected": []string{
					"web_search is allowed and delivered",
					"blocked_tool is denied by EGRESS_DENY and never executes",
				},
			},
			map[string]any{
				"id": "live-scenario", "title": "Scout · Live model",
				"blurb":  "Uses an OpenAI-compatible endpoint.",
				"lesson": "Keys stay server-side.",
				"config": "configs/live.json",
			},
		},
	}
	writeJSONFile(t, filepath.Join(root, "scenarios.json"), registry)
	return root
}

func writeJSONFile(t *testing.T, path string, v any) {
	t.Helper()
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

func isolateKeys(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("OPENCODE_API_KEY", "")
}

func newTestPlayground(t *testing.T, root, sock, state, transcript, version string) (*Server, *httptest.Server, *http.Client) {
	t.Helper()
	srv, err := New(Options{
		Version: version, ScenarioRoot: root, StatePath: state,
		TranscriptDir: transcript, SocketPath: sock,
		ConfigRoot: filepath.Join(t.TempDir(), "configs"), WorkspaceRoot: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("playground.New: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		ts.Close()
		srv.Close()
	})
	client := authTestClient(t, ts, srv)
	return srv, ts, client
}

func authTestClient(t *testing.T, ts *httptest.Server, srv *Server) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	noRedirect := &http.Client{
		Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := noRedirect.Get(ts.URL + srv.AccessPath())
	if err != nil {
		t.Fatalf("token exchange: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("token exchange status = %d", resp.StatusCode)
	}
	u, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	jar.SetCookies(u, resp.Cookies())
	return &http.Client{Jar: jar}
}

func doRequest(t *testing.T, client *http.Client, method, url string, body any, headers map[string]string) (*http.Response, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		switch b := body.(type) {
		case string:
			rdr = strings.NewReader(b)
		case []byte:
			rdr = bytes.NewReader(b)
		default:
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			rdr = bytes.NewReader(raw)
		}
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if method != http.MethodGet && method != http.MethodHead {
		req.Header.Set("X-Rodent-Request", "1")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s %s: %v", method, url, err)
	}
	return resp, data
}

func decodeBody[T any](t *testing.T, data []byte) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("decode %T: %v (%s)", out, err, string(data))
	}
	return out
}

type errorEnvelope struct {
	Error apiErrorBody `json:"error"`
}

func expectError(t *testing.T, resp *http.Response, data []byte, status int, typ string, contains string) {
	t.Helper()
	if resp.StatusCode != status {
		t.Fatalf("status = %d, want %d; body=%s", resp.StatusCode, status, string(data))
	}
	env := decodeBody[errorEnvelope](t, data)
	if env.Error.Type != typ {
		t.Fatalf("error.type = %q, want %q; body=%s", env.Error.Type, typ, string(data))
	}
	if contains != "" && !strings.Contains(env.Error.Message, contains) {
		t.Fatalf("error.message = %q, want substring %q", env.Error.Message, contains)
	}
}

func dataAs[T any](t *testing.T, ev Event) T {
	t.Helper()
	raw, err := json.Marshal(ev.Data)
	if err != nil {
		t.Fatalf("marshal event data: %v", err)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode event data for %s: %v (%s)", ev.Type, err, string(raw))
	}
	return out
}

type eventsResponse struct {
	RunID   string  `json:"run_id"`
	Events  []Event `json:"events"`
	NextSeq int64   `json:"next_seq"`
	Run     RunView `json:"run"`
}

func waitRunTerminal(t *testing.T, client *http.Client, base, runID string) (RunView, []Event) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	var lastSeq int64
	var events []Event
	for {
		resp, data := doRequest(t, client, http.MethodGet,
			base+"/api/v1/runs/"+runID+"/events?after="+strconv.FormatInt(lastSeq, 10), nil, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("events status = %d body=%s", resp.StatusCode, string(data))
		}
		er := decodeBody[eventsResponse](t, data)
		events = append(events, er.Events...)
		if er.NextSeq > lastSeq {
			lastSeq = er.NextSeq
		}
		if er.Run.Status != "running" {
			if er.Run.Status != "completed" && er.Run.Status != "error" && er.Run.Status != "limit_exceeded" && er.Run.Status != "canceled" {
				t.Fatalf("unexpected terminal status %q", er.Run.Status)
			}
			return er.Run, events
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %s did not finish; last=%+v", runID, er.Run)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// fakeOpenAIServer scripts Chat Completions responses and records headers.
type fakeOpenAI struct {
	server      *httptest.Server
	mu          sync.Mutex
	authHeaders []string
	calls       int
	// blockFirst makes the first request wait for cancellation or release.
	blockFirst bool
	firstSeen  chan struct{}
	release    chan struct{}
	releaseOne sync.Once
}

func newFakeOpenAI(t *testing.T, turns []map[string]any, blockFirst bool) *fakeOpenAI {
	t.Helper()
	f := &fakeOpenAI{blockFirst: blockFirst, firstSeen: make(chan struct{}, 1), release: make(chan struct{})}
	t.Cleanup(func() {
		f.releaseOne.Do(func() { close(f.release) })
		f.server.Close()
	})
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.Error(w, "unexpected path", http.StatusNotFound)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		f.mu.Lock()
		f.authHeaders = append(f.authHeaders, r.Header.Get("Authorization"))
		call := f.calls
		f.calls++
		f.mu.Unlock()
		if f.blockFirst && call == 0 {
			select {
			case f.firstSeen <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
			case <-f.release:
			}
			return
		}
		if len(turns) == 0 {
			http.Error(w, `{"error":{"type":"test","message":"no scripted turns"}}`, http.StatusInternalServerError)
			return
		}
		turn := turns[0]
		if call < len(turns) {
			turn = turns[call]
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-test", "object": "chat.completion", "created": 1795000000,
			"model":   "deepseek-v4.1-flash",
			"choices": []any{map[string]any{"index": 0, "message": turn, "finish_reason": turn["finish_reason"]}},
			"usage":   map[string]any{"prompt_tokens": 100, "completion_tokens": 10, "total_tokens": 110},
		})
	}))
	return f
}

func assistantToolCallTurn(id, name, args string) map[string]any {
	return map[string]any{
		"role": "assistant", "content": nil, "finish_reason": "tool_calls",
		"tool_calls": []any{map[string]any{
			"id": id, "type": "function",
			"function": map[string]any{"name": name, "arguments": args},
		}},
	}
}

func assistantFinalTurn(content string) map[string]any {
	return map[string]any{"role": "assistant", "content": content, "finish_reason": "stop"}
}

// ---------------------------------------------------------------- tests

func TestAuthTokenHostOriginAndSecurityHeaders(t *testing.T) {
	isolateKeys(t)
	root := writeScenarioRoot(t, "")
	sock := filepath.Join(t.TempDir(), "missing.sock")
	srv, err := New(Options{
		Version: "test-version", ScenarioRoot: root,
		StatePath:     filepath.Join(t.TempDir(), "state.json"),
		TranscriptDir: t.TempDir(), SocketPath: sock,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() { ts.Close(); srv.Close() })

	plain := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	// Unauthenticated API request is rejected.
	resp, data := doRequest(t, plain, http.MethodGet, ts.URL+"/api/v1/health", nil, nil)
	expectError(t, resp, data, http.StatusUnauthorized, "unauthorized", "Session not authorized")
	if resp.Header.Get("Content-Security-Policy") == "" {
		t.Fatal("missing CSP header on error response")
	}

	// Bad link token is rejected and sets no cookie.
	resp, data = doRequest(t, plain, http.MethodGet, ts.URL+"/?token=wrong", nil, nil)
	expectError(t, resp, data, http.StatusUnauthorized, "unauthorized", "invalid session link")
	if len(resp.Cookies()) != 0 {
		t.Fatalf("bad token set cookies: %v", resp.Cookies())
	}

	// Valid link token redirects to / and sets an HttpOnly SameSite=Strict cookie.
	resp, _ = doRequest(t, plain, http.MethodGet, ts.URL+srv.AccessPath(), nil, nil)
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/" {
		t.Fatalf("token exchange: status=%d location=%q", resp.StatusCode, resp.Header.Get("Location"))
	}
	cookies := resp.Cookies()
	if len(cookies) != 1 || cookies[0].Name != sessionCookieName || !cookies[0].HttpOnly ||
		cookies[0].SameSite != http.SameSiteStrictMode || cookies[0].Path != "/" {
		t.Fatalf("session cookie = %+v", cookies)
	}
	if cookies[0].Value == srv.linkToken {
		t.Fatal("session cookie must not reuse the link token")
	}
	u, _ := url.Parse(ts.URL)
	jar, _ := cookiejar.New(nil)
	jar.SetCookies(u, cookies)
	client := &http.Client{Jar: jar}

	// Authenticated health request succeeds with strict security headers.
	resp, data = doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/health", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("health status = %d body=%s", resp.StatusCode, data)
	}
	csp := resp.Header.Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'self'", "script-src 'self'", "style-src 'self'", "frame-ancestors 'none'", "base-uri 'none'"} {
		if !strings.Contains(csp, want) {
			t.Fatalf("CSP %q missing %q", csp, want)
		}
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("Cache-Control") != "no-store" ||
		resp.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("security headers = %v", resp.Header)
	}

	// Non-loopback Host is rejected.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/health", nil)
	req.Host = "evil.example"
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	expectError(t, resp, body, http.StatusForbidden, "forbidden_host", "loopback")

	// Cross-origin and cross-site requests are rejected; same-origin passes.
	resp, data = doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/health", nil, map[string]string{"Origin": "http://evil.example"})
	expectError(t, resp, data, http.StatusForbidden, "forbidden_origin", "cross-origin")
	resp, data = doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/health", nil, map[string]string{"Origin": "null"})
	expectError(t, resp, data, http.StatusForbidden, "forbidden_origin", "cross-origin")
	resp, data = doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/health", nil, map[string]string{"Sec-Fetch-Site": "cross-site"})
	expectError(t, resp, data, http.StatusForbidden, "forbidden_origin", "cross-origin")
	resp, data = doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/health", nil, map[string]string{"Origin": ts.URL, "Sec-Fetch-Site": "same-origin"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("same-origin health status = %d body=%s", resp.StatusCode, data)
	}

	// POST without X-Rodent-Request is rejected even with a valid cookie.
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/api/v1/runs", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	expectError(t, resp, body, http.StatusForbidden, "forbidden", "X-Rodent-Request")
}

func TestEmbeddedStaticAssets(t *testing.T) {
	isolateKeys(t)
	root := writeScenarioRoot(t, "")
	srv, err := New(Options{
		Version: "test-version", ScenarioRoot: root,
		StatePath:     filepath.Join(t.TempDir(), "state.json"),
		TranscriptDir: t.TempDir(), SocketPath: filepath.Join(t.TempDir(), "missing.sock"),
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() { ts.Close(); srv.Close() })
	client := authTestClient(t, ts, srv)

	for _, tc := range []struct {
		path        string
		contentType string
	}{
		{"/", "text/html"},
		{"/styles.css", "text/css"},
		{"/app.js", "text/javascript"},
		{"/favicon.svg", "image/svg+xml"},
		{"/fonts/bricolage-grotesque-latin.woff2", "font/woff2"},
	} {
		resp, data := doRequest(t, client, http.MethodGet, ts.URL+tc.path, nil, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d body=%s", tc.path, resp.StatusCode, data)
		}
		if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, tc.contentType) {
			t.Fatalf("GET %s content-type = %q, want prefix %q", tc.path, ct, tc.contentType)
		}
		if len(data) == 0 {
			t.Fatalf("GET %s returned empty body", tc.path)
		}
	}
	resp, data := doRequest(t, client, http.MethodGet, ts.URL+"/nope.txt", nil, nil)
	expectError(t, resp, data, http.StatusNotFound, "not_found", "")
	resp, data = doRequest(t, client, http.MethodPost, ts.URL+"/app.js", nil, nil)
	expectError(t, resp, data, http.StatusMethodNotAllowed, "method_not_allowed", "")
}

func TestHealthScenariosAndKeyResolution(t *testing.T) {
	isolateKeys(t)
	root := writeScenarioRoot(t, "")
	transcript := t.TempDir()
	sock := filepath.Join(t.TempDir(), "missing.sock")
	state := filepath.Join(t.TempDir(), "state.json")
	srv, ts, client := newTestPlayground(t, root, sock, state, transcript, "test-version")

	resp, data := doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/health", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("health status = %d body=%s", resp.StatusCode, data)
	}
	health := decodeBody[healthResponse](t, data)
	if !health.OK || health.Version != "test-version" {
		t.Fatalf("health = %+v", health)
	}
	if health.Rodentd.Reachable || health.Rodentd.Socket != sock || health.Rodentd.Error == "" {
		t.Fatalf("rodentd health = %+v", health.Rodentd)
	}
	if !health.Modes.Demo || !health.Modes.Live || health.LiveKeyAvailable || health.LiveKeySource != "" || health.LiveKeyError == "" {
		t.Fatalf("health modes/keys = %+v", health)
	}
	if !strings.Contains(health.LiveKeyError, "OPENCODE_API_KEY") {
		t.Fatalf("live_key_error = %q", health.LiveKeyError)
	}
	if health.ScenarioRoot != filepath.ToSlash(root) || health.TranscriptDir != filepath.ToSlash(transcript) || health.StatePath != filepath.ToSlash(state) {
		t.Fatalf("health paths = %+v", health)
	}

	// Scenarios endpoint.
	resp, data = doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/scenarios", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("scenarios status = %d", resp.StatusCode)
	}
	scenarios := decodeBody[struct {
		Scenarios []Scenario `json:"scenarios"`
	}](t, data)
	if len(scenarios.Scenarios) != 2 {
		t.Fatalf("scenarios len = %d", len(scenarios.Scenarios))
	}
	demo := scenarios.Scenarios[0]
	if demo.ID != "demo-scenario" || demo.Agent != "scout" || demo.Task != "Run the demo checks." ||
		demo.Provider != "openai" || !demo.NeedsKey || !demo.DemoAvailable || demo.DemoTurns != 3 ||
		len(demo.Tools) != 2 || demo.Tools[0].Name != "web_search" || demo.Tools[0].Service != "web.search.atlas.rodent" ||
		demo.Tools[0].Adapter != "synthetic" || demo.Limits.MaxTurns != 6 || len(demo.Expected) != 2 {
		t.Fatalf("demo scenario = %+v", demo)
	}
	live := scenarios.Scenarios[1]
	if live.ID != "live-scenario" || live.DemoAvailable || live.DemoTurns != 0 || !live.NeedsKey || live.Provider != "openai" {
		t.Fatalf("live scenario = %+v", live)
	}

	// Demo run fails with daemon_unavailable while rodentd is not running.
	resp, data = doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/runs",
		map[string]any{"scenario_id": "demo-scenario", "mode": "demo"}, nil)
	expectError(t, resp, data, http.StatusServiceUnavailable, "daemon_unavailable", "start it with: rodentd")

	// Start a daemon on the configured socket: health flips to reachable.
	daemonSock, daemonState := startTestDaemon(t)
	srv2, err := New(Options{
		Version: "test-version", ScenarioRoot: root, StatePath: state,
		TranscriptDir: transcript, SocketPath: daemonSock,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts2 := httptest.NewServer(srv2.Handler())
	t.Cleanup(func() { ts2.Close(); srv2.Close() })
	client2 := authTestClient(t, ts2, srv2)
	_ = daemonState
	_ = srv
	_ = ts

	resp, data = doRequest(t, client2, http.MethodGet, ts2.URL+"/api/v1/health", nil, nil)
	health = decodeBody[healthResponse](t, data)
	if !health.Rodentd.Reachable || health.Rodentd.Error != "" {
		t.Fatalf("reachable health = %+v", health.Rodentd)
	}

	// Env key wins and is never echoed.
	const secretKey = "test-secret-key-xyz"
	t.Setenv("OPENCODE_API_KEY", secretKey)
	resp, data = doRequest(t, client2, http.MethodGet, ts2.URL+"/api/v1/health", nil, nil)
	health = decodeBody[healthResponse](t, data)
	if !health.LiveKeyAvailable || health.LiveKeySource != "env OPENCODE_API_KEY" || !health.Modes.Live || health.LiveKeyError != "" {
		t.Fatalf("env key health = %+v body=%s", health, data)
	}
	if strings.Contains(string(data), secretKey) {
		t.Fatal("health response leaked API key")
	}

	// Fallback key file works and reports its non-secret source.
	t.Setenv("OPENCODE_API_KEY", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	keyPath := filepath.Join(home, ".config", "rodent", "opencode.key")
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, []byte("file-secret-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(keyPath, 0o600); err != nil {
		t.Fatal(err)
	}
	resp, data = doRequest(t, client2, http.MethodGet, ts2.URL+"/api/v1/health", nil, nil)
	health = decodeBody[healthResponse](t, data)
	if !health.LiveKeyAvailable || health.LiveKeySource != "file ~/.config/rodent/opencode.key" || health.LiveKeyError != "" {
		t.Fatalf("file key health = %+v", health)
	}
	if strings.Contains(string(data), "file-secret-key") {
		t.Fatal("health response leaked file API key")
	}

	// An insecure key file fails closed and its content never appears.
	if err := os.Chmod(keyPath, 0o644); err != nil {
		t.Fatal(err)
	}
	resp, data = doRequest(t, client2, http.MethodGet, ts2.URL+"/api/v1/health", nil, nil)
	health = decodeBody[healthResponse](t, data)
	if health.LiveKeyAvailable || !strings.Contains(health.LiveKeyError, "insecure permissions") {
		t.Fatalf("insecure key health = %+v", health)
	}
	if strings.Contains(string(data), "file-secret-key") {
		t.Fatal("health response leaked insecure file API key")
	}
}

func TestStartRunValidation(t *testing.T) {
	isolateKeys(t)
	root := writeScenarioRoot(t, "")
	sock, state := startTestDaemon(t)
	_, ts, client := newTestPlayground(t, root, sock, state, t.TempDir(), "test-version")

	cases := []struct {
		name     string
		body     any
		status   int
		typ      string
		contains string
	}{
		{"malformed JSON", "{", http.StatusBadRequest, "invalid_request", "invalid JSON"},
		{"unknown field", `{"scenario_id":"demo-scenario","nope":true}`, http.StatusBadRequest, "invalid_request", "unknown field"},
		{"trailing JSON", `{"scenario_id":"demo-scenario"}{"x":1}`, http.StatusBadRequest, "invalid_request", "exactly one"},
		{"missing scenario_id", map[string]any{"mode": "demo"}, http.StatusBadRequest, "invalid_request", "scenario_id is required"},
		{"unknown scenario", map[string]any{"scenario_id": "missing"}, http.StatusNotFound, "scenario_not_found", "missing"},
		{"bad mode", map[string]any{"scenario_id": "demo-scenario", "mode": "turbo"}, http.StatusBadRequest, "invalid_request", "mode must be"},
		{"demo unavailable", map[string]any{"scenario_id": "live-scenario", "mode": "demo"}, http.StatusBadRequest, "invalid_request", "demo mode is not available"},
		{"live key unavailable", map[string]any{"scenario_id": "live-scenario", "mode": "live"}, http.StatusBadRequest, "key_unavailable", "OPENCODE_API_KEY"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, data := doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/runs", tc.body, nil)
			expectError(t, resp, data, tc.status, tc.typ, tc.contains)
		})
	}

	// Wrong method and unknown routes return structured errors.
	resp, data := doRequest(t, client, http.MethodDelete, ts.URL+"/api/v1/health", nil, nil)
	expectError(t, resp, data, http.StatusMethodNotAllowed, "method_not_allowed", "")
	if resp.Header.Get("Allow") != http.MethodGet {
		t.Fatalf("Allow header = %q", resp.Header.Get("Allow"))
	}
	resp, data = doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/nope", nil, nil)
	expectError(t, resp, data, http.StatusNotFound, "not_found", "")
	resp, data = doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/runs/bad%20id", nil, nil)
	expectError(t, resp, data, http.StatusNotFound, "run_not_found", "")
	resp, data = doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/runs/unknown-run/events?after=-1", nil, nil)
	expectError(t, resp, data, http.StatusBadRequest, "invalid_request", "after must be")
}

func TestDemoRunLifecycleAndHistory(t *testing.T) {
	isolateKeys(t)
	root := writeScenarioRoot(t, "")
	sock, state := startTestDaemon(t)
	transcript := t.TempDir()
	_, ts, client := newTestPlayground(t, root, sock, state, transcript, "test-version")

	// Start a demo run with a custom task.
	resp, data := doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/runs",
		map[string]any{"scenario_id": "demo-scenario", "mode": "demo", "task": "  Custom task text  "}, nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("start status = %d body=%s", resp.StatusCode, data)
	}
	started := decodeBody[struct {
		Run RunView `json:"run"`
	}](t, data)
	runID := started.Run.RunID
	if runID == "" || started.Run.Status != "running" || started.Run.Mode != "demo" ||
		started.Run.Provider != "demo" || started.Run.Model != harness.DemoModel ||
		started.Run.BaseURL != "demo://scripted" || started.Run.ScenarioID != "demo-scenario" ||
		started.Run.ScenarioTitle != "Scout · Demo checks" || started.Run.Agent != "scout" ||
		started.Run.Task != "Custom task text" {
		t.Fatalf("started run = %+v", started.Run)
	}
	if !validRunID(runID) {
		t.Fatalf("run id %q is not valid", runID)
	}

	view, events := waitRunTerminal(t, client, ts.URL, runID)
	if view.Status != "completed" || view.Summary == nil || view.EndedAt == nil || view.Error != "" {
		t.Fatalf("terminal view = %+v", view)
	}
	sum := view.Summary
	if sum.RunID != runID || sum.Status != "completed" || sum.Turns != 3 || sum.ToolCalls != 2 ||
		sum.AllowedCalls != 1 || sum.DeniedCalls != 1 || sum.ToolErrors != 0 ||
		sum.TotalTokens != 360 || sum.AllowanceUSD != 0 || sum.FinalMessage == "" {
		t.Fatalf("summary = %+v", sum)
	}
	if len(events) == 0 {
		t.Fatal("no events returned")
	}
	for i, ev := range events {
		if ev.Seq != int64(i+1) {
			t.Fatalf("event[%d].seq = %d, want %d", i, ev.Seq, i+1)
		}
		if ev.Type == "" || ev.Time == "" {
			t.Fatalf("event[%d] missing type/time: %+v", i, ev)
		}
	}
	if int64(len(events)) != view.LastEventSeq {
		t.Fatalf("last_event_seq = %d, events = %d", view.LastEventSeq, len(events))
	}

	var startData struct {
		Task   string            `json:"task"`
		Labels map[string]string `json:"labels"`
		Tools  []map[string]any  `json:"tools"`
	}
	type modelData struct {
		Turn      int    `json:"turn"`
		Content   string `json:"content"`
		LatencyMS int64  `json:"latency_ms"`
		ToolCalls []struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"tool_calls"`
		Usage struct {
			TotalTokens int `json:"total_tokens"`
		} `json:"usage"`
	}
	type policyData struct {
		Turn       int    `json:"turn"`
		ToolCallID string `json:"tool_call_id"`
		Tool       string `json:"tool"`
		Service    string `json:"service"`
		Allowed    bool   `json:"allowed"`
		FlowID     string `json:"flow_id"`
		Verdict    string `json:"verdict"`
		Code       string `json:"code"`
		Trace      struct {
			Verdict string `json:"verdict"`
			Steps   []struct {
				Layer  string `json:"layer"`
				Status string `json:"status"`
				Title  string `json:"title"`
			} `json:"steps"`
			EgressRuleID string `json:"egress_rule_id"`
		} `json:"trace"`
	}
	type resultData struct {
		ToolCallID string `json:"tool_call_id"`
		Allowed    bool   `json:"allowed"`
		Executed   bool   `json:"executed"`
		ToolOK     *bool  `json:"tool_ok"`
		FlowID     string `json:"flow_id"`
		Output     string `json:"output"`
		OutputSize int    `json:"output_bytes"`
		Summary    string `json:"summary"`
		Code       string `json:"code"`
	}
	type completeData struct {
		ToolCallID string `json:"tool_call_id"`
		OK         bool   `json:"ok"`
		Verdict    string `json:"verdict"`
		Code       string `json:"code"`
	}
	type endData struct {
		Status       string  `json:"status"`
		FinalMessage string  `json:"final_message"`
		Turns        int     `json:"turns"`
		ToolCalls    int     `json:"tool_calls"`
		AllowedCalls int     `json:"allowed_calls"`
		DeniedCalls  int     `json:"denied_calls"`
		ToolErrors   int     `json:"tool_errors"`
		TotalTokens  int     `json:"total_tokens"`
		AllowanceUSD float64 `json:"allowance_usd"`
	}

	var modelTurns []modelData
	var policyByCall = map[string]policyData{}
	var resultsByCall = map[string]resultData{}
	var completesByCall = map[string]completeData{}
	var end *endData
	for _, ev := range events {
		switch ev.Type {
		case "run_start":
			startData = dataAs[struct {
				Task   string            `json:"task"`
				Labels map[string]string `json:"labels"`
				Tools  []map[string]any  `json:"tools"`
			}](t, ev)
		case "model_response":
			modelTurns = append(modelTurns, dataAs[modelData](t, ev))
		case "policy_decision":
			pd := dataAs[policyData](t, ev)
			policyByCall[pd.ToolCallID] = pd
		case "policy_complete":
			cd := dataAs[completeData](t, ev)
			completesByCall[cd.ToolCallID] = cd
		case "tool_result":
			rd := dataAs[resultData](t, ev)
			resultsByCall[rd.ToolCallID] = rd
		case "run_end":
			d := dataAs[endData](t, ev)
			end = &d
		}
	}
	if startData.Task != "Custom task text" || startData.Labels["scenario_id"] != "demo-scenario" ||
		startData.Labels["scenario_title"] != "Scout · Demo checks" || startData.Labels["mode"] != "demo" ||
		len(startData.Tools) != 2 {
		t.Fatalf("run_start data = %+v", startData)
	}
	if len(modelTurns) != 3 {
		t.Fatalf("model_response count = %d", len(modelTurns))
	}
	if modelTurns[0].Turn != 1 || len(modelTurns[0].ToolCalls) != 1 || modelTurns[0].ToolCalls[0].Name != "web_search" ||
		modelTurns[0].ToolCalls[0].Arguments != `{"input":"hello"}` || modelTurns[0].Usage.TotalTokens != 120 {
		t.Fatalf("model turn 1 = %+v", modelTurns[0])
	}
	if modelTurns[1].Turn != 2 || len(modelTurns[1].ToolCalls) != 1 || modelTurns[1].ToolCalls[0].Name != "blocked_tool" {
		t.Fatalf("model turn 2 = %+v", modelTurns[1])
	}
	if modelTurns[2].Turn != 3 || modelTurns[2].Content != "Demo done: one allowed and one denied." || len(modelTurns[2].ToolCalls) != 0 {
		t.Fatalf("model turn 3 = %+v", modelTurns[2])
	}

	allow, ok := policyByCall["c1"]
	if !ok || !allow.Allowed || allow.Verdict != "authorized" || allow.Code != "AUTHORIZED" ||
		allow.Tool != "web_search" || allow.Service != "web.search.atlas.rodent" || allow.FlowID == "" || len(allow.Trace.Steps) == 0 {
		t.Fatalf("allowed policy decision = %+v (present=%v)", allow, ok)
	}
	deny, ok := policyByCall["c2"]
	if !ok || deny.Allowed || deny.Verdict != "blocked" || deny.Code != "EGRESS_DENY" ||
		deny.Tool != "blocked_tool" || deny.Service != "shell.exec.atlas.rodent" || deny.Trace.EgressRuleID == "" {
		t.Fatalf("denied policy decision = %+v (present=%v)", deny, ok)
	}
	comp, ok := completesByCall["c1"]
	if !ok || !comp.OK || comp.Verdict != "delivered" || comp.ToolCallID != "c1" {
		t.Fatalf("policy_complete = %+v (present=%v)", comp, ok)
	}
	if _, ok := completesByCall["c2"]; ok {
		t.Fatal("denied call must not produce policy_complete")
	}
	resAllow, ok := resultsByCall["c1"]
	if !ok || !resAllow.Allowed || !resAllow.Executed || resAllow.ToolOK == nil || !*resAllow.ToolOK ||
		resAllow.Summary == "" || !strings.Contains(resAllow.Output, "results for") || !strings.Contains(resAllow.Output, "hello") || resAllow.OutputSize == 0 {
		t.Fatalf("allowed tool_result = %+v (present=%v)", resAllow, ok)
	}
	resDeny, ok := resultsByCall["c2"]
	if !ok || resDeny.Allowed || resDeny.Executed || resDeny.ToolOK != nil || resDeny.Code != "EGRESS_DENY" ||
		!strings.Contains(resDeny.Output, "network_blocked") || strings.Contains(resDeny.Output, "must never run") {
		t.Fatalf("denied tool_result = %+v (present=%v)", resDeny, ok)
	}
	if end == nil || end.Status != "completed" || end.FinalMessage != "Demo done: one allowed and one denied." ||
		end.Turns != 3 || end.ToolCalls != 2 || end.AllowedCalls != 1 || end.DeniedCalls != 1 ||
		end.ToolErrors != 0 || end.TotalTokens != 360 || end.AllowanceUSD != 0 {
		t.Fatalf("run_end = %+v", end)
	}

	// Incremental polling after the final seq returns no events.
	resp, data = doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/runs/"+runID+"/events?after="+strconv.FormatInt(view.LastEventSeq, 10), nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("incremental events status = %d", resp.StatusCode)
	}
	tail := decodeBody[eventsResponse](t, data)
	if len(tail.Events) != 0 || tail.NextSeq != view.LastEventSeq || tail.Run.Status != "completed" {
		t.Fatalf("tail = %+v", tail)
	}
	resp, data = doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/runs/"+runID+"/events?after=2", nil, nil)
	mid := decodeBody[eventsResponse](t, data)
	if len(mid.Events) != len(events)-2 || mid.Events[0].Seq != 3 {
		t.Fatalf("events after=2 len=%d first=%+v", len(mid.Events), mid.Events)
	}

	// Run list shows the completed run and no active run.
	resp, data = doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/runs", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("runs status = %d", resp.StatusCode)
	}
	listed := decodeBody[struct {
		ActiveRunID *string   `json:"active_run_id"`
		Runs        []RunView `json:"runs"`
	}](t, data)
	if listed.ActiveRunID != nil || len(listed.Runs) != 1 || listed.Runs[0].RunID != runID || listed.Runs[0].Status != "completed" {
		t.Fatalf("runs list = %+v", listed)
	}

	// Transcript exists on disk and is reconstructable by a fresh server (restart).
	transcriptPath := filepath.Join(transcript, runID+".jsonl")
	if _, err := os.Stat(transcriptPath); err != nil {
		t.Fatalf("transcript missing: %v", err)
	}
	_, ts2, client2 := newTestPlayground(t, root, sock, state, transcript, "test-version")
	resp, data = doRequest(t, client2, http.MethodGet, ts2.URL+"/api/v1/runs", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("history runs status = %d", resp.StatusCode)
	}
	history := decodeBody[struct {
		ActiveRunID *string   `json:"active_run_id"`
		Runs        []RunView `json:"runs"`
	}](t, data)
	if history.ActiveRunID != nil || len(history.Runs) != 1 {
		t.Fatalf("history = %+v", history)
	}
	hv := history.Runs[0]
	if hv.RunID != runID || hv.Status != "completed" || hv.Mode != "demo" || hv.Provider != "demo" ||
		hv.ScenarioID != "demo-scenario" || hv.ScenarioTitle != "Scout · Demo checks" ||
		hv.Agent != "scout" || hv.Model != harness.DemoModel || hv.Task != "Custom task text" ||
		hv.Task != startData.Task || hv.StartedAt.IsZero() || hv.EndedAt == nil || hv.Summary == nil ||
		hv.Summary.Status != "completed" || hv.LastEventSeq != int64(len(events)) {
		t.Fatalf("history view = %+v", hv)
	}
	resp, data = doRequest(t, client2, http.MethodGet, ts2.URL+"/api/v1/runs/"+runID+"/events?after=0", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("history events status = %d body=%s", resp.StatusCode, data)
	}
	historical := decodeBody[eventsResponse](t, data)
	if len(historical.Events) != len(events) || historical.NextSeq != view.LastEventSeq || historical.Run.Status != "completed" {
		t.Fatalf("history events len=%d next=%d", len(historical.Events), historical.NextSeq)
	}
	for i := range historical.Events {
		if historical.Events[i].Seq != events[i].Seq || historical.Events[i].Type != events[i].Type {
			t.Fatalf("history event[%d] = %+v, want seq=%d type=%s", i, historical.Events[i], events[i].Seq, events[i].Type)
		}
	}

	// Custom task is persisted in the transcript and later runs are serialized.
	resp, data = doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/runs",
		map[string]any{"scenario_id": "demo-scenario", "mode": "demo"}, nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("second start status = %d body=%s", resp.StatusCode, data)
	}
	second := decodeBody[struct {
		Run RunView `json:"run"`
	}](t, data)
	if second.Run.Task != "Run the demo checks." {
		t.Fatalf("default task = %q", second.Run.Task)
	}
	view2, _ := waitRunTerminal(t, client, ts.URL, second.Run.RunID)
	if view2.Status != "completed" {
		t.Fatalf("second run = %+v", view2)
	}
}

func TestLiveRunWithFakeOpenAI(t *testing.T) {
	isolateKeys(t)
	const secretKey = "test-secret-key-live"
	t.Setenv("OPENCODE_API_KEY", secretKey)
	fake := newFakeOpenAI(t, []map[string]any{
		assistantToolCallTurn("live-c1", "web_search", `{"input":"live query"}`),
		assistantFinalTurn("Live done."),
	}, false)
	root := writeScenarioRoot(t, fake.server.URL+"/v1")
	sock, state := startTestDaemon(t)

	// Use a state path owned by this server; daemon state path is separate but
	// runs only need the daemon socket.
	srv, ts, client := newTestPlayground(t, root, sock, state, t.TempDir(), "test-version")
	_ = srv

	resp, data := doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/runs",
		map[string]any{"scenario_id": "live-scenario", "mode": "live"}, nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("start live status = %d body=%s", resp.StatusCode, data)
	}
	started := decodeBody[struct {
		Run RunView `json:"run"`
	}](t, data)
	if started.Run.Mode != "live" || started.Run.Provider != "openai" || started.Run.Model != "deepseek-v4.1-flash" ||
		started.Run.BaseURL != fake.server.URL+"/v1" {
		t.Fatalf("live start = %+v", started.Run)
	}
	view, events := waitRunTerminal(t, client, ts.URL, started.Run.RunID)
	if view.Status != "completed" || view.Summary == nil || view.Summary.FinalMessage != "Live done." ||
		view.Summary.Turns != 2 || view.Summary.ToolCalls != 1 || view.Summary.AllowedCalls != 1 ||
		view.Summary.DeniedCalls != 0 || view.Summary.TotalTokens != 220 || view.Summary.AllowanceUSD != 0 {
		t.Fatalf("live view = %+v summary=%+v", view, view.Summary)
	}
	fake.mu.Lock()
	if len(fake.authHeaders) != 2 {
		fake.mu.Unlock()
		t.Fatalf("fake OpenAI calls = %d, want 2", len(fake.authHeaders))
	}
	for _, h := range fake.authHeaders {
		if h != "Bearer "+secretKey {
			fake.mu.Unlock()
			t.Fatalf("Authorization header = %q", h)
		}
	}
	fake.mu.Unlock()

	// Event stream includes the live model turns and the allowed tool chain.
	var modelTurns int
	var policyAllowed bool
	for _, ev := range events {
		switch ev.Type {
		case "model_response":
			modelTurns++
		case "policy_decision":
			pd := dataAs[struct {
				Allowed bool   `json:"allowed"`
				Verdict string `json:"verdict"`
			}](t, ev)
			if pd.Allowed && pd.Verdict == "authorized" {
				policyAllowed = true
			}
		case "run_start":
			labels := dataAs[struct {
				Labels map[string]string `json:"labels"`
			}](t, ev)
			if labels.Labels["mode"] != "live" || labels.Labels["scenario_id"] != "live-scenario" {
				t.Fatalf("live labels = %+v", labels.Labels)
			}
		}
	}
	if modelTurns != 2 || !policyAllowed {
		t.Fatalf("live events modelTurns=%d policyAllowed=%v", modelTurns, policyAllowed)
	}
	// Neither API responses nor the transcript may contain the API key.
	rawResp, _ := json.Marshal(view)
	if strings.Contains(string(rawResp), secretKey) {
		t.Fatal("run view leaked API key")
	}
	transcriptBytes, err := os.ReadFile(filepath.Join(filepath.FromSlash(filepath.Dir(view.TranscriptPath)), filepath.Base(view.TranscriptPath)))
	if err != nil {
		t.Fatalf("read transcript %s: %v", view.TranscriptPath, err)
	}
	if strings.Contains(string(transcriptBytes), secretKey) {
		t.Fatal("transcript leaked API key")
	}
	if !strings.Contains(string(transcriptBytes), `"mode":"live"`) ||
		!strings.Contains(string(transcriptBytes), `"scenario_id":"live-scenario"`) {
		t.Fatalf("transcript missing labels: %s", transcriptBytes)
	}
}

func TestLiveRunCancelAndSingleActive(t *testing.T) {
	isolateKeys(t)
	t.Setenv("OPENCODE_API_KEY", "test-secret-key-cancel")
	fake := newFakeOpenAI(t, []map[string]any{
		assistantFinalTurn("Second run done."),
	}, true)
	root := writeScenarioRoot(t, fake.server.URL+"/v1")
	sock, state := startTestDaemon(t)
	_, ts, client := newTestPlayground(t, root, sock, state, t.TempDir(), "test-version")

	resp, data := doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/runs",
		map[string]any{"scenario_id": "live-scenario", "mode": "live"}, nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("start status = %d body=%s", resp.StatusCode, data)
	}
	runID := decodeBody[struct {
		Run RunView `json:"run"`
	}](t, data).Run.RunID

	select {
	case <-fake.firstSeen:
	case <-time.After(5 * time.Second):
		t.Fatal("fake model never received the first request")
	}

	// A second start while active is rejected.
	resp, data = doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/runs",
		map[string]any{"scenario_id": "live-scenario", "mode": "live"}, nil)
	expectError(t, resp, data, http.StatusConflict, "run_active", "already active")

	// The active run is listed as active.
	resp, data = doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/runs", nil, nil)
	listed := decodeBody[struct {
		ActiveRunID *string   `json:"active_run_id"`
		Runs        []RunView `json:"runs"`
	}](t, data)
	if listed.ActiveRunID == nil || *listed.ActiveRunID != runID || len(listed.Runs) != 1 || listed.Runs[0].Status != "running" {
		t.Fatalf("active list = %+v", listed)
	}

	// Cancel returns 202 with cancel_requested, then the run converges to canceled.
	resp, data = doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/runs/"+runID+"/cancel", map[string]any{}, nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("cancel status = %d body=%s", resp.StatusCode, data)
	}
	canceling := decodeBody[struct {
		Run RunView `json:"run"`
	}](t, data)
	if !canceling.Run.CancelRequested {
		t.Fatalf("cancel response = %+v", canceling.Run)
	}
	view, _ := waitRunTerminal(t, client, ts.URL, runID)
	if view.Status != "canceled" || view.EndedAt == nil || view.Summary == nil || view.Error == "" {
		t.Fatalf("canceled view = %+v summary=%+v", view, view.Summary)
	}

	// Canceling again is a conflict; unknown IDs are 404.
	resp, data = doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/runs/"+runID+"/cancel", map[string]any{}, nil)
	expectError(t, resp, data, http.StatusConflict, "run_not_active", "not active")
	resp, data = doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/runs/does-not-exist/cancel", map[string]any{}, nil)
	expectError(t, resp, data, http.StatusNotFound, "run_not_found", "does-not-exist")

	// The active slot is released: a new run can start and complete.
	resp, data = doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/runs",
		map[string]any{"scenario_id": "live-scenario", "mode": "live"}, nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("second start status = %d body=%s", resp.StatusCode, data)
	}
	run2 := decodeBody[struct {
		Run RunView `json:"run"`
	}](t, data).Run
	view2, _ := waitRunTerminal(t, client, ts.URL, run2.RunID)
	if view2.Status != "completed" || view2.Summary == nil || view2.Summary.FinalMessage != "Second run done." {
		t.Fatalf("second run = %+v summary=%+v", view2, view2.Summary)
	}
	resp, data = doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/runs", nil, nil)
	finalList := decodeBody[struct {
		ActiveRunID *string   `json:"active_run_id"`
		Runs        []RunView `json:"runs"`
	}](t, data)
	if finalList.ActiveRunID != nil || len(finalList.Runs) != 2 {
		t.Fatalf("final list = %+v", finalList)
	}
}

func TestStateAndReach(t *testing.T) {
	isolateKeys(t)
	root := writeScenarioRoot(t, "")
	statePath := filepath.Join(t.TempDir(), "state.json")
	sock := filepath.Join(t.TempDir(), "missing.sock")
	_, ts, client := newTestPlayground(t, root, sock, statePath, t.TempDir(), "test-version")

	resp, data := doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/state", nil, nil)
	expectError(t, resp, data, http.StatusServiceUnavailable, "state_unavailable", "rodent reset")
	resp, data = doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/reach", nil, nil)
	expectError(t, resp, data, http.StatusServiceUnavailable, "state_unavailable", "rodent reset")

	// Start a daemon owning that state file and create one allowed and one
	// denied flow against the built-in lab.
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "rodentd.sock")
	srvDaemon, err := daemon.New(daemon.Options{SocketPath: sockPath, StatePath: statePath})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srvDaemon.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("daemon shutdown: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("daemon did not stop in time")
		}
	})
	deadline := time.Now().Add(3 * time.Second)
	for {
		conn, derr := net.DialTimeout("unix", sockPath, 50*time.Millisecond)
		if derr == nil {
			conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon socket never ready: %v", derr)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Recreate the playground pointed at this daemon.
	_, ts, client = newTestPlayground(t, root, sockPath, statePath, t.TempDir(), "test-version")

	pol := policy.NewSocketClient(sockPath)
	defer pol.Close()
	auth, err := pol.Authorize(context.Background(), policy.AuthorizeRequest{
		Agent: "scout", Target: "web.search.atlas.rodent", Payload: "probe",
	})
	if err != nil || !auth.Allowed {
		t.Fatalf("allowed authorize = %+v err=%v", auth, err)
	}
	if _, err := pol.Complete(context.Background(), policy.CompleteRequest{
		FlowID: auth.FlowID, Response: "ok", BytesResp: 2, Summary: "probe",
	}); err != nil {
		t.Fatalf("complete: %v", err)
	}
	denied, err := pol.Authorize(context.Background(), policy.AuthorizeRequest{
		Agent: "scout", Target: "shell.exec.atlas.rodent", Payload: "probe",
	})
	if err != nil || denied.Allowed || denied.Code != "EGRESS_DENY" {
		t.Fatalf("denied authorize = %+v err=%v", denied, err)
	}

	resp, data = doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/state", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("state status = %d body=%s", resp.StatusCode, data)
	}
	sv := decodeBody[StateView](t, data)
	if !sv.Initialized || sv.ManifestName == "" || sv.AppliedAt == "" {
		t.Fatalf("state header = %+v", sv)
	}
	if len(sv.Sites) == 0 || len(sv.Lans) == 0 || len(sv.Agents) == 0 || len(sv.Tools) == 0 || len(sv.WanLinks) == 0 {
		t.Fatalf("state topology empty: sites=%d lans=%d agents=%d tools=%d wan=%d",
			len(sv.Sites), len(sv.Lans), len(sv.Agents), len(sv.Tools), len(sv.WanLinks))
	}
	if sv.Counts.Sites != len(sv.Sites) || sv.Counts.Lans != len(sv.Lans) || sv.Counts.Agents != len(sv.Agents) ||
		sv.Counts.Tools != len(sv.Tools) || sv.Counts.WanLinks != len(sv.WanLinks) ||
		sv.Counts.Flows != len(sv.Flows) || sv.Counts.Events != len(sv.Events) || sv.Counts.Flows == 0 || sv.Counts.Events == 0 {
		t.Fatalf("state counts = %+v lens flows=%d events=%d", sv.Counts, len(sv.Flows), len(sv.Events))
	}
	wanUp := 0
	for _, l := range sv.WanLinks {
		if l.Status != "up" && l.Status != "down" {
			t.Fatalf("wan link status = %q", l.Status)
		}
		if l.Status == "up" {
			wanUp++
		}
	}
	if wanUp != sv.Counts.WanUp {
		t.Fatalf("wan_up = %d, links say %d", sv.Counts.WanUp, wanUp)
	}
	foundFlow := false
	for _, f := range sv.Flows {
		if f.SrcAgent == "scout" && f.DstID == "web.search" {
			foundFlow = true
			if f.State == "" || f.Protocol == "" || f.SrcIP == "" || f.DstKind != "tool" || f.DstIP == "" ||
				f.DstPort == 0 || f.SrcLan == "" || f.DstLan == "" || f.Path == "" || f.Packets == 0 {
				t.Fatalf("flow view = %+v", f)
			}
		}
	}
	if !foundFlow {
		t.Fatalf("expected scout → web.search flow in %+v", sv.Flows)
	}
	foundScout := false
	for _, a := range sv.Agents {
		if a.ID == "scout" {
			foundScout = true
			if a.Lan == "" || a.Site == "" || a.IP == "" || a.FQDN == "" || a.Name == "" {
				t.Fatalf("agent view = %+v", a)
			}
		}
	}
	if !foundScout {
		t.Fatal("scout missing from agents")
	}
	foundEvent := false
	for _, ev := range sv.Events {
		if ev.Kind == "" || ev.Time == "" {
			t.Fatalf("event view = %+v", ev)
		}
		if ev.Code == "EGRESS_DENY" || ev.Verdict == "blocked" {
			foundEvent = true
		}
	}
	if !foundEvent {
		t.Fatalf("expected blocked event in %+v", sv.Events)
	}

	// Reachability is a dry run: the state file bytes must not change.
	before, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	resp, data = doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/reach", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("reach status = %d body=%s", resp.StatusCode, data)
	}
	rv := decodeBody[ReachView](t, data)
	if rv.GeneratedAt == "" || len(rv.Agents) != len(sv.Agents) {
		t.Fatalf("reach header agents=%d want %d", len(rv.Agents), len(sv.Agents))
	}
	afterBytes, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, afterBytes) {
		t.Fatal("GET /reach mutated the state file")
	}
	var scout *ReachAgent
	for i := range rv.Agents {
		ra := &rv.Agents[i]
		if ra.Total != len(ra.Targets) || ra.Total != len(sv.Tools)+len(sv.Agents)-1 {
			t.Fatalf("agent %s total=%d targets=%d", ra.Agent, ra.Total, len(ra.Targets))
		}
		reachable := 0
		for _, tg := range ra.Targets {
			if tg.Kind != "tool" && tg.Kind != "agent" {
				t.Fatalf("bad target kind %q", tg.Kind)
			}
			if tg.Kind == "agent" && tg.Target == ra.Agent {
				t.Fatalf("agent %s probed its own inbox", ra.Agent)
			}
			if tg.Verdict == "delivered" {
				reachable++
			}
			if tg.Target == "" || tg.FQDN == "" || tg.Lan == "" || tg.Site == "" || tg.Code == "" {
				t.Fatalf("incomplete target %+v", tg)
			}
		}
		if reachable != ra.Reachable {
			t.Fatalf("agent %s reachable=%d delivered=%d", ra.Agent, ra.Reachable, reachable)
		}
		if ra.Agent == "scout" {
			scout = ra
		}
	}
	if scout == nil {
		t.Fatal("scout missing from reach")
	}
	var sawAllowed, sawDenied bool
	for _, tg := range scout.Targets {
		if tg.Kind == "tool" && tg.Target == "web.search" && tg.Verdict == "delivered" && tg.EgressRule != "" {
			sawAllowed = true
		}
		if tg.Kind == "tool" && tg.Target == "shell.exec" && tg.Verdict == "blocked" && tg.Code == "EGRESS_DENY" {
			sawDenied = true
		}
	}
	if !sawAllowed || !sawDenied {
		t.Fatalf("scout reach missing expected targets: allowed=%v denied=%v targets=%+v", sawAllowed, sawDenied, scout.Targets)
	}

	// Corrupt and unsupported state files produce actionable 503 errors.
	if err := os.WriteFile(statePath, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	resp, data = doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/state", nil, nil)
	expectError(t, resp, data, http.StatusServiceUnavailable, "state_unavailable", "rodent reset")
	resp, data = doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/reach", nil, nil)
	expectError(t, resp, data, http.StatusServiceUnavailable, "state_unavailable", "rodent reset")
	if err := os.WriteFile(statePath, []byte(`{"version":99}`), 0o644); err != nil {
		t.Fatal(err)
	}
	resp, data = doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/state", nil, nil)
	expectError(t, resp, data, http.StatusServiceUnavailable, "state_unavailable", "unsupported version")
}

func TestNewRegistryValidation(t *testing.T) {
	isolateKeys(t)
	if _, err := New(Options{ScenarioRoot: filepath.Join(t.TempDir(), "missing")}); err == nil || !strings.Contains(err.Error(), "scenario registry") {
		t.Fatalf("missing registry error = %v", err)
	}

	root := t.TempDir()
	writeJSONFile(t, filepath.Join(root, "scenarios.json"), map[string]any{
		"scenarios": []any{map[string]any{
			"id": "escape", "title": "Escape", "blurb": "x", "lesson": "x", "config": "../outside.json",
		}},
	})
	if _, err := New(Options{ScenarioRoot: root, StatePath: filepath.Join(t.TempDir(), "state.json"), TranscriptDir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "stay inside") {
		t.Fatalf("path escape error = %v", err)
	}

	root2 := t.TempDir()
	validCfg := scenarioConfig("scout", "task", modelConfig("https://opencode.ai/inference/go/openai/v1", nil), nil, nil)
	writeJSONFile(t, filepath.Join(root2, "a.json"), validCfg)
	writeJSONFile(t, filepath.Join(root2, "b.json"), validCfg)
	writeJSONFile(t, filepath.Join(root2, "scenarios.json"), map[string]any{
		"scenarios": []any{
			map[string]any{"id": "dup", "title": "A", "blurb": "x", "lesson": "x", "config": "a.json"},
			map[string]any{"id": "dup", "title": "B", "blurb": "x", "lesson": "x", "config": "b.json"},
		},
	})
	if _, err := New(Options{ScenarioRoot: root2, StatePath: filepath.Join(t.TempDir(), "state.json"), TranscriptDir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "duplicated") {
		t.Fatalf("duplicate error = %v", err)
	}

	root3 := t.TempDir()
	writeJSONFile(t, filepath.Join(root3, "scenarios.json"), map[string]any{
		"scenarios": []any{
			map[string]any{"id": "BAD ID", "title": "A", "blurb": "x", "lesson": "x", "config": "a.json"},
		},
	})
	if _, err := New(Options{ScenarioRoot: root3, StatePath: filepath.Join(t.TempDir(), "state.json"), TranscriptDir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "invalid id") {
		t.Fatalf("invalid id error = %v", err)
	}

	// A transcript with no run_end reconstructs as interrupted.
	root4 := writeScenarioRoot(t, "")
	sock := filepath.Join(t.TempDir(), "missing.sock")
	transcript := t.TempDir()
	id := "20261217-120000-deadbeef"
	lines := strings.Join([]string{
		`{"type":"run_start","time":"2026-12-17T12:00:00Z","agent":"scout","model":"demo-scripted","base_url":"demo://scripted","task":"old task","labels":{"scenario_id":"demo-scenario","scenario_title":"Scout · Demo checks","mode":"demo"}}`,
		`{"type":"model_response","time":"2026-12-17T12:00:01Z","turn":1,"content":"partial","tool_calls":[]}`,
		`not json at all`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(transcript, id+".jsonl"), []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	_, ts, client := newTestPlayground(t, root4, sock, filepath.Join(t.TempDir(), "state.json"), transcript, "test-version")
	resp, data := doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/runs/"+id, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("interrupted run status = %d body=%s", resp.StatusCode, data)
	}
	view := decodeBody[struct {
		Run RunView `json:"run"`
	}](t, data).Run
	if view.Status != "interrupted" || view.Mode != "demo" || view.Provider != "demo" ||
		view.Agent != "scout" || view.Task != "old task" || view.EndedAt != nil ||
		view.Summary != nil || view.LastEventSeq != 2 || view.Error == "" {
		t.Fatalf("interrupted view = %+v", view)
	}
	resp, data = doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/runs", nil, nil)
	listed := decodeBody[struct {
		Runs []RunView `json:"runs"`
	}](t, data)
	if resp.StatusCode != http.StatusOK || len(listed.Runs) != 1 || listed.Runs[0].Status != "interrupted" {
		t.Fatalf("interrupted list = %+v", listed)
	}

	// Corrupt transcripts are skipped in history and 404 through the API.
	badID := "20261217-120001-badc0ffe"
	if err := os.WriteFile(filepath.Join(transcript, badID+".jsonl"), []byte("garbage\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	resp, data = doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/runs/"+badID, nil, nil)
	expectError(t, resp, data, http.StatusNotFound, "run_not_found", badID)
	resp, data = doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/runs", nil, nil)
	listed = decodeBody[struct {
		Runs []RunView `json:"runs"`
	}](t, data)
	if resp.StatusCode != http.StatusOK || len(listed.Runs) != 1 || listed.Runs[0].RunID != id {
		t.Fatalf("history with corrupt transcript = %+v", listed.Runs)
	}
}

func TestRunEventInputErrorAndToolErrorShapes(t *testing.T) {
	// A quick format check of event helpers used by the UI: unknown tools emit
	// tool_error records with no policy decision.
	isolateKeys(t)
	root := t.TempDir()
	configDir := filepath.Join(root, "configs")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	turns := []any{
		toolTurn("bad1", "missing_tool", `{"input":"x"}`),
		finalTurn("Handled missing tool."),
	}
	cfg := scenarioConfig("scout", "Try an unknown tool.", modelConfig("https://opencode.ai/inference/go/openai/v1", turns), nil, turns)
	writeJSONFile(t, filepath.Join(configDir, "bad.json"), cfg)
	writeJSONFile(t, filepath.Join(root, "scenarios.json"), map[string]any{
		"scenarios": []any{map[string]any{
			"id": "bad-tool", "title": "Bad tool", "blurb": "x", "lesson": "x", "config": "configs/bad.json",
		}},
	})
	sock, state := startTestDaemon(t)
	_, ts, client := newTestPlayground(t, root, sock, state, t.TempDir(), "test-version")
	resp, data := doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/runs",
		map[string]any{"scenario_id": "bad-tool"}, nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("start status = %d body=%s", resp.StatusCode, data)
	}
	runID := decodeBody[struct {
		Run RunView `json:"run"`
	}](t, data).Run.RunID
	view, events := waitRunTerminal(t, client, ts.URL, runID)
	if view.Status != "completed" || view.Summary == nil || view.Summary.ToolErrors != 1 || view.Summary.AllowedCalls != 0 {
		t.Fatalf("bad tool view = %+v summary=%+v", view, view.Summary)
	}
	sawToolError := false
	for _, ev := range events {
		switch ev.Type {
		case "tool_error":
			te := dataAs[struct {
				ToolCallID string `json:"tool_call_id"`
				Tool       string `json:"tool"`
				Error      string `json:"error"`
				Message    string `json:"message"`
			}](t, ev)
			if te.ToolCallID != "bad1" || te.Tool != "missing_tool" || te.Error != "unknown_tool" || te.Message == "" {
				t.Fatalf("tool_error = %+v", te)
			}
			sawToolError = true
		case "policy_decision":
			t.Fatal("unknown tool must not reach policy_decision")
		}
	}
	if !sawToolError {
		t.Fatalf("missing tool_error event: %+v", events)
	}
}

func TestRepoScenariosRegistryLoads(t *testing.T) {
	isolateKeys(t)
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	srv, err := New(Options{
		Version: "test", ScenarioRoot: filepath.Join(repoRoot, "experiments"),
		StatePath: filepath.Join(t.TempDir(), "state.json"), TranscriptDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("load repo experiments/scenarios.json: %v", err)
	}
	if len(srv.scenarios) != 4 {
		t.Fatalf("scenario count = %d, want 4", len(srv.scenarios))
	}
	want := map[string]bool{"scout-research": false, "builder-workspace": false, "reviewer-guardrail": false, "oncall-wan": false}
	for i := range srv.scenarios {
		sc := srv.scenarios[i].Scenario
		if _, ok := want[sc.ID]; !ok {
			t.Fatalf("unexpected scenario %q", sc.ID)
		}
		want[sc.ID] = true
		if sc.Title == "" || sc.Blurb == "" || sc.Lesson == "" || sc.Agent == "" || sc.Task == "" {
			t.Fatalf("incomplete scenario %+v", sc)
		}
		if !sc.DemoAvailable || sc.DemoTurns == 0 || !sc.NeedsKey || sc.Provider != "openai" {
			t.Fatalf("scenario %s demo/key metadata = %+v", sc.ID, sc)
		}
		if len(sc.Tools) == 0 || len(sc.Expected) == 0 || sc.Limits.MaxTurns == 0 || sc.Limits.MaxWallSeconds == 0 {
			t.Fatalf("scenario %s tools/expected/limits = %+v", sc.ID, sc)
		}
	}
	for id, seen := range want {
		if !seen {
			t.Fatalf("missing scenario %q", id)
		}
	}
}
