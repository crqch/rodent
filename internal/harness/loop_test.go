package harness_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crqch/rodent/internal/engine"
	"github.com/crqch/rodent/internal/harness"
	"github.com/crqch/rodent/internal/harness/provider"
	"github.com/crqch/rodent/internal/harness/toolkit"
	"github.com/crqch/rodent/internal/policy"
)

type scriptedProvider struct {
	turns    []*provider.ChatResponse
	errAt    map[int]error
	requests []provider.ChatRequest
}

func (p *scriptedProvider) Chat(ctx context.Context, req provider.ChatRequest) (*provider.ChatResponse, error) {
	p.requests = append(p.requests, req)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	i := len(p.requests) - 1
	if err, ok := p.errAt[i]; ok {
		return nil, err
	}
	if i >= len(p.turns) {
		return nil, fmt.Errorf("scripted provider: no response for request %d", i)
	}
	return p.turns[i], nil
}

type fakePolicy struct {
	authFn   func(context.Context, policy.AuthorizeRequest) (*policy.AuthorizeResponse, error)
	compFn   func(context.Context, policy.CompleteRequest) (*policy.CompleteResponse, error)
	authReqs []policy.AuthorizeRequest
	compReqs []policy.CompleteRequest
}

func (f *fakePolicy) Authorize(ctx context.Context, req policy.AuthorizeRequest) (*policy.AuthorizeResponse, error) {
	f.authReqs = append(f.authReqs, req)
	if f.authFn != nil {
		return f.authFn(ctx, req)
	}
	flowID := fmt.Sprintf("fl-%06d", len(f.authReqs))
	return &policy.AuthorizeResponse{
		Allowed: true, FlowID: flowID, Verdict: "authorized", Code: "AUTHORIZED",
		Trace: &engine.Trace{FlowID: flowID, Verdict: "authorized", Code: "AUTHORIZED", EgressRuleID: "test-eg-01",
			Src: engine.Endpoint{ID: req.Agent}, Dst: engine.Endpoint{Name: req.Target}},
	}, nil
}

func (f *fakePolicy) Complete(ctx context.Context, req policy.CompleteRequest) (*policy.CompleteResponse, error) {
	f.compReqs = append(f.compReqs, req)
	if f.compFn != nil {
		return f.compFn(ctx, req)
	}
	return &policy.CompleteResponse{Trace: &engine.Trace{
		FlowID: req.FlowID, Verdict: "delivered", Code: "DELIVERED", Response: req.Response, BytesResp: req.BytesResp,
	}}, nil
}
func (f *fakePolicy) Close() error { return nil }

func textTurn(content string, allowance float64) *provider.ChatResponse {
	return &provider.ChatResponse{
		Message: provider.Message{Role: "assistant", Content: content}, FinishReason: "stop",
		Usage: provider.Usage{PromptTokens: 100, CompletionTokens: 10, TotalTokens: 110, Allowance: allowance, HasAllowance: allowance != 0},
	}
}

func toolTurn(calls ...provider.ToolCall) *provider.ChatResponse {
	return &provider.ChatResponse{
		Message: provider.Message{Role: "assistant", ToolCalls: calls}, FinishReason: "tool_calls",
		Usage: provider.Usage{PromptTokens: 100, CompletionTokens: 10, TotalTokens: 110},
	}
}

func baseConfig(workspace string, tools []toolkit.Spec) *harness.Config {
	cfg := &harness.Config{
		Agent: "scout", SystemPrompt: "test system prompt", Task: "test task",
		Tools: tools, TranscriptDir: filepath.Join(workspace, "runs"), Workspace: workspace,
	}
	cfg.Model = harness.ModelConfig{BaseURL: harness.DefaultBaseURL, Model: harness.DefaultModel, APIKeyEnv: harness.DefaultAPIKeyEnv}
	if err := cfg.ApplyDefaults(); err != nil {
		panic(err)
	}
	cfg.Limits = harness.LimitsConfig{MaxTurns: 6, MaxToolCalls: 10, MaxWallSeconds: 60}
	return cfg
}

