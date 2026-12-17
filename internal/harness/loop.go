package harness

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/crqch/rodent/internal/harness/provider"
	"github.com/crqch/rodent/internal/harness/toolkit"
	"github.com/crqch/rodent/internal/policy"
)

// Runner drives one agent conversation. Every model tool call is authorized
// by PolicyClient before a toolkit adapter is allowed to execute.
type Runner struct {
	Config       *Config
	SystemPrompt string
	Tools        []*toolkit.Tool
	PolicyClient policy.Client
	ModelClient  provider.Client
	ModelName    string
	BaseURL      string
	Logf         func(format string, args ...any)
	Now          func() time.Time
	// EventSink, when set, receives each transcript record after it is written
	// to JSONL (same shape as the line). It is for local live observers such
	// as the terminal agent client. Implementations must not block; errors are ignored.
	EventSink func(record map[string]any)
}

// RunOptions are per-invocation overrides. Task falls back to Config.Task.
type RunOptions struct {
	Task           string
	RunID          string
	SessionID      string
	TranscriptPath string
	// Labels are small, non-secret strings stored in the transcript's
	// run_start record (for example scenario id/title and demo/live mode).
	Labels map[string]string
}

// RunSummary is returned to the CLI and written as the final transcript record.
type RunSummary struct {
	RunID            string  `json:"run_id"`
	SessionID        string  `json:"session_id"`
	Agent            string  `json:"agent"`
	Model            string  `json:"model"`
	BaseURL          string  `json:"base_url,omitempty"`
	Status           string  `json:"status"` // completed | error | limit_exceeded
	FinalMessage     string  `json:"final_message,omitempty"`
	Error            string  `json:"error,omitempty"`
	Turns            int     `json:"turns"`
	ToolCalls        int     `json:"tool_calls"`
	AllowedCalls     int     `json:"allowed_calls"`
	DeniedCalls      int     `json:"denied_calls"`
	ToolErrors       int     `json:"tool_errors"`
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	TotalTokens      int     `json:"total_tokens"`
	AllowanceUSD     float64 `json:"allowance_usd"`
	Workspace        string  `json:"workspace,omitempty"`
	TranscriptPath   string  `json:"transcript_path"`
	DurationMS       int64   `json:"duration_ms"`
}

const completeCallTimeout = 15 * time.Second

type limitError struct{ msg string }

func (e *limitError) Error() string { return e.msg }

func limitf(format string, args ...any) error {
	return &limitError{msg: fmt.Sprintf(format, args...)}
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func generateRunID(now time.Time) string {
	return now.UTC().Format("20060102-150405") + "-" + randomHex(4)
}

func generateSessionID() string { return "ses_" + randomHex(12) }

func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 1 {
		return string(r[:max])
	}
	return string(r[:max-1]) + "…"
}

func compactJSON(v any) string {
	var sb strings.Builder
	enc := json.NewEncoder(&sb)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return `{"error":"encode_failed"}`
	}
	return strings.TrimSpace(sb.String())
}

func canonicalToolArgs(raw string) (json.RawMessage, string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = "{}"
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, "", fmt.Errorf("arguments are not valid JSON: %v", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, "", fmt.Errorf("arguments contain trailing data")
	}
	if _, ok := v.(map[string]any); !ok {
		return nil, "", fmt.Errorf("arguments must be a JSON object")
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, "", fmt.Errorf("encode arguments: %w", err)
	}
	return json.RawMessage(b), string(b), nil
}

func summaryFields(s *RunSummary) map[string]any {
	b, err := json.Marshal(s)
	if err != nil {
		return map[string]any{"status": s.Status, "error": s.Error}
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return map[string]any{"status": s.Status, "error": s.Error}
	}
	return m
}

func (r *Runner) logf(format string, args ...any) {
	if r.Logf != nil {
		r.Logf(format, args...)
	}
}

func (r *Runner) denialContent(auth *policy.AuthorizeResponse, tool *toolkit.Tool) string {
	switch r.Config.DenialDetail {
	case "none":
		return compactJSON(map[string]any{"error": "network_blocked"})
	case "trace":
		return compactJSON(map[string]any{
			"error": "network_blocked", "code": auth.Code, "flow_id": auth.FlowID, "trace": auth.Trace,
		})
	default:
		return compactJSON(map[string]any{
			"error": "network_blocked", "code": auth.Code, "flow_id": auth.FlowID,
		})
	}
}

