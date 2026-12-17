package playground

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/crqch/rodent/internal/harness"
	"github.com/crqch/rodent/internal/harness/provider"
	"github.com/crqch/rodent/internal/harness/toolkit"
	"github.com/crqch/rodent/internal/policy"
)

const maxTranscriptLineBytes = 32 << 20

var (
	errRunActive   = errors.New("run already active")
	errRunNotFound = errors.New("run not found")
	runIDRe        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

func validRunID(id string) bool { return runIDRe.MatchString(id) }

// RunView is the browser-safe description of one playground run.
type RunView struct {
	RunID           string              `json:"run_id"`
	ScenarioID      string              `json:"scenario_id,omitempty"`
	ScenarioTitle   string              `json:"scenario_title,omitempty"`
	Mode            string              `json:"mode"`
	Status          string              `json:"status"`
	Agent           string              `json:"agent"`
	Model           string              `json:"model"`
	Provider        string              `json:"provider"`
	BaseURL         string              `json:"base_url"`
	Task            string              `json:"task"`
	StartedAt       time.Time           `json:"started_at"`
	EndedAt         *time.Time          `json:"ended_at,omitempty"`
	TranscriptPath  string              `json:"transcript_path"`
	CancelRequested bool                `json:"cancel_requested,omitempty"`
	LastEventSeq    int64               `json:"last_event_seq"`
	Summary         *harness.RunSummary `json:"summary,omitempty"`
	Error           string              `json:"error,omitempty"`
}

// Event is one transcript record exposed to the timeline, with a per-run
// monotonically increasing sequence number.
type Event struct {
	Seq  int64          `json:"seq"`
	Time string         `json:"time"`
	Type string         `json:"type"`
	Data map[string]any `json:"data"`
}

type runState struct {
	mu     sync.Mutex
	view   RunView
	events []Event
	cancel context.CancelFunc
}

func cloneRunView(v RunView) RunView {
	out := v
	if v.EndedAt != nil {
		t := *v.EndedAt
		out.EndedAt = &t
	}
	if v.Summary != nil {
		s := *v.Summary
		out.Summary = &s
	}
	return out
}

func (s *Server) transcriptPathDisplay(id string) string {
	return filepath.ToSlash(filepath.Join(s.transcriptDir, id+".jsonl"))
}

func makeEvent(seq int64, rec map[string]any) (Event, bool) {
	typ, _ := rec["type"].(string)
	if strings.TrimSpace(typ) == "" {
		return Event{}, false
	}
	ts, _ := rec["time"].(string)
	data := make(map[string]any, len(rec))
	for k, v := range rec {
		if k == "type" || k == "time" {
			continue
		}
		data[k] = v
	}
	return Event{Seq: seq, Time: ts, Type: typ, Data: data}, true
}

func parseTranscriptTime(raw string) (time.Time, bool) {
	if raw == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC(), true
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC(), true
	}
	return time.Time{}, false
}

func isCanceledError(msg string) bool {
	m := strings.ToLower(msg)
	return strings.Contains(m, "context canceled") || strings.Contains(m, "context cancelled")
}

func terminalStatus(sum *harness.RunSummary, cancelRequested bool) string {
	if sum == nil {
		if cancelRequested {
			return "canceled"
		}
		return "error"
	}
	switch sum.Status {
	case "completed":
		return "completed"
	case "limit_exceeded":
		return "limit_exceeded"
	}
	if cancelRequested || sum.Status == "canceled" || isCanceledError(sum.Error) {
		return "canceled"
	}
	return "error"
}

func summaryEventData(sum *harness.RunSummary) map[string]any {
	if sum == nil {
		return nil
	}
	b, err := json.Marshal(sum)
	if err != nil {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil
	}
	return m
}

func (s *Server) uniqueRunIDLocked(now time.Time) string {
	for i := 0; i < 64; i++ {
		id := harness.NewRunID(now)
		if _, ok := s.runs[id]; ok {
			continue
		}
		if _, err := os.Stat(filepath.Join(s.transcriptDirAbs, id+".jsonl")); err == nil {
			continue
		}
		return id
	}
	return harness.NewRunID(now)
}