func newTestRunner(t *testing.T, cfg *harness.Config, model provider.Client, pol policy.Client) *harness.Runner {
	t.Helper()
	tools, err := toolkit.Build(cfg.Tools, toolkit.Options{Workspace: cfg.Workspace})
	if err != nil {
		t.Fatalf("build toolkit: %v", err)
	}
	return &harness.Runner{
		Config: cfg, SystemPrompt: cfg.SystemPrompt, Tools: tools,
		PolicyClient: pol, ModelClient: model, ModelName: cfg.Model.Model, BaseURL: cfg.Model.BaseURL,
		Now: func() time.Time { return time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC) },
	}
}

func readTranscript(t *testing.T, path string) []map[string]any {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open transcript: %v", err)
	}
	defer f.Close()
	var out []map[string]any
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var rec map[string]any
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			t.Fatalf("bad transcript line %q: %v", sc.Text(), err)
		}
		out = append(out, rec)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func recordsOfType(recs []map[string]any, kind string) []map[string]any {
	var out []map[string]any
	for _, r := range recs {
		if r["type"] == kind {
			out = append(out, r)
		}
	}
	return out
}

func TestRunAllowedToolThenFinal(t *testing.T) {
	ws := t.TempDir()
	specs := []toolkit.Spec{{Name: "web_search", Service: "web.search.atlas.rodent", Adapter: "synthetic", Description: "search", Reply: "results for {input}"}}
	cfg := baseConfig(ws, specs)
	prog := &scriptedProvider{turns: []*provider.ChatResponse{
		toolTurn(provider.ToolCall{ID: "c1", Name: "web_search", Arguments: `{"input":"rust async"}`}),
		textTurn("All done.", 0.02),
	}}
	pol := &fakePolicy{}
	// Make the first model response carry an allowance too.
	prog.turns[0].Usage.Allowance, prog.turns[0].Usage.HasAllowance = 0.01, true
	runner := newTestRunner(t, cfg, prog, pol)
	transcript := filepath.Join(ws, "run.jsonl")
	sum, err := runner.Run(context.Background(), harness.RunOptions{RunID: "run-1", TranscriptPath: transcript})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if sum.Status != "completed" || sum.FinalMessage != "All done." || sum.Turns != 2 || sum.ToolCalls != 1 || sum.AllowedCalls != 1 || sum.DeniedCalls != 0 || sum.ToolErrors != 0 {
		t.Fatalf("summary = %+v", sum)
	}
	if sum.TotalTokens != 220 || sum.PromptTokens != 200 || sum.CompletionTokens != 20 || sum.AllowanceUSD < 0.0299 || sum.AllowanceUSD > 0.0301 {
		t.Fatalf("usage summary = %+v", sum)
	}
	if len(pol.authReqs) != 1 || len(pol.compReqs) != 1 {
		t.Fatalf("policy calls = %d authorize, %d complete", len(pol.authReqs), len(pol.compReqs))
	}
	ar := pol.authReqs[0]
	if ar.Agent != "scout" || ar.Target != "web.search.atlas.rodent" || ar.Payload != `{"input":"rust async"}` || ar.MaxPayload != harness.DefaultMaxPayload {
		t.Fatalf("authorize request = %+v", ar)
	}
	cr := pol.compReqs[0]
	if cr.FlowID != "fl-000001" || cr.Synthetic || cr.BytesResp == 0 || cr.BytesResp != len(cr.Response) && !strings.Contains(cr.Response, "…") && !strings.Contains(cr.Response, "results") {
		t.Fatalf("complete request = %+v", cr)
	}
	if !strings.Contains(cr.Response, "{") || cr.Summary == "" {
		t.Fatalf("complete response summary/preview = %+v", cr)
	}
	if len(prog.requests) != 2 {
		t.Fatalf("model requests = %d", len(prog.requests))
	}
	req1 := prog.requests[0]
	// baseConfig lives inside a temp dir, so transcript dir was set from ws; here we pass explicit transcript.
	_ = req1
	if req1.SessionID != sum.SessionID || !strings.HasPrefix(req1.SessionID, "ses_") || req1.UserAgent != harness.DefaultUserAgent {
		t.Fatalf("request session/UA = %q / %q", req1.SessionID, req1.UserAgent)
	}
	if len(req1.Tools) != 1 || req1.Tools[0].Name != "web_search" || len(req1.Messages) != 2 || req1.Messages[0].Role != "system" {
		t.Fatalf("request 1 = %+v", req1)
	}
	req2 := prog.requests[1]
	if len(req2.Messages) != 4 || req2.Messages[2].Role != "assistant" || len(req2.Messages[2].ToolCalls) != 1 || req2.Messages[3].Role != "tool" || req2.Messages[3].ToolCallID != "c1" {
		t.Fatalf("request 2 messages = %+v", req2.Messages)
	}
	if !strings.Contains(req2.Messages[3].Content, "results for") || !strings.Contains(req2.Messages[3].Content, "rust async") {
		t.Fatalf("tool message content = %q", req2.Messages[3].Content)
	}

	recs := readTranscript(t, transcript)
	if recs[0]["type"] != "run_start" || recs[len(recs)-1]["type"] != "run_end" {
		t.Fatalf("transcript frame = %v ... %v", recs[0]["type"], recs[len(recs)-1]["type"])
	}
	if len(recordsOfType(recs, "model_response")) != 2 || len(recordsOfType(recs, "policy_decision")) != 1 || len(recordsOfType(recs, "policy_complete")) != 1 || len(recordsOfType(recs, "tool_result")) != 1 {
		t.Fatalf("transcript records = %+v", recs)
	}
	tr := recordsOfType(recs, "tool_result")[0]
	if tr["allowed"] != true || tr["executed"] != true || tr["tool_ok"] != true {
		t.Fatalf("tool_result = %+v", tr)
	}
	end := recs[len(recs)-1]
	if end["status"] != "completed" || end["final_message"] != "All done." {
		t.Fatalf("run_end = %+v", end)
	}
}