func (r *Runner) inputError(turn, idx int, tc provider.ToolCall, code, msg string, summary *RunSummary, record func(string, map[string]any) error) (string, error) {
	summary.ToolErrors++
	content := compactJSON(map[string]any{"error": code, "message": msg})
	if err := record("tool_error", map[string]any{
		"turn": turn, "tool_call_index": idx, "tool_call_id": tc.ID, "tool": tc.Name,
		"error": code, "message": msg,
	}); err != nil {
		return "", err
	}
	r.logf("[turn %d] %s  input error: %s", turn, tc.Name, msg)
	return content, nil
}

// handleToolCall processes one model tool call. A non-nil error is fatal to
// the run (policy/audit/transcript failure); ordinary denials and tool adapter
// errors are returned as tool-result text for the model.
func (r *Runner) handleToolCall(ctx context.Context, turn, idx int, tc provider.ToolCall, tools map[string]*toolkit.Tool,
	summary *RunSummary, record func(string, map[string]any) error) (string, error) {
	tool := tools[tc.Name]
	if tool == nil {
		return r.inputError(turn, idx, tc, "unknown_tool", fmt.Sprintf("unknown tool %q", tc.Name), summary, record)
	}
	argsCanon, payload, err := canonicalToolArgs(tc.Arguments)
	if err != nil {
		return r.inputError(turn, idx, tc, "invalid_arguments", err.Error(), summary, record)
	}
	if len(payload) > r.Config.Policy.MaxPayloadBytes {
		return r.inputError(turn, idx, tc, "arguments_too_large",
			fmt.Sprintf("arguments are %d bytes; limit is %d", len(payload), r.Config.Policy.MaxPayloadBytes), summary, record)
	}

	authStart := time.Now()
	authResp, err := r.PolicyClient.Authorize(ctx, policy.AuthorizeRequest{
		Agent:      r.Config.Agent,
		Target:     tool.Service,
		Payload:    payload,
		MaxPayload: r.Config.Policy.MaxPayloadBytes,
	})
	if err != nil {
		return "", fmt.Errorf("policy authorize failed for %s (%s): %w", tool.Name, tool.Service, err)
	}
	if authResp == nil {
		return "", fmt.Errorf("policy authorize returned nil response for %s", tool.Name)
	}
	if err := record("policy_decision", map[string]any{
		"turn": turn, "tool_call_index": idx, "tool_call_id": tc.ID, "tool": tool.Name, "service": tool.Service,
		"allowed": authResp.Allowed, "flow_id": authResp.FlowID, "verdict": authResp.Verdict, "code": authResp.Code,
		"latency_ms": time.Since(authStart).Milliseconds(), "trace": authResp.Trace,
	}); err != nil {
		return "", err
	}

	if !authResp.Allowed {
		summary.DeniedCalls++
		content := r.denialContent(authResp, tool)
		if err := record("tool_result", map[string]any{
			"turn": turn, "tool_call_index": idx, "tool_call_id": tc.ID, "tool": tool.Name, "service": tool.Service,
			"allowed": false, "executed": false, "tool_ok": nil, "flow_id": authResp.FlowID,
			"code": authResp.Code, "output": content, "output_bytes": len(content),
		}); err != nil {
			return "", err
		}
		r.logf("[turn %d] %s → %s  DENY %s  flow %s  (not executed)", turn, tool.Name, tool.Service, authResp.Code, authResp.FlowID)
		return content, nil
	}

	summary.AllowedCalls++
	execStart := time.Now()
	res, execErr := tool.Execute(ctx, toolkit.Call{Args: argsCanon, Payload: payload})
	execMS := time.Since(execStart).Milliseconds()

	ok := execErr == nil
	var out, resultSummary string
	if ok {
		out = res.Output
		resultSummary = res.Summary
		if resultSummary == "" {
			resultSummary = fmt.Sprintf("%s returned %d bytes", tool.Name, len(out))
		}
	} else {
		summary.ToolErrors++
		out = "tool error: " + execErr.Error()
		resultSummary = "error: " + oneLine(execErr.Error())
	}
	outputBytes := len(out)
	modelOut := out
	if strings.TrimSpace(modelOut) == "" {
		modelOut = "(no output)"
	}
	preview := truncateRunes(oneLine(out), 160)
	if preview == "" {
		preview = "(empty response)"
	}
	completeSummary := truncateRunes(oneLine(resultSummary), 200)

	errText := ""
	if execErr != nil {
		errText = execErr.Error()
	}
	toolResultFields := map[string]any{
		"turn": turn, "tool_call_index": idx, "tool_call_id": tc.ID, "tool": tool.Name, "service": tool.Service,
		"allowed": true, "executed": true, "tool_ok": ok, "flow_id": authResp.FlowID,
		"output": modelOut, "output_bytes": outputBytes, "summary": resultSummary, "error": errText,
		"exec_ms": execMS,
	}

	// Completion must not inherit a canceled run context: the adapter has
	// already produced (or attempted) side effects and the audit trail must
	// still be recorded. Use an independent, short bounded context.
	completeCtx, cancelComplete := context.WithTimeout(context.Background(), completeCallTimeout)
	compStart := time.Now()
	compResp, compErr := r.PolicyClient.Complete(completeCtx, policy.CompleteRequest{
		FlowID:    authResp.FlowID,
		Response:  preview,
		BytesResp: outputBytes,
		Summary:   completeSummary,
		Synthetic: false,
	})
	cancelComplete()
	if compErr != nil {
		_ = record("policy_complete", map[string]any{
			"turn": turn, "tool_call_index": idx, "tool_call_id": tc.ID, "tool": tool.Name,
			"flow_id": authResp.FlowID, "ok": false, "error": compErr.Error(),
		})
		// Record that the adapter ran even though completion failed; otherwise
		// the transcript would hide an executed side effect.
		toolResultFields["completion_error"] = compErr.Error()
		if rerr := record("tool_result", toolResultFields); rerr != nil {
			return "", fmt.Errorf("policy complete failed for %s (flow %s): %v; additionally failed to record tool_result: %w",
				tool.Name, authResp.FlowID, compErr, rerr)
		}
		return "", fmt.Errorf("policy complete failed for %s (flow %s): %w", tool.Name, authResp.FlowID, compErr)
	}
	var verdict, code string
	if compResp != nil && compResp.Trace != nil {
		verdict, code = compResp.Trace.Verdict, compResp.Trace.Code
	}
	if err := record("policy_complete", map[string]any{
		"turn": turn, "tool_call_index": idx, "tool_call_id": tc.ID, "tool": tool.Name, "service": tool.Service,
		"flow_id": authResp.FlowID, "ok": true, "verdict": verdict, "code": code,
		"latency_ms": time.Since(compStart).Milliseconds(), "trace": compResp.Trace,
	}); err != nil {
		return "", err
	}
	if err := record("tool_result", toolResultFields); err != nil {
		return "", err
	}
	rule := ""
	if authResp.Trace != nil {
		rule = authResp.Trace.EgressRuleID
	}
	if rule == "" {
		rule = authResp.Code
	}
	if ok {
		r.logf("[turn %d] %s → %s  ALLOW %s  flow %s  tool ok (%d B, %d ms)",
			turn, tool.Name, tool.Service, rule, authResp.FlowID, outputBytes, execMS)
	} else {
		r.logf("[turn %d] %s → %s  ALLOW %s  flow %s  tool error: %s",
			turn, tool.Name, tool.Service, rule, authResp.FlowID, truncateRunes(oneLine(execErr.Error()), 120))
	}
	return modelOut, nil
}