// startRun reserves the single active slot, prepares an ephemeral workspace
// if configured, and launches the real harness loop in a goroutine.
func (s *Server) startRun(cfg *harness.Config, configID, configTitle, mode, task, apiKey string) (RunView, error) {
	if cfg == nil {
		return RunView{}, errors.New("nil run config")
	}
	if strings.TrimSpace(configID) == "" {
		configID = "custom-config"
	}
	if strings.TrimSpace(configTitle) == "" {
		configTitle = configID
	}
	now := s.now().UTC()
	runCfg := *cfg
	runCfg.TranscriptDir = s.transcriptDir
	runCfg.Policy.Socket = s.socketPath

	providerName := mode
	modelName := runCfg.Model.Model
	baseURL := runCfg.Model.BaseURL
	var modelClient provider.Client
	if mode == "demo" {
		runCfg.Model.Provider = "demo"
		runCfg.Model.Model = harness.DemoModel
		modelName = harness.DemoModel
		baseURL = "demo://scripted"
		providerName = "demo"
		modelClient = provider.NewDemoClient(runCfg.Model.DemoTurns)
	} else {
		runCfg.Model.Provider = "openai"
		providerName = "openai"
		httpClient := &http.Client{Timeout: time.Duration(runCfg.Model.TimeoutSeconds) * time.Second}
		openAI := provider.NewOpenAIClient(runCfg.Model.BaseURL, apiKey, httpClient)
		if runCfg.Model.MaxRetries != nil {
			openAI.MaxRetries = *runCfg.Model.MaxRetries
		}
		openAI.UserAgent = runCfg.UserAgent
		modelClient = openAI
	}

	prompt, err := runCfg.ResolvePrompt()
	if err != nil {
		return RunView{}, fmt.Errorf("resolve system prompt: %w", err)
	}

	s.mu.Lock()
	if s.active != nil {
		s.mu.Unlock()
		return RunView{}, errRunActive
	}
	runID := s.uniqueRunIDLocked(now)
	transcriptPath := s.transcriptPathDisplay(runID)
	ws, err := harness.PrepareWorkspace(runCfg.EphemeralWorkspace, runCfg.Workspace, runCfg.TranscriptDir, runID)
	if err != nil {
		s.mu.Unlock()
		return RunView{}, fmt.Errorf("prepare workspace: %w", err)
	}
	runCfg.Workspace = ws
	runCfg.EphemeralWorkspace = false
	tools, err := toolkit.Build(runCfg.Tools, toolkit.Options{Workspace: runCfg.Workspace})
	if err != nil {
		s.mu.Unlock()
		return RunView{}, fmt.Errorf("build tools: %w", err)
	}
	policyClient := policy.NewSocketClient(runCfg.Policy.Socket)
	ctx, cancel := context.WithCancel(context.Background())

	rs := &runState{
		view: RunView{
			RunID: runID, ScenarioID: configID, ScenarioTitle: configTitle,
			Mode: mode, Status: "running", Agent: runCfg.Agent, Model: modelName, Provider: providerName,
			BaseURL: baseURL, Task: task, StartedAt: now, TranscriptPath: transcriptPath,
		},
		cancel: cancel,
	}
	initial := cloneRunView(rs.view)
	s.active = rs
	s.runs[runID] = rs
	s.mu.Unlock()

	runner := &harness.Runner{
		Config: &runCfg, SystemPrompt: prompt, Tools: tools,
		PolicyClient: policyClient, ModelClient: modelClient,
		ModelName: modelName, BaseURL: baseURL,
		EventSink: func(rec map[string]any) { s.onRunRecord(rs, rec) },
	}
	labels := map[string]string{
		"scenario_id":    configID,
		"scenario_title": configTitle,
		"mode":           mode,
	}
	go func() {
		sum, runErr := runner.Run(ctx, harness.RunOptions{
			Task: task, RunID: runID, TranscriptPath: transcriptPath, Labels: labels,
		})
		cancel()
		_ = policyClient.Close()
		s.finishRun(rs, sum, runErr)
	}()
	return initial, nil
}

func (s *Server) onRunRecord(rs *runState, rec map[string]any) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	seq := int64(len(rs.events) + 1)
	ev, ok := makeEvent(seq, rec)
	if !ok {
		return
	}
	rs.events = append(rs.events, ev)
	rs.view.LastEventSeq = seq
	if ev.Type == "run_end" {
		s.applyRunEndLocked(rs, ev)
	}
}