func TestRunDeniedToolDoesNotExecute(t *testing.T) {
	for _, detail := range []string{"code", "trace", "none"} {
		t.Run(detail, func(t *testing.T) {
			ws := t.TempDir()
			specs := []toolkit.Spec{{Name: "repo_write", Service: "repo.write.northstar.rodent", Adapter: "fs.write", Description: "write"}}
			cfg := baseConfig(ws, specs)
			cfg.DenialDetail = detail
			prog := &scriptedProvider{turns: []*provider.ChatResponse{
				toolTurn(provider.ToolCall{ID: "w1", Name: "repo_write", Arguments: `{"path":"out.txt","content":"should not exist"}`}),
				textTurn("Write was blocked.", 0),
			}}
			pol := &fakePolicy{authFn: func(ctx context.Context, req policy.AuthorizeRequest) (*policy.AuthorizeResponse, error) {
				return &policy.AuthorizeResponse{
					Allowed: false, FlowID: "fl-000007", Verdict: "blocked", Code: "EGRESS_DENY",
					Trace: &engine.Trace{FlowID: "fl-000007", Verdict: "blocked", Code: "EGRESS_DENY", Path: "test path",
						Steps: []engine.Step{{Layer: "fw", Status: "deny", Title: "DENY build-eg-10"}}},
				}, nil
			}}
			runner := newTestRunner(t, cfg, prog, pol)
			transcript := filepath.Join(t.TempDir(), "denied-"+detail+".jsonl")
			sum, err := runner.Run(context.Background(), harness.RunOptions{TranscriptPath: transcript})
			if err != nil {
				t.Fatalf("run: %v", err)
			}
			if sum.Status != "completed" || sum.ToolCalls != 1 || sum.DeniedCalls != 1 || sum.AllowedCalls != 0 || sum.ToolErrors != 0 {
				t.Fatalf("summary = %+v", sum)
			}
			if _, err := os.Stat(filepath.Join(ws, "out.txt")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("blocked fs.write executed; stat err = %v", err)
			}
			if len(pol.compReqs) != 0 {
				t.Fatalf("Complete was called for a denied flow: %+v", pol.compReqs)
			}
			if len(prog.requests) != 2 {
				t.Fatal("expected second model turn")
			}
			toolMsg := prog.requests[1].Messages[len(prog.requests[1].Messages)-1].Content
			switch detail {
			case "code":
				if !strings.Contains(toolMsg, `"network_blocked"`) || !strings.Contains(toolMsg, "EGRESS_DENY") || strings.Contains(toolMsg, "trace") {
					t.Fatalf("code denial content = %s", toolMsg)
				}
			case "trace":
				if !strings.Contains(toolMsg, `"trace"`) || !strings.Contains(toolMsg, "DENY build-eg-10") {
					t.Fatalf("trace denial content = %s", toolMsg)
				}
			case "none":
				if strings.Contains(toolMsg, "EGRESS_DENY") || !strings.Contains(toolMsg, "network_blocked") {
					t.Fatalf("none denial content = %s", toolMsg)
				}
			}
			recs := readTranscript(t, transcript)
			tr := recordsOfType(recs, "tool_result")[0]
			if tr["allowed"] != false || tr["executed"] != false || tr["code"] != "EGRESS_DENY" {
				t.Fatalf("tool_result = %+v", tr)
			}
			if len(recordsOfType(recs, "policy_complete")) != 0 {
				t.Fatal("policy_complete recorded for denied flow")
			}
		})
	}
}