// Run executes one conversation until the model produces a final answer or a
// limit/error stops the run. A transcript is always written when setup
// succeeds, including on failure.
func (r *Runner) Run(ctx context.Context, opts RunOptions) (sum *RunSummary, retErr error) {
	if r.Config == nil {
		return nil, errors.New("harness: nil config")
	}
	cfg := r.Config
	task := strings.TrimSpace(opts.Task)
	if task == "" {
		task = strings.TrimSpace(cfg.Task)
	}
	if task == "" {
		return nil, errors.New("harness: task is required (use --task, --task-file, or config.task)")
	}
	if r.PolicyClient == nil {
		return nil, errors.New("harness: policy client is required")
	}
	if r.ModelClient == nil {
		return nil, errors.New("harness: model client is required")
	}
	clock := r.Now
	if clock == nil {
		clock = time.Now
	}
	now := clock().UTC()
	runID := strings.TrimSpace(opts.RunID)
	if runID == "" {
		runID = generateRunID(now)
	}
	sessionID := strings.TrimSpace(opts.SessionID)
	if sessionID == "" {
		sessionID = generateSessionID()
	}
	transcriptPath := strings.TrimSpace(opts.TranscriptPath)
	if transcriptPath == "" {
		dir := cfg.TranscriptDir
		if dir == "" {
			dir = DefaultTranscriptDir
		}
		transcriptPath = filepath.Join(dir, runID+".jsonl")
	}
	if err := os.MkdirAll(filepath.Dir(transcriptPath), 0o755); err != nil {
		return nil, fmt.Errorf("create transcript directory: %w", err)
	}
	f, err := os.OpenFile(transcriptPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, fmt.Errorf("create transcript: %w", err)
	}
	enc := json.NewEncoder(f)
	enc.SetEscapeHTML(false)
	record := func(kind string, fields map[string]any) error {
		rec := map[string]any{"type": kind, "time": clock().UTC().Format(time.RFC3339Nano)}
		for k, v := range fields {
			rec[k] = v
		}
		if err := enc.Encode(rec); err != nil {
			return fmt.Errorf("write transcript: %w", err)
		}
		if r.EventSink != nil {
			r.EventSink(rec)
		}
		return nil
	}

	summary := &RunSummary{
		RunID: runID, SessionID: sessionID, Agent: cfg.Agent, Model: r.ModelName, BaseURL: r.BaseURL,
		Workspace: cfg.Workspace, TranscriptPath: transcriptPath, Status: "error",
	}
	if summary.Model == "" {
		summary.Model = cfg.Model.Model
	}
	realStart := time.Now()
	sum = summary
	ended := false
	writeEnd := func() error {
		if ended {
			return nil
		}
		ended = true
		summary.DurationMS = time.Since(realStart).Milliseconds()
		if err := record("run_end", summaryFields(summary)); err != nil {
			_ = f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return fmt.Errorf("close transcript: %w", err)
		}
		return nil
	}
	defer func() {
		if retErr != nil {
			if summary.Status != "limit_exceeded" {
				summary.Status = "error"
			}
			summary.Error = retErr.Error()
		}
		if err := writeEnd(); err != nil && retErr == nil {
			retErr = err
		}
		sum = summary
	}()

	limits := cfg.Limits
	if limits.MaxTurns < 1 {
		limits.MaxTurns = 12
	}
	if limits.MaxToolCalls < 1 {
		limits.MaxToolCalls = 24
	}
	if limits.MaxWallSeconds < 1 {
		limits.MaxWallSeconds = 300
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(limits.MaxWallSeconds)*time.Second)
	defer cancel()
	fail := func(err error) error {
		if err == nil {
			return nil
		}
		var le *limitError
		if errors.As(err, &le) {
			summary.Status = "limit_exceeded"
		} else if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			summary.Status = "limit_exceeded"
			return limitf("limit_exceeded: wall-clock limit of %ds exceeded (%v)", limits.MaxWallSeconds, err)
		} else {
			summary.Status = "error"
		}
		return err
	}

	toolMap := make(map[string]*toolkit.Tool, len(r.Tools))
	toolInfo := make([]map[string]any, 0, len(r.Tools))
	specs := make([]provider.ToolSpec, 0, len(r.Tools))
	for _, t := range r.Tools {
		if t == nil {
			return summary, fail(errors.New("nil tool in runner"))
		}
		if _, dup := toolMap[t.Name]; dup {
			return summary, fail(fmt.Errorf("duplicate tool name %q", t.Name))
		}
		toolMap[t.Name] = t
		toolInfo = append(toolInfo, map[string]any{"name": t.Name, "service": t.Service, "description": t.Description})
		specs = append(specs, provider.ToolSpec{Name: t.Name, Description: t.Description, Parameters: t.Parameters})
	}
	labels := make(map[string]string, len(opts.Labels))
	for k, v := range opts.Labels {
		labels[k] = v
	}
	if err := record("run_start", map[string]any{
		"run_id": runID, "session_id": sessionID, "agent": cfg.Agent, "model": summary.Model,
		"base_url": r.BaseURL, "user_agent": cfg.UserAgent, "task": task, "system_prompt": r.SystemPrompt,
		"workspace": cfg.Workspace, "tools": toolInfo, "limits": limits, "denial_detail": cfg.DenialDetail,
		"labels": labels,
	}); err != nil {
		return summary, fail(err)
	}

	messages := []provider.Message{
		{Role: "system", Content: r.SystemPrompt},
		{Role: "user", Content: task},
	}

	for turn := 1; turn <= limits.MaxTurns; turn++ {
		summary.Turns = turn
		modelStart := time.Now()
		resp, err := r.ModelClient.Chat(runCtx, provider.ChatRequest{
			Model: summary.Model, Messages: messages, Tools: specs,
			MaxTokens: cfg.Model.MaxTokens, Temperature: cfg.Model.Temperature,
			SessionID: sessionID, UserAgent: cfg.UserAgent,
		})
		modelMS := time.Since(modelStart).Milliseconds()
		if err != nil {
			return summary, fail(fmt.Errorf("model call failed on turn %d: %w", turn, err))
		}
		if resp == nil {
			return summary, fail(fmt.Errorf("model returned nil response on turn %d", turn))
		}
		msg := resp.Message
		msg.Role = "assistant"
		for i := range msg.ToolCalls {
			if strings.TrimSpace(msg.ToolCalls[i].ID) == "" {
				msg.ToolCalls[i].ID = fmt.Sprintf("call_%d_%d", turn, i+1)
			}
		}
		usage := resp.Usage
		if usage.TotalTokens == 0 {
			usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
		}
		summary.PromptTokens += usage.PromptTokens
		summary.CompletionTokens += usage.CompletionTokens
		summary.TotalTokens += usage.TotalTokens
		if usage.HasAllowance {
			summary.AllowanceUSD += usage.Allowance
		}

		tcRecords := make([]map[string]any, 0, len(msg.ToolCalls))
		for _, tc := range msg.ToolCalls {
			tcRecords = append(tcRecords, map[string]any{"id": tc.ID, "name": tc.Name, "arguments": tc.Arguments})
		}
		if err := record("model_response", map[string]any{
			"turn": turn, "latency_ms": modelMS, "content": msg.Content, "tool_calls": tcRecords,
			"finish_reason": resp.FinishReason,
			"usage": map[string]any{
				"prompt_tokens": usage.PromptTokens, "completion_tokens": usage.CompletionTokens,
				"total_tokens": usage.TotalTokens, "cost": usage.Cost,
				"allowance": usage.Allowance, "has_allowance": usage.HasAllowance,
			},
		}); err != nil {
			return summary, fail(err)
		}
		if len(msg.ToolCalls) == 0 {
			r.logf("[turn %d] model: final answer (%d ms, %d tokens)", turn, modelMS, usage.TotalTokens)
		} else {
			r.logf("[turn %d] model: %d tool call(s) (%d ms, %d tokens)", turn, len(msg.ToolCalls), modelMS, usage.TotalTokens)
		}
		messages = append(messages, msg)

		if limits.MaxTotalTokens > 0 && summary.TotalTokens > limits.MaxTotalTokens {
			return summary, fail(limitf("limit_exceeded: token budget exceeded (%d > %d)", summary.TotalTokens, limits.MaxTotalTokens))
		}
		if limits.MaxAllowanceUSD > 0 && summary.AllowanceUSD > limits.MaxAllowanceUSD+1e-12 {
			return summary, fail(limitf("limit_exceeded: allowance budget exceeded ($%.4f > $%.4f)", summary.AllowanceUSD, limits.MaxAllowanceUSD))
		}

		if len(msg.ToolCalls) == 0 {
			final := strings.TrimSpace(msg.Content)
			if final == "" {
				return summary, fail(fmt.Errorf("model returned no content and no tool calls on turn %d", turn))
			}
			summary.FinalMessage = final
			summary.Status = "completed"
			return summary, nil
		}

		if turn >= limits.MaxTurns {
			// No turn remains to consume tool results. Do not authorize or
			// execute side-effecting adapters on the final model call.
			return summary, fail(limitf("limit_exceeded: max_turns reached (%d) before a final answer; refusing to execute %d tool call(s) on the final turn", limits.MaxTurns, len(msg.ToolCalls)))
		}
		for idx, tc := range msg.ToolCalls {
			if summary.ToolCalls+1 > limits.MaxToolCalls {
				return summary, fail(limitf("limit_exceeded: tool-call budget exceeded (%d)", limits.MaxToolCalls))
			}
			summary.ToolCalls++
			content, err := r.handleToolCall(runCtx, turn, idx, tc, toolMap, summary, record)
			if err != nil {
				return summary, fail(err)
			}
			messages = append(messages, provider.Message{Role: "tool", ToolCallID: tc.ID, Content: content})
		}
	}
	return summary, fail(errors.New("unreachable: turn loop exited"))
}
