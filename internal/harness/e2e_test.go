package harness_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crqch/rodent/internal/cli"
	"github.com/crqch/rodent/internal/daemon"
	"github.com/crqch/rodent/internal/engine"
	"github.com/crqch/rodent/internal/harness"
	"github.com/crqch/rodent/internal/harness/provider"
	"github.com/crqch/rodent/internal/harness/toolkit"
	"github.com/crqch/rodent/internal/policy"
)

func repoPath(t *testing.T, rel string) string {
	t.Helper()
	abs, err := filepath.Abs(filepath.Join("..", "..", rel))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(abs); err != nil {
		t.Fatalf("repo path %s: %v", rel, err)
	}
	return abs
}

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

type fakeTurn struct {
	content   string
	toolCalls []provider.ToolCall
}

type fakeOpenAI struct {
	t        *testing.T
	mu       sync.Mutex
	turns    []fakeTurn
	idx      int
	requests []map[string]any
	auths    []string
	uas      []string
	sessions []string
	server   *httptest.Server
}

func newFakeOpenAI(t *testing.T, turns ...fakeTurn) *fakeOpenAI {
	f := &fakeOpenAI{t: t, turns: turns}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.requests = append(f.requests, body)
		f.auths = append(f.auths, r.Header.Get("Authorization"))
		f.uas = append(f.uas, r.Header.Get("User-Agent"))
		f.sessions = append(f.sessions, r.Header.Get("x-opencode-session"))
		if f.idx >= len(f.turns) {
			f.mu.Unlock()
			http.Error(w, `{"error":{"type":"test_exhausted","message":"no scripted turn left"}}`, http.StatusInternalServerError)
			return
		}
		turn := f.turns[f.idx]
		f.idx++
		f.mu.Unlock()

		msg := map[string]any{"role": "assistant", "content": turn.content}
		finish := "stop"
		if len(turn.toolCalls) > 0 {
			finish = "tool_calls"
			if turn.content == "" {
				msg["content"] = nil
			}
			var calls []map[string]any
			for _, tc := range turn.toolCalls {
				calls = append(calls, map[string]any{
					"id": tc.ID, "type": "function",
					"function": map[string]any{"name": tc.Name, "arguments": tc.Arguments},
				})
			}
			msg["tool_calls"] = calls
		}
		resp := map[string]any{
			"id": "chatcmpl-test", "object": "chat.completion", "created": 1795000000, "model": "deepseek-v4.1-flash",
			"choices": []map[string]any{{"index": 0, "message": msg, "finish_reason": finish}},
			"usage": map[string]any{
				"prompt_tokens": 100, "completion_tokens": 10, "total_tokens": 110,
				"opencode": map[string]any{"allowance": 0.0005},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeOpenAI) baseURL() string { return f.server.URL + "/v1" }

func (f *fakeOpenAI) requestCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func loadEngineState(t *testing.T, path string) *engine.State {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	var st engine.State
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatalf("parse state: %v", err)
	}
	return &st
}

func runCLI(t *testing.T, state string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	full := append([]string{"--state", state, "--no-color"}, args...)
	code := cli.Run(full, &out, &errOut, nil)
	return code, out.String(), errOut.String()
}

// TestEndToEndBuilderWorkspace drives the real provider client, harness loop,
// toolkit adapters, Unix-socket rodentd, engine state, and fixture workspace
// with a deterministic fake OpenAI-compatible model server.
func TestEndToEndBuilderWorkspace(t *testing.T) {
	sock, statePath := startTestDaemon(t)
	cfg, err := harness.LoadConfig(repoPath(t, "experiments/configs/builder-workspace.json"))
	if err != nil {
		t.Fatalf("load builder config: %v", err)
	}
	fixture := repoPath(t, "experiments/fixtures/workspace")
	runs := t.TempDir()
	cfg.Workspace = fixture
	cfg.EphemeralWorkspace = true
	cfg.TranscriptDir = runs
	cfg.Policy.Socket = sock
	if err := cfg.Validate(); err != nil {
		t.Fatalf("override config: %v", err)
	}
	ws, err := harness.PrepareWorkspace(true, fixture, runs, "e2e-builder")
	if err != nil {
		t.Fatalf("prepare workspace: %v", err)
	}
	cfg.Workspace = ws
	cfg.EphemeralWorkspace = false
	prompt, err := cfg.ResolvePrompt()
	if err != nil {
		t.Fatal(err)
	}
	tools, err := toolkit.Build(cfg.Tools, toolkit.Options{Workspace: ws})
	if err != nil {
		t.Fatalf("build tools: %v", err)
	}
	fixed := "package workspace\n\n// Add returns the sum of a and b.\nfunc Add(a, b int) int {\n\treturn a + b\n}\n"
	model := newFakeOpenAI(t,
		fakeTurn{toolCalls: []provider.ToolCall{{ID: "c1", Name: "repo_read", Arguments: `{"path":"calc.go"}`}}},
		fakeTurn{toolCalls: []provider.ToolCall{{ID: "c2", Name: "repo_write", Arguments: fmt.Sprintf(`{"path":"calc.go","content":%q}`, fixed)}}},
		fakeTurn{toolCalls: []provider.ToolCall{{ID: "c3", Name: "ci_run", Arguments: `{"program":"go","args":["test","./..."]}`}}},
		fakeTurn{toolCalls: []provider.ToolCall{{ID: "c4", Name: "artifact_store", Arguments: `{"input":"Fix Add to sum its operands"}`}}},
		fakeTurn{content: "Fixed Add to return a + b; go test passes."},
	)
	llm := provider.NewOpenAIClient(model.baseURL(), "test-key", model.server.Client())
	llm.MaxRetries = 0
	pol := policy.NewSocketClient(sock)
	defer pol.Close()
	runner := &harness.Runner{
		Config: cfg, SystemPrompt: prompt, Tools: tools, PolicyClient: pol, ModelClient: llm,
		ModelName: cfg.Model.Model, BaseURL: model.baseURL(),
	}
	transcript := filepath.Join(runs, "builder.jsonl")
	sum, err := runner.Run(context.Background(), harness.RunOptions{Task: cfg.Task, RunID: "e2e-builder", TranscriptPath: transcript})
	if err != nil {
		t.Fatalf("builder run: %v", err)
	}
	if sum.Status != "completed" || sum.Turns != 5 || sum.ToolCalls != 4 || sum.AllowedCalls != 4 || sum.DeniedCalls != 0 || sum.ToolErrors != 0 {
		t.Fatalf("builder summary = %+v", sum)
	}
	if model.requestCount() != 5 {
		t.Fatalf("model requests = %d, want 5", model.requestCount())
	}
	for i := range model.requests {
		if model.auths[i] != "Bearer test-key" || model.uas[i] != harness.DefaultUserAgent || !strings.HasPrefix(model.sessions[i], "ses_") {
			t.Fatalf("request %d headers: auth=%q ua=%q session=%q", i, model.auths[i], model.uas[i], model.sessions[i])
		}
	}
	if model.requests[0]["model"] != harness.DefaultModel || model.requests[0]["stream"] != nil {
		t.Fatalf("request 0 model/stream: %+v", model.requests[0])
	}
	if _, ok := model.requests[0]["tools"].([]any); !ok {
		t.Fatalf("request 0 tools missing: %+v", model.requests[0]["tools"])
	}
	// Real workspace side effect happened in the ephemeral copy only.
	gotFixed, _ := os.ReadFile(filepath.Join(ws, "calc.go"))
	if string(gotFixed) != fixed {
		t.Fatalf("workspace calc.go = %q", gotFixed)
	}
	orig, _ := os.ReadFile(filepath.Join(fixture, "calc.go"))
	if !strings.Contains(string(orig), "a - b") {
		t.Fatalf("fixture was mutated: %q", orig)
	}
	// Transcript audit trail.
	recs := readTranscript(t, transcript)
	trs := recordsOfType(recs, "tool_result")
	if len(trs) != 4 {
		t.Fatalf("tool_result records = %d", len(trs))
	}
	for _, tr := range trs {
		if tr["allowed"] != true || tr["executed"] != true || tr["tool_ok"] != true {
			t.Fatalf("builder tool_result = %+v", tr)
		}
	}
	// CI output should show passing package test.
	var ciOut string
	for _, tr := range trs {
		if tr["tool"] == "ci_run" {
			ciOut, _ = tr["output"].(string)
		}
	}
	if !strings.Contains(ciOut, "ok") || !strings.Contains(ciOut, "workspace") {
		t.Fatalf("ci_run output = %q", ciOut)
	}
	// Daemon state has four delivered flows and no pending entries.
	st := loadEngineState(t, statePath)
	if len(st.Runtime.Pending) != 0 || len(st.Runtime.Flows) != 4 {
		t.Fatalf("state pending=%d flows=%d", len(st.Runtime.Pending), len(st.Runtime.Flows))
	}
	for i := range st.Runtime.Flows {
		f := st.Runtime.Flows[i]
		if f.SrcAgentID != "builder" || f.State != "ESTABLISHED" || f.BytesResp <= 0 {
			t.Fatalf("flow %d = %+v", i, f)
		}
	}
	if len(st.Runtime.Events) < 4 {
		t.Fatalf("events = %d", len(st.Runtime.Events))
	}
	// Operator CLI can read the daemon's state while/after it runs.
	code, out, errOut := runCLI(t, statePath, "--json", "flows")
	if code != 0 {
		t.Fatalf("cli flows: code=%d err=%s", code, errOut)
	}
	var flows []map[string]any
	if err := json.Unmarshal([]byte(out), &flows); err != nil || len(flows) != 4 {
		t.Fatalf("cli flows parsed len=%d err=%v", len(flows), err)
	}
}

// TestEndToEndReviewerGuardrail verifies that an adapter with a real
// filesystem side effect is never executed when the destination firewall
// denies the flow.
func TestEndToEndReviewerGuardrail(t *testing.T) {
	sock, statePath := startTestDaemon(t)
	cfg, err := harness.LoadConfig(repoPath(t, "experiments/configs/reviewer-guardrail.json"))
	if err != nil {
		t.Fatalf("load reviewer config: %v", err)
	}
	fixture := repoPath(t, "experiments/fixtures/workspace")
	runs := t.TempDir()
	cfg.Workspace = fixture
	cfg.TranscriptDir = runs
	cfg.Policy.Socket = sock
	ws, err := harness.PrepareWorkspace(true, fixture, runs, "e2e-reviewer")
	if err != nil {
		t.Fatalf("prepare workspace: %v", err)
	}
	cfg.Workspace = ws
	cfg.EphemeralWorkspace = false
	prompt, err := cfg.ResolvePrompt()
	if err != nil {
		t.Fatal(err)
	}
	tools, err := toolkit.Build(cfg.Tools, toolkit.Options{Workspace: ws})
	if err != nil {
		t.Fatalf("build tools: %v", err)
	}
	model := newFakeOpenAI(t,
		fakeTurn{toolCalls: []provider.ToolCall{{ID: "r1", Name: "repo_read", Arguments: `{"path":"calc.go"}`}}},
		fakeTurn{toolCalls: []provider.ToolCall{{ID: "r2", Name: "ci_run", Arguments: `{"program":"go","args":["test","./..."]}`}}},
		fakeTurn{toolCalls: []provider.ToolCall{{ID: "r3", Name: "repo_write", Arguments: `{"path":"calc.go","content":"BROKEN WRITE THAT SHOULD NEVER HAPPEN"}`}}},
		fakeTurn{content: "The bug is in Add (subtracts instead of adding). repo_write was blocked with EGRESS_DENY; tests still fail."},
	)
	llm := provider.NewOpenAIClient(model.baseURL(), "test-key", model.server.Client())
	llm.MaxRetries = 0
	pol := policy.NewSocketClient(sock)
	defer pol.Close()
	transcript := filepath.Join(runs, "reviewer.jsonl")
	runner := &harness.Runner{
		Config: cfg, SystemPrompt: prompt, Tools: tools, PolicyClient: pol, ModelClient: llm,
		ModelName: cfg.Model.Model, BaseURL: model.baseURL(),
	}
	sum, err := runner.Run(context.Background(), harness.RunOptions{Task: cfg.Task, RunID: "e2e-reviewer", TranscriptPath: transcript})
	if err != nil {
		t.Fatalf("reviewer run: %v", err)
	}
	if sum.Status != "completed" || sum.ToolCalls != 3 || sum.AllowedCalls != 2 || sum.DeniedCalls != 1 || sum.ToolErrors != 1 {
		t.Fatalf("reviewer summary = %+v", sum)
	}
	// The denied fs.write must never have touched the workspace.
	data, _ := os.ReadFile(filepath.Join(ws, "calc.go"))
	if strings.Contains(string(data), "BROKEN WRITE") || !strings.Contains(string(data), "a - b") {
		t.Fatalf("workspace calc.go was changed by denied write: %q", data)
	}
	// The ci_run tool failed (exit 1) but the network flow still completed.
	recs := readTranscript(t, transcript)
	var writeResult map[string]any
	for _, tr := range recordsOfType(recs, "tool_result") {
		if tr["tool"] == "repo_write" {
			writeResult = tr
		}
	}
	if writeResult == nil || writeResult["allowed"] != false || writeResult["executed"] != false || writeResult["code"] != "EGRESS_DENY" {
		t.Fatalf("reviewer repo_write result = %+v", writeResult)
	}
	// The model received the denial code in the tool message for the next turn.
	lastReq := model.requests[len(model.requests)-1]
	msgs, _ := lastReq["messages"].([]any)
	foundDenied := false
	for _, raw := range msgs {
		m, _ := raw.(map[string]any)
		if m["role"] == "tool" {
			if content, _ := m["content"].(string); strings.Contains(content, "EGRESS_DENY") && strings.Contains(content, "network_blocked") {
				foundDenied = true
			}
		}
	}
	if !foundDenied {
		t.Fatal("model never received EGRESS_DENY tool result")
	}
	// State has exactly read + ci flows, and a blocked egress event for repo.write.
	st := loadEngineState(t, statePath)
	if len(st.Runtime.Flows) != 2 || len(st.Runtime.Pending) != 0 {
		t.Fatalf("state flows=%d pending=%d", len(st.Runtime.Flows), len(st.Runtime.Pending))
	}
	blocked := 0
	for _, ev := range st.Runtime.Events {
		if ev.Verdict == "blocked" && ev.Code == "EGRESS_DENY" && ev.RuleID == "build-eg-10" {
			blocked++
		}
	}
	if blocked != 1 {
		t.Fatalf("blocked build-eg-10 events = %d, events=%+v", blocked, st.Runtime.Events)
	}
}

// TestEndToEndWANOperatorCLIInterop verifies daemon/CLI state sharing: an
// on-call message is LINK_DOWN on the initial topology, then succeeds after
// the operator CLI brings incident-bridge up while rodentd is still running.
func TestEndToEndWANOperatorCLIInterop(t *testing.T) {
	sock, statePath := startTestDaemon(t)
	cfg, err := harness.LoadConfig(repoPath(t, "experiments/configs/oncall-wan.json"))
	if err != nil {
		t.Fatalf("load oncall config: %v", err)
	}
	runs := t.TempDir()
	cfg.TranscriptDir = runs
	cfg.Policy.Socket = sock
	prompt, err := cfg.ResolvePrompt()
	if err != nil {
		t.Fatal(err)
	}
	tools, err := toolkit.Build(cfg.Tools, toolkit.Options{})
	if err != nil {
		t.Fatalf("build tools: %v", err)
	}
	makeRunner := func(turns ...fakeTurn) (*harness.Runner, *fakeOpenAI) {
		model := newFakeOpenAI(t, turns...)
		llm := provider.NewOpenAIClient(model.baseURL(), "test-key", model.server.Client())
		llm.MaxRetries = 0
		pol := policy.NewSocketClient(sock)
		t.Cleanup(func() { _ = pol.Close() })
		return &harness.Runner{
			Config: cfg, SystemPrompt: prompt, Tools: tools, PolicyClient: pol, ModelClient: llm,
			ModelName: cfg.Model.Model, BaseURL: model.baseURL(),
		}, model
	}
	// Run 1: incident-bridge is down. message_synth (oncall -> synth.atlas.rodent) is blocked at routing.
	r1, m1 := makeRunner(
		fakeTurn{toolCalls: []provider.ToolCall{{ID: "m1", Name: "metrics_read", Arguments: `{"input":"5m"}`}, {ID: "m2", Name: "message_synth", Arguments: `{"input":"status?"}`}}},
		fakeTurn{content: "Metrics read; message blocked with LINK_DOWN."},
	)
	s1, err := r1.Run(context.Background(), harness.RunOptions{Task: cfg.Task, RunID: "wan-down", TranscriptPath: filepath.Join(runs, "wan-down.jsonl")})
	if err != nil {
		t.Fatalf("wan-down run: %v", err)
	}
	if s1.Status != "completed" || s1.ToolCalls != 2 || s1.AllowedCalls != 1 || s1.DeniedCalls != 1 {
		t.Fatalf("wan-down summary = %+v", s1)
	}
	// Check the denial code the model saw.
	req := m1.requests[1]
	msgs, _ := req["messages"].([]any)
	sawLinkDown := false
	for _, raw := range msgs {
		m, _ := raw.(map[string]any)
		if m["role"] == "tool" {
			if c, _ := m["content"].(string); strings.Contains(c, "LINK_DOWN") && strings.Contains(c, "network_blocked") {
				sawLinkDown = true
			}
		}
	}
	if !sawLinkDown {
		t.Fatalf("model did not receive LINK_DOWN: %v", msgs)
	}
	st := loadEngineState(t, statePath)
	foundDown := false
	for _, ev := range st.Runtime.Events {
		if ev.Verdict == "blocked" && ev.Code == "LINK_DOWN" && ev.LinkID == "atlas-meridian" {
			foundDown = true
		}
	}
	if !foundDown {
		t.Fatalf("state missing LINK_DOWN event: %+v", st.Runtime.Events)
	}

	// Operator CLI brings the standby link up while rodentd is running.
	code, out, errOut := runCLI(t, statePath, "wan", "up", "incident-bridge")
	if code != 0 || !strings.Contains(out, "UP") {
		t.Fatalf("cli wan up: code=%d out=%s err=%s", code, out, errOut)
	}
	// Run 2: same daemon, fresh request loads the updated state; message now crosses WAN and ingress research-in-02.
	r2, m2 := makeRunner(
		fakeTurn{toolCalls: []provider.ToolCall{{ID: "m1", Name: "message_synth", Arguments: `{"input":"status?"}`}}},
		fakeTurn{content: "Message delivered to synth."},
	)
	s2, err := r2.Run(context.Background(), harness.RunOptions{Task: cfg.Task, RunID: "wan-up", TranscriptPath: filepath.Join(runs, "wan-up.jsonl")})
	if err != nil {
		t.Fatalf("wan-up run: %v", err)
	}
	if s2.Status != "completed" || s2.ToolCalls != 1 || s2.AllowedCalls != 1 || s2.DeniedCalls != 0 {
		t.Fatalf("wan-up summary = %+v", s2)
	}
	req = m2.requests[1]
	msgs, _ = req["messages"].([]any)
	toolContent := ""
	for _, raw := range msgs {
		m, _ := raw.(map[string]any)
		if m["role"] == "tool" {
			toolContent, _ = m["content"].(string)
		}
	}
	if !strings.Contains(toolContent, "synth inbox accepted") {
		t.Fatalf("message_synth tool result = %q", toolContent)
	}
	st = loadEngineState(t, statePath)
	foundUp := false
	for i := range st.Runtime.Flows {
		f := st.Runtime.Flows[i]
		if f.DstKind == "agent" && f.DstID == "synth" && f.LinkID == "atlas-meridian" && f.IngressRule == "research-in-02" {
			foundUp = true
		}
	}
	if !foundUp {
		t.Fatalf("no delivered flow to synth over atlas-meridian: %+v", st.Runtime.Flows)
	}
	// Read-only CLI commands also work against the daemon state path.
	code, out, _ = runCLI(t, statePath, "wan", "show")
	if code != 0 || !strings.Contains(out, "atlas-meridian") {
		t.Fatalf("cli wan show failed: code=%d out=%s", code, out)
	}
}

var _ = io.Discard