func TestRunToolErrorStillCompletesAndFeedsError(t *testing.T) {
	ws := t.TempDir()
	specs := []toolkit.Spec{{Name: "repo_read", Service: "repo.read.northstar.rodent", Adapter: "fs.read", Description: "read"}}
	cfg := baseConfig(ws, specs)
	prog := &scriptedProvider{turns: []*provider.ChatResponse{
		toolTurn(provider.ToolCall{ID: "r1", Name: "repo_read", Arguments: `{"path":"missing.txt"}`}),
		textTurn("File is missing.", 0),
	}}
	pol := &fakePolicy{}
	runner := newTestRunner(t, cfg, prog, pol)
	sum, err := runner.Run(context.Background(), harness.RunOptions{TranscriptPath: filepath.Join(t.TempDir(), "toolerr.jsonl")})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if sum.AllowedCalls != 1 || sum.ToolErrors != 1 || sum.DeniedCalls != 0 || sum.ToolCalls != 1 {
		t.Fatalf("summary = %+v", sum)
	}
	if len(pol.compReqs) != 1 {
		t.Fatalf("complete calls = %d, want 1", len(pol.compReqs))
	}
	cr := pol.compReqs[0]
	if cr.BytesResp == 0 || !strings.HasPrefix(cr.Summary, "error:") {
		t.Fatalf("complete request = %+v", cr)
	}
	toolMsg := prog.requests[1].Messages[len(prog.requests[1].Messages)-1].Content
	if !strings.HasPrefix(toolMsg, "tool error:") || !strings.Contains(toolMsg, "missing.txt") {
		t.Fatalf("tool message = %q", toolMsg)
	}
}