func (s *Server) applyRunEndLocked(rs *runState, ev Event) {
	ended := s.now().UTC()
	if t, ok := parseTranscriptTime(ev.Time); ok {
		ended = t
	}
	rs.view.EndedAt = &ended
	var sum harness.RunSummary
	b, err := json.Marshal(ev.Data)
	if err != nil || json.Unmarshal(b, &sum) != nil {
		rs.view.Status = terminalStatus(nil, rs.view.CancelRequested)
		if rs.view.Error == "" {
			rs.view.Error = "malformed run_end record"
		}
		return
	}
	cp := sum
	rs.view.Summary = &cp
	rs.view.Error = sum.Error
	rs.view.Status = terminalStatus(&cp, rs.view.CancelRequested)
}

func (s *Server) finishRun(rs *runState, sum *harness.RunSummary, runErr error) {
	s.mu.Lock()
	rs.mu.Lock()
	if rs.view.Status == "running" {
		ended := s.now().UTC()
		rs.view.EndedAt = &ended
		if sum == nil {
			errText := "run ended without a summary"
			if runErr != nil {
				errText = runErr.Error()
			}
			sum = &harness.RunSummary{
				RunID: rs.view.RunID, Agent: rs.view.Agent, Model: rs.view.Model,
				BaseURL: rs.view.BaseURL, Status: "error", Error: errText,
				TranscriptPath: rs.view.TranscriptPath,
				DurationMS:     ended.Sub(rs.view.StartedAt).Milliseconds(),
			}
		}
		cp := *sum
		rs.view.Summary = &cp
		if cp.Error != "" {
			rs.view.Error = cp.Error
		} else if runErr != nil {
			rs.view.Error = runErr.Error()
		}
		if rs.view.Error == "" {
			rs.view.Error = "run ended without a summary"
		}
		rs.view.Status = terminalStatus(&cp, rs.view.CancelRequested)

		seq := int64(len(rs.events) + 1)
		data := summaryEventData(&cp)
		if data == nil {
			data = map[string]any{
				"run_id": rs.view.RunID, "status": rs.view.Status,
				"error": rs.view.Error, "transcript_path": rs.view.TranscriptPath,
			}
		}
		rs.events = append(rs.events, Event{
			Seq: seq, Time: ended.Format(time.RFC3339Nano), Type: "run_end", Data: data,
		})
		rs.view.LastEventSeq = seq
	}
	if s.active == rs {
		s.active = nil
	}
	rs.mu.Unlock()
	s.mu.Unlock()
}

func (s *Server) memoryRun(id string) (*runState, bool) {
	s.mu.Lock()
	rs, ok := s.runs[id]
	s.mu.Unlock()
	return rs, ok
}

func (s *Server) loadRun(id string) (RunView, []Event, error) {
	if rs, ok := s.memoryRun(id); ok {
		rs.mu.Lock()
		view := cloneRunView(rs.view)
		events := append([]Event(nil), rs.events...)
		rs.mu.Unlock()
		return view, events, nil
	}
	return s.parseTranscript(id)
}

func (s *Server) loadRunEvents(id string) (RunView, []Event, error) {
	return s.loadRun(id)
}

func parseRecordLine(line []byte) (map[string]any, bool) {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	var rec map[string]any
	if err := dec.Decode(&rec); err != nil || rec == nil {
		return nil, false
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, false
	}
	return rec, true
}