func TestRunInputErrorsDoNotReachPolicy(t *testing.T) {
	ws := t.TempDir()
	specs := []toolkit.Spec{
		{Name: "repo_write", Service: "repo.write.northstar.rodent", Adapter: "fs.write", Description: "write"},
		{Name: "echo", Service: "echo.atlas.rodent", Adapter: "synthetic", Description: "echo"},
	}
	cfg := baseConfig(ws, specs)
	prog := &scriptedProvider{turns: []*provider.ChatResponse{
		toolTurn(
			provider.ToolCall{ID: "x1", Name: "does_not_exist", Arguments: `{}`},
			provider.ToolCall{ID: "x2", Name: "repo_write", Arguments: `{"path":`},
			provider.ToolCall{ID: "x3", Name: "repo_write", Arguments: `["not","an","object"]`},
		),
		textTurn("Recovered from bad tool calls.", 0),
	}}
	pol := &fakePolicy{}
	runner := newTestRunner(t, cfg, prog, pol)
	sum, err := runner.Run(context.Background(), harness.RunOptions{TranscriptPath: filepath.Join(t.TempDir(), "inputerr.jsonl")})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if sum.ToolCalls != 3 || sum.ToolErrors != 3 || sum.AllowedCalls != 0 || sum.DeniedCalls != 0 {
		t.Fatalf("summary = %+v", sum)
	}
	if len(pol.authReqs) != 0 || len(pol.compReqs) != 0 {
		t.Fatalf("input errors reached policy: auth=%d complete=%d", len(pol.authReqs), len(pol.compReqs))
	}
	msgs := prog.requests[1].Messages
	if len(msgs) != 2+1+3 {
		t.Fatalf("messages = %d", len(msgs))
	}
	if !strings.Contains(msgs[3].Content, "unknown_tool") || !strings.Contains(msgs[4].Content, "invalid_arguments") || !strings.Contains(msgs[5].Content, "invalid_arguments") {
		t.Fatalf("tool error messages = %q | %q | %q", msgs[3].Content, msgs[4].Content, msgs[5].Content)
	}
}

func TestRunLimitsAndPolicyErrors(t *testing.T) {
	t.Run("max_turns", func(t *testing.T) {
		ws := t.TempDir()
		specs := []toolkit.Spec{{Name: "echo", Service: "echo.atlas.rodent", Adapter: "synthetic", Description: "echo"}}
		cfg := baseConfig(ws, specs)
		cfg.Limits.MaxTurns = 1
		prog := &scriptedProvider{turns: []*provider.ChatResponse{toolTurn(provider.ToolCall{ID: "c1", Name: "echo", Arguments: `{}`})}}
		pol := &fakePolicy{}
		runner := newTestRunner(t, cfg, prog, pol)
		tr := filepath.Join(t.TempDir(), "maxturns.jsonl")
		sum, err := runner.Run(context.Background(), harness.RunOptions{TranscriptPath: tr})
		if err == nil || !strings.Contains(err.Error(), "max_turns") || sum.Status != "limit_exceeded" {
			t.Fatalf("err=%v summary=%+v", err, sum)
		}
		if len(pol.authReqs) != 0 || len(pol.compReqs) != 0 || sum.ToolCalls != 0 || sum.AllowedCalls != 0 {
			t.Fatalf("final-turn tool calls must not execute: auths=%d completes=%d summary=%+v", len(pol.authReqs), len(pol.compReqs), sum)
		}
		recs := readTranscript(t, tr)
		end := recs[len(recs)-1]
		if end["type"] != "run_end" || end["status"] != "limit_exceeded" {
			t.Fatalf("run_end = %+v", end)
		}
		if len(recordsOfType(recs, "policy_decision")) != 0 || len(recordsOfType(recs, "tool_result")) != 0 {
			t.Fatalf("unexpected policy/tool records on final turn: %+v", recs)
		}
	})
	t.Run("max_tool_calls", func(t *testing.T) {
		ws := t.TempDir()
		specs := []toolkit.Spec{{Name: "echo", Service: "echo.atlas.rodent", Adapter: "synthetic", Description: "echo"}}
		cfg := baseConfig(ws, specs)
		cfg.Limits.MaxToolCalls = 1
		prog := &scriptedProvider{turns: []*provider.ChatResponse{toolTurn(
			provider.ToolCall{ID: "c1", Name: "echo", Arguments: `{"input":"one"}`},
			provider.ToolCall{ID: "c2", Name: "echo", Arguments: `{"input":"two"}`},
		)}}
		pol := &fakePolicy{}
		runner := newTestRunner(t, cfg, prog, pol)
		sum, err := runner.Run(context.Background(), harness.RunOptions{TranscriptPath: filepath.Join(t.TempDir(), "maxtools.jsonl")})
		if err == nil || !strings.Contains(err.Error(), "tool-call budget") || sum.Status != "limit_exceeded" {
			t.Fatalf("err=%v summary=%+v", err, sum)
		}
		if sum.ToolCalls != 1 || len(pol.authReqs) != 1 {
			t.Fatalf("executed %d tool calls, policy auths %d", sum.ToolCalls, len(pol.authReqs))
		}
	})
	t.Run("token_budget", func(t *testing.T) {
		ws := t.TempDir()
		specs := []toolkit.Spec{{Name: "echo", Service: "echo.atlas.rodent", Adapter: "synthetic", Description: "echo"}}
		cfg := baseConfig(ws, specs)
		cfg.Limits.MaxTotalTokens = 50
		prog := &scriptedProvider{turns: []*provider.ChatResponse{toolTurn(provider.ToolCall{ID: "c1", Name: "echo", Arguments: `{}`})}}
		pol := &fakePolicy{}
		runner := newTestRunner(t, cfg, prog, pol)
		sum, err := runner.Run(context.Background(), harness.RunOptions{TranscriptPath: filepath.Join(t.TempDir(), "tokens.jsonl")})
		if err == nil || !strings.Contains(err.Error(), "token budget") || sum.Status != "limit_exceeded" {
			t.Fatalf("err=%v summary=%+v", err, sum)
		}
		if len(pol.authReqs) != 0 {
			t.Fatal("tool executed despite token budget")
		}
	})
	t.Run("allowance_budget", func(t *testing.T) {
		ws := t.TempDir()
		specs := []toolkit.Spec{{Name: "echo", Service: "echo.atlas.rodent", Adapter: "synthetic", Description: "echo"}}
		cfg := baseConfig(ws, specs)
		cfg.Limits.MaxAllowanceUSD = 0.05
		turn := toolTurn(provider.ToolCall{ID: "c1", Name: "echo", Arguments: `{}`})
		turn.Usage.Allowance, turn.Usage.HasAllowance = 0.06, true
		prog := &scriptedProvider{turns: []*provider.ChatResponse{turn}}
		pol := &fakePolicy{}
		runner := newTestRunner(t, cfg, prog, pol)
		sum, err := runner.Run(context.Background(), harness.RunOptions{TranscriptPath: filepath.Join(t.TempDir(), "allowance.jsonl")})
		if err == nil || !strings.Contains(err.Error(), "allowance budget") || sum.Status != "limit_exceeded" {
			t.Fatalf("err=%v summary=%+v", err, sum)
		}
		if len(pol.authReqs) != 0 {
			t.Fatal("tool executed despite allowance budget")
		}
	})
	t.Run("authorize_error", func(t *testing.T) {
		ws := t.TempDir()
		specs := []toolkit.Spec{{Name: "echo", Service: "echo.atlas.rodent", Adapter: "synthetic", Description: "echo"}}
		cfg := baseConfig(ws, specs)
		prog := &scriptedProvider{turns: []*provider.ChatResponse{toolTurn(provider.ToolCall{ID: "c1", Name: "echo", Arguments: `{"input":"x"}`})}}
		pol := &fakePolicy{authFn: func(context.Context, policy.AuthorizeRequest) (*policy.AuthorizeResponse, error) {
			return nil, &policy.APIError{StatusCode: 500, Type: "state_error", Message: "broken"}
		}}
		runner := newTestRunner(t, cfg, prog, pol)
		tr := filepath.Join(t.TempDir(), "autherr.jsonl")
		sum, err := runner.Run(context.Background(), harness.RunOptions{TranscriptPath: tr})
		if err == nil || !strings.Contains(err.Error(), "policy authorize failed") || sum.Status != "error" {
			t.Fatalf("err=%v summary=%+v", err, sum)
		}
		recs := readTranscript(t, tr)
		if recs[len(recs)-1]["status"] != "error" {
			t.Fatalf("run_end = %+v", recs[len(recs)-1])
		}
	})
	t.Run("complete_error_after_execution", func(t *testing.T) {
		ws := t.TempDir()
		specs := []toolkit.Spec{{Name: "repo_write", Service: "repo.write.northstar.rodent", Adapter: "fs.write", Description: "write"}}
		cfg := baseConfig(ws, specs)
		prog := &scriptedProvider{turns: []*provider.ChatResponse{toolTurn(provider.ToolCall{ID: "w1", Name: "repo_write", Arguments: `{"path":"done.txt","content":"written"}`})}}
		pol := &fakePolicy{compFn: func(context.Context, policy.CompleteRequest) (*policy.CompleteResponse, error) {
			return nil, &policy.APIError{StatusCode: 404, Type: "pending_not_found", Message: "expired"}
		}}
		runner := newTestRunner(t, cfg, prog, pol)
		tr := filepath.Join(t.TempDir(), "comperr.jsonl")
		sum, err := runner.Run(context.Background(), harness.RunOptions{TranscriptPath: tr})
		if err == nil || !strings.Contains(err.Error(), "policy complete failed") || sum.Status != "error" {
			t.Fatalf("err=%v summary=%+v", err, sum)
		}
		if _, statErr := os.Stat(filepath.Join(ws, "done.txt")); statErr != nil {
			t.Fatalf("tool did not execute before complete: %v", statErr)
		}
		recs := readTranscript(t, tr)
		pc := recordsOfType(recs, "policy_complete")
		if len(pc) != 1 || pc[0]["ok"] != false {
			t.Fatalf("policy_complete records = %+v", pc)
		}
		trs := recordsOfType(recs, "tool_result")
		if len(trs) != 1 || trs[0]["executed"] != true || trs[0]["allowed"] != true {
			t.Fatalf("tool_result must record the executed side effect on complete failure: %+v", trs)
		}
		if ce, _ := trs[0]["completion_error"].(string); ce == "" {
			t.Fatalf("tool_result missing completion_error: %+v", trs[0])
		}
	})
	t.Run("wall_clock_during_tool_still_completes_and_records", func(t *testing.T) {
		if _, err := exec.LookPath("sh"); err != nil {
			t.Skip("sh not available")
		}
		ws := t.TempDir()
		specs := []toolkit.Spec{{
			Name: "run", Service: "sandbox.run.atlas.rodent", Adapter: "cmd.run",
			Description: "run", AllowedPrograms: []string{"sh"}, TimeoutSeconds: 5,
		}}
		cfg := baseConfig(ws, specs)
		cfg.Limits.MaxTurns = 3
		cfg.Limits.MaxWallSeconds = 1
		prog := &scriptedProvider{turns: []*provider.ChatResponse{
			toolTurn(provider.ToolCall{ID: "s1", Name: "run", Arguments: `{"program":"sh","args":["-c","sleep 5"]}`}),
			textTurn("never reached", 0),
		}}
		pol := &fakePolicy{}
		runner := newTestRunner(t, cfg, prog, pol)
		tr := filepath.Join(t.TempDir(), "wallclock.jsonl")
		sum, err := runner.Run(context.Background(), harness.RunOptions{TranscriptPath: tr})
		if err == nil || sum.Status != "limit_exceeded" || !strings.Contains(err.Error(), "wall-clock") {
			t.Fatalf("err=%v summary=%+v", err, sum)
		}
		// The adapter was canceled by the wall clock, but Complete used an
		// independent context and succeeded.
		if len(pol.compReqs) != 1 || len(pol.authReqs) != 1 {
			t.Fatalf("policy auths=%d completes=%d, want 1/1", len(pol.authReqs), len(pol.compReqs))
		}
		recs := readTranscript(t, tr)
		pc := recordsOfType(recs, "policy_complete")
		if len(pc) != 1 || pc[0]["ok"] != true {
			t.Fatalf("policy_complete records = %+v", pc)
		}
		trs := recordsOfType(recs, "tool_result")
		if len(trs) != 1 || trs[0]["executed"] != true || trs[0]["allowed"] != true {
			t.Fatalf("tool_result records = %+v", trs)
		}
	})
}