// parseTranscript reconstructs a RunView and its events from a JSONL file.
// Malformed individual lines are skipped; a file with no readable records is
// reported as not found.
func (s *Server) parseTranscript(id string) (RunView, []Event, error) {
	path := filepath.Join(s.transcriptDirAbs, id+".jsonl")
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return RunView{}, nil, fmt.Errorf("%w: run %q was not found", errRunNotFound, id)
		}
		return RunView{}, nil, fmt.Errorf("read transcript %s: %w", s.transcriptPathDisplay(id), err)
	}
	defer f.Close()
	var modTime time.Time
	if fi, serr := f.Stat(); serr == nil {
		modTime = fi.ModTime().UTC()
	}

	view := RunView{
		RunID: id, Mode: "live", Provider: "openai", Status: "interrupted",
		TranscriptPath: s.transcriptPathDisplay(id),
	}
	events := make([]Event, 0, 16)
	var seq int64
	foundEnd, modeSet := false, false

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), maxTranscriptLineBytes)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		rec, ok := parseRecordLine(line)
		if !ok {
			continue
		}
		ev, ok := makeEvent(seq+1, rec)
		if !ok {
			continue
		}
		seq = ev.Seq
		events = append(events, ev)

		switch ev.Type {
		case "run_start":
			var start struct {
				Agent  string            `json:"agent"`
				Model  string            `json:"model"`
				Base   string            `json:"base_url"`
				Task   string            `json:"task"`
				Labels map[string]string `json:"labels"`
			}
			if b, err := json.Marshal(ev.Data); err == nil {
				_ = json.Unmarshal(b, &start)
			}
			view.Agent, view.Model, view.BaseURL, view.Task = start.Agent, start.Model, start.Base, start.Task
			if t, ok := parseTranscriptTime(ev.Time); ok {
				view.StartedAt = t
			}
			if start.Labels != nil {
				view.ScenarioID = start.Labels["scenario_id"]
				view.ScenarioTitle = start.Labels["scenario_title"]
				if m := start.Labels["mode"]; m == "demo" || m == "live" {
					view.Mode = m
					modeSet = true
				}
			}
		case "run_end":
			foundEnd = true
			var sum harness.RunSummary
			parsed := false
			if b, err := json.Marshal(ev.Data); err == nil {
				if json.Unmarshal(b, &sum) == nil {
					parsed = true
				}
			}
			if t, ok := parseTranscriptTime(ev.Time); ok {
				view.EndedAt = &t
			}
			if parsed {
				cp := sum
				view.Summary = &cp
				view.Error = sum.Error
				view.Status = terminalStatus(&cp, false)
			} else {
				view.Status = "error"
				view.Error = "malformed run_end record in transcript"
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return RunView{}, nil, fmt.Errorf("read transcript %s: %w", s.transcriptPathDisplay(id), err)
	}
	if len(events) == 0 {
		return RunView{}, nil, fmt.Errorf("%w: run %q has no readable transcript records", errRunNotFound, id)
	}
	if !modeSet {
		if view.Model == harness.DemoModel || strings.HasPrefix(view.BaseURL, "demo://") {
			view.Mode = "demo"
		} else {
			view.Mode = "live"
		}
	}
	if view.Mode == "demo" {
		view.Provider = "demo"
	} else {
		view.Provider = "openai"
	}
	if view.StartedAt.IsZero() {
		if !modTime.IsZero() {
			view.StartedAt = modTime
		} else {
			view.StartedAt = s.now().UTC()
		}
	}
	if !foundEnd {
		view.Status = "interrupted"
		if view.Error == "" {
			view.Error = "interrupted: transcript has no run_end record"
		}
	}
	view.LastEventSeq = seq
	return view, events, nil
}

func (s *Server) listRuns() ([]RunView, *string, error) {
	s.mu.Lock()
	memPtrs := make(map[string]*runState, len(s.runs))
	for id, rs := range s.runs {
		memPtrs[id] = rs
	}
	activePtr := s.active
	s.mu.Unlock()

	views := make([]RunView, 0, len(memPtrs)+8)
	seen := make(map[string]bool, len(memPtrs))
	var activeID *string
	for id, rs := range memPtrs {
		rs.mu.Lock()
		view := cloneRunView(rs.view)
		rs.mu.Unlock()
		views = append(views, view)
		seen[id] = true
		if activePtr == rs && view.Status == "running" {
			v := id
			activeID = &v
		}
	}

	entries, err := os.ReadDir(s.transcriptDirAbs)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, fmt.Errorf("read transcript directory %s: %w", s.transcriptDir, err)
	}
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		name := ent.Name()
		if !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		id := strings.TrimSuffix(name, ".jsonl")
		if !validRunID(id) || seen[id] {
			continue
		}
		view, _, perr := s.parseTranscript(id)
		if perr != nil {
			continue
		}
		views = append(views, view)
		seen[id] = true
	}

	sort.SliceStable(views, func(i, j int) bool {
		if !views[i].StartedAt.Equal(views[j].StartedAt) {
			return views[i].StartedAt.After(views[j].StartedAt)
		}
		return views[i].RunID > views[j].RunID
	})
	const maxListed = 100
	if len(views) > maxListed {
		views = views[:maxListed]
	}
	return views, activeID, nil
}
