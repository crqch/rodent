package playground

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/crqch/rodent/internal/harness"
	"github.com/crqch/rodent/internal/harness/provider"
	"github.com/crqch/rodent/internal/harness/toolkit"
	"github.com/crqch/rodent/internal/policy"
)

const (
	defaultConfigRoot    = ".rodent/configs"
	defaultWorkspaceRoot = "."
)

var (
	errConfigNotFound = errors.New("config not found")
	errConfigExists   = errors.New("config already exists")
	errConfigReadOnly = errors.New("config is read-only")
)

// ModelDocument is the editable, browser-safe model section of a harness
// config. API key values and key-file paths are deliberately not part of it:
// live keys resolve server-side from the environment or the fallback 0600 file.
type ModelDocument struct {
	Provider       string                  `json:"provider,omitempty"` // openai (default) or demo
	BaseURL        string                  `json:"base_url,omitempty"`
	Model          string                  `json:"model,omitempty"`
	APIKeyEnv      string                  `json:"api_key_env,omitempty"`
	MaxTokens      int                     `json:"max_tokens,omitempty"`
	Temperature    *float64                `json:"temperature,omitempty"`
	TimeoutSeconds int                     `json:"timeout_seconds,omitempty"`
	MaxRetries     *int                    `json:"max_retries,omitempty"`
	DemoTurns      []provider.ScriptedTurn `json:"demo_turns,omitempty"`
}

// ConfigDocument is the browser-safe, editable representation of one strict
// harness config. It intentionally excludes policy.socket, transcript_dir,
// system_prompt_file, and model.api_key_file, which are server-managed
// (socket/transcript) or kept out of the browser (key/system-prompt files).
type ConfigDocument struct {
	ID                 string               `json:"id"`
	Agent              string               `json:"agent"`
	Task               string               `json:"task"`
	SystemPrompt       string               `json:"system_prompt"`
	Model              ModelDocument        `json:"model"`
	Tools              []toolkit.Spec       `json:"tools"`
	Limits             harness.LimitsConfig `json:"limits"`
	Workspace          string               `json:"workspace"`
	EphemeralWorkspace bool                 `json:"ephemeral_workspace"`
	DenialDetail       string               `json:"denial_detail"`
	UserAgent          string               `json:"user_agent,omitempty"`
}

// ConfigSummary is the compact library/template listing shape.
type ConfigSummary struct {
	ID         string     `json:"id"`
	Source     string     `json:"source"` // library | template
	Title      string     `json:"title"`
	Blurb      string     `json:"blurb,omitempty"`
	Lesson     string     `json:"lesson,omitempty"`
	Expected   []string   `json:"expected,omitempty"`
	Agent      string     `json:"agent"`
	Provider   string     `json:"provider"`
	Model      string     `json:"model"`
	Task       string     `json:"task,omitempty"`
	ToolsCount int        `json:"tools_count"`
	DemoTurns  int        `json:"demo_turns"`
	ReadOnly   bool       `json:"read_only"`
	UpdatedAt  *time.Time `json:"updated_at,omitempty"`
}

// ConfigListResponse lists the editable library and read-only starter
// templates, plus the roots that bound workbench file access.
type ConfigListResponse struct {
	Configs       []ConfigSummary `json:"configs"`
	Templates     []ConfigSummary `json:"templates"`
	ConfigRoot    string          `json:"config_root"`
	WorkspaceRoot string          `json:"workspace_root"`
	Warnings      []string        `json:"warnings,omitempty"`
}

type configKeyStatus struct {
	Available bool   `json:"available"`
	Source    string `json:"source"`
	Error     string `json:"error"`
}

type configValidationResponse struct {
	Valid         bool            `json:"valid"`
	Error         string          `json:"error,omitempty"`
	Key           configKeyStatus `json:"key"`
	DemoAvailable bool            `json:"demo_available"`
	LiveAvailable bool            `json:"live_available"`
	Provider      string          `json:"provider,omitempty"`
	Model         string          `json:"model,omitempty"`
	BaseURL       string          `json:"base_url,omitempty"`
}

type configDocumentRequest struct {
	Config ConfigDocument `json:"config"`
}

func copyFloatPtr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func copyIntPtr(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func docFromConfig(cfg *harness.Config, id string) ConfigDocument {
	tools := make([]toolkit.Spec, len(cfg.Tools))
	copy(tools, cfg.Tools)
	doc := ConfigDocument{
		ID:                 id,
		Agent:              cfg.Agent,
		Task:               cfg.Task,
		SystemPrompt:       cfg.SystemPrompt,
		Tools:              tools,
		Limits:             cfg.Limits,
		Workspace:          filepath.ToSlash(cfg.Workspace),
		EphemeralWorkspace: cfg.EphemeralWorkspace,
		DenialDetail:       cfg.DenialDetail,
		UserAgent:          cfg.UserAgent,
		Model: ModelDocument{
			Provider:       cfg.Model.Provider,
			BaseURL:        cfg.Model.BaseURL,
			Model:          cfg.Model.Model,
			APIKeyEnv:      cfg.Model.APIKeyEnv,
			MaxTokens:      cfg.Model.MaxTokens,
			Temperature:    copyFloatPtr(cfg.Model.Temperature),
			TimeoutSeconds: cfg.Model.TimeoutSeconds,
			MaxRetries:     copyIntPtr(cfg.Model.MaxRetries),
			DemoTurns:      append([]provider.ScriptedTurn(nil), cfg.Model.DemoTurns...),
		},
	}
	return doc
}

// validateWorkbenchFields rejects file references and other fields that the
// workbench deliberately keeps outside browser control.
func validateWorkbenchDoc(doc *ConfigDocument) error {
	if doc == nil {
		return errors.New("config is required")
	}
	if strings.TrimSpace(doc.Agent) == "" {
		return errors.New("agent is required")
	}
	if strings.TrimSpace(doc.SystemPrompt) == "" {
		return errors.New("system_prompt is required (workbench configs use an inline system prompt)")
	}
	if strings.ContainsRune(doc.SystemPrompt, 0) || strings.ContainsRune(doc.Task, 0) {
		return errors.New("config text must not contain NUL bytes")
	}
	return nil
}

// resolveWorkspace constrains a browser-supplied workspace to a relative
// directory inside the server's approved workspace root (symlinks included).
func (s *Server) resolveWorkspace(raw string) (display, resolved string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", nil
	}
	if strings.ContainsRune(raw, 0) {
		return "", "", errors.New("workspace path contains a NUL byte")
	}
	clean := filepath.Clean(filepath.FromSlash(raw))
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("workspace must be a relative path inside %s (got %q)", s.workspaceRoot, raw)
	}
	candidate := filepath.Join(s.workspaceRootAbs, clean)
	absCandidate, err := filepath.Abs(candidate)
	if err != nil {
		return "", "", fmt.Errorf("resolve workspace %q: %w", raw, err)
	}
	rootResolved := s.workspaceRootAbs
	if r, e := filepath.EvalSymlinks(s.workspaceRootAbs); e == nil {
		rootResolved = r
	}
	rel, err := filepath.Rel(rootResolved, absCandidate)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("workspace must stay inside %s", s.workspaceRoot)
	}
	fi, err := os.Stat(absCandidate)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", "", fmt.Errorf("workspace not found inside %s: %s", s.workspaceRoot, raw)
		}
		return "", "", fmt.Errorf("workspace %s: %w", raw, err)
	}
	if !fi.IsDir() {
		return "", "", fmt.Errorf("workspace %s is not a directory", raw)
	}
	realPath, err := filepath.EvalSymlinks(absCandidate)
	if err != nil {
		return "", "", fmt.Errorf("resolve workspace %s: %w", raw, err)
	}
	relReal, err := filepath.Rel(rootResolved, realPath)
	if err != nil || relReal == ".." || strings.HasPrefix(relReal, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("workspace must stay inside %s", s.workspaceRoot)
	}
	return filepath.ToSlash(clean), realPath, nil
}

// buildWorkbenchConfig validates a document and converts it into the strict
// harness config used for validation, saving, and running. Runtime socket,
// transcript directory, and workspace resolution are pinned by the server.
func (s *Server) buildWorkbenchConfig(doc *ConfigDocument) (*harness.Config, error) {
	if err := validateWorkbenchDoc(doc); err != nil {
		return nil, err
	}
	_, workspaceAbs, err := s.resolveWorkspace(doc.Workspace)
	if err != nil {
		return nil, err
	}
	cfg := &harness.Config{
		Agent:              strings.TrimSpace(doc.Agent),
		SystemPrompt:       doc.SystemPrompt,
		Task:               doc.Task,
		Tools:              append([]toolkit.Spec(nil), doc.Tools...),
		Limits:             doc.Limits,
		Workspace:          workspaceAbs,
		EphemeralWorkspace: doc.EphemeralWorkspace,
		DenialDetail:       doc.DenialDetail,
		UserAgent:          doc.UserAgent,
		Policy: harness.PolicyConfig{
			Socket:          s.socketPath,
			MaxPayloadBytes: harness.DefaultMaxPayload,
		},
		TranscriptDir: s.transcriptDir,
		Model: harness.ModelConfig{
			Provider:       doc.Model.Provider,
			BaseURL:        doc.Model.BaseURL,
			Model:          doc.Model.Model,
			APIKeyEnv:      doc.Model.APIKeyEnv,
			MaxTokens:      doc.Model.MaxTokens,
			Temperature:    copyFloatPtr(doc.Model.Temperature),
			TimeoutSeconds: doc.Model.TimeoutSeconds,
			MaxRetries:     copyIntPtr(doc.Model.MaxRetries),
			DemoTurns:      append([]provider.ScriptedTurn(nil), doc.Model.DemoTurns...),
		},
	}
	if err := cfg.ApplyDefaults(); err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	// resolveWorkspace already checked the workspace. toolkit.Build validates
	// adapter-specific options and workspace-bound adapters.
	if _, err := toolkit.Build(cfg.Tools, toolkit.Options{Workspace: cfg.Workspace}); err != nil {
		return nil, fmt.Errorf("tools: %w", err)
	}
	return cfg, nil
}

// canonicalConfigBytes produces a strict, CLI-runnable harness config file
// with defaults filled and server-managed paths set to portable defaults.
func (s *Server) canonicalConfigBytes(doc *ConfigDocument) ([]byte, error) {
	cfg, err := s.buildWorkbenchConfig(doc)
	if err != nil {
		return nil, err
	}
	displayWS, _, err := s.resolveWorkspace(doc.Workspace)
	if err != nil {
		return nil, err
	}
	save := *cfg
	save.Workspace = displayWS
	save.Policy = harness.PolicyConfig{Socket: policy.DefaultSocketPath, MaxPayloadBytes: harness.DefaultMaxPayload}
	save.TranscriptDir = harness.DefaultTranscriptDir
	save.SystemPromptFile = ""
	save.Model.APIKeyFile = ""
	if save.Tools == nil {
		save.Tools = []toolkit.Spec{}
	}
	b, err := json.MarshalIndent(&save, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode config: %w", err)
	}
	return append(b, '\n'), nil
}

func (s *Server) libraryConfigPath(id string) string {
	return filepath.Join(s.configRootAbs, id+".json")
}

func (s *Server) readLibraryConfig(id string) (ConfigDocument, time.Time, error) {
	if !scenarioIDRe.MatchString(id) {
		return ConfigDocument{}, time.Time{}, errConfigNotFound
	}
	path := s.libraryConfigPath(id)
	fi, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ConfigDocument{}, time.Time{}, errConfigNotFound
		}
		return ConfigDocument{}, time.Time{}, fmt.Errorf("stat config %s: %w", id, err)
	}
	if fi.IsDir() {
		return ConfigDocument{}, time.Time{}, fmt.Errorf("config %s is a directory", id)
	}
	if fi.Size() > maxRequestBodyBytes {
		return ConfigDocument{}, time.Time{}, fmt.Errorf("config %s is too large", id)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ConfigDocument{}, time.Time{}, fmt.Errorf("read config %s: %w", id, err)
	}
	cfg, err := harness.ParseConfig(data, id+".json")
	if err != nil {
		return ConfigDocument{}, time.Time{}, err
	}
	if strings.TrimSpace(cfg.SystemPromptFile) != "" {
		return ConfigDocument{}, time.Time{}, fmt.Errorf("config %s uses system_prompt_file; move the prompt inline to edit it in the workbench", id)
	}
	if strings.TrimSpace(cfg.Model.APIKeyFile) != "" {
		return ConfigDocument{}, time.Time{}, fmt.Errorf("config %s uses model.api_key_file; key-file paths stay outside the workbench (use $%s or ~/.config/rodent/opencode.key)", id, cfg.Model.APIKeyEnv)
	}
	return docFromConfig(cfg, id), fi.ModTime().UTC(), nil
}

func summaryFromDoc(doc ConfigDocument, source, title, blurb, lesson string, expected []string, readOnly bool, updated *time.Time) ConfigSummary {
	if title == "" {
		title = doc.ID
	}
	providerName := doc.Model.Provider
	if providerName == "" {
		providerName = "openai"
	}
	modelName := doc.Model.Model
	if modelName == "" {
		if providerName == "demo" {
			modelName = harness.DemoModel
		} else {
			modelName = harness.DefaultModel
		}
	}
	exp := make([]string, len(expected))
	copy(exp, expected)
	return ConfigSummary{
		ID: doc.ID, Source: source, Title: title, Blurb: blurb, Lesson: lesson, Expected: exp,
		Agent: doc.Agent, Provider: providerName, Model: modelName, Task: doc.Task,
		ToolsCount: len(doc.Tools), DemoTurns: len(doc.Model.DemoTurns), ReadOnly: readOnly, UpdatedAt: updated,
	}
}

func (s *Server) templateSummary(entry *scenarioEntry) ConfigSummary {
	doc := docFromConfig(entry.cfg, entry.Scenario.ID)
	return summaryFromDoc(doc, "template", entry.Scenario.Title, entry.Scenario.Blurb, entry.Scenario.Lesson, entry.Scenario.Expected, true, nil)
}

func (s *Server) librarySummary(doc ConfigDocument, updated time.Time) ConfigSummary {
	u := updated.UTC()
	return summaryFromDoc(doc, "library", doc.ID, "", "", nil, false, &u)
}

// listConfigs scans the managed library and returns starter templates. Invalid
// or un-editable hand-written files are reported as warnings instead of
// breaking the whole listing.
func (s *Server) listConfigs() (ConfigListResponse, error) {
	resp := ConfigListResponse{
		Configs:       make([]ConfigSummary, 0),
		Templates:     make([]ConfigSummary, 0, len(s.scenarios)),
		ConfigRoot:    s.configRoot,
		WorkspaceRoot: s.workspaceRoot,
	}
	entries, err := os.ReadDir(s.configRootAbs)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return resp, fmt.Errorf("read config root %s: %w", s.configRoot, err)
	}
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		name := ent.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		if !scenarioIDRe.MatchString(id) {
			resp.Warnings = append(resp.Warnings, fmt.Sprintf("%s: invalid config id (use lowercase letters, digits, hyphens)", name))
			continue
		}
		doc, updated, rerr := s.readLibraryConfig(id)
		if rerr != nil {
			resp.Warnings = append(resp.Warnings, fmt.Sprintf("%s: %v", name, rerr))
			continue
		}
		resp.Configs = append(resp.Configs, s.librarySummary(doc, updated))
	}
	sort.Slice(resp.Configs, func(i, j int) bool { return resp.Configs[i].ID < resp.Configs[j].ID })
	for i := range s.scenarios {
		resp.Templates = append(resp.Templates, s.templateSummary(&s.scenarios[i]))
	}
	return resp, nil
}

// loadConfigByID resolves an editable library config first, then a read-only
// starter template.
func (s *Server) loadConfigByID(id string) (ConfigDocument, ConfigSummary, bool, error) {
	id = strings.TrimSpace(id)
	if !scenarioIDRe.MatchString(id) {
		return ConfigDocument{}, ConfigSummary{}, false, fmt.Errorf("%w: %q", errConfigNotFound, id)
	}
	if doc, updated, err := s.readLibraryConfig(id); err == nil {
		return doc, s.librarySummary(doc, updated), false, nil
	} else if !errors.Is(err, errConfigNotFound) {
		return ConfigDocument{}, ConfigSummary{}, false, err
	}
	if entry := s.scenarioByID[id]; entry != nil {
		doc := docFromConfig(entry.cfg, id)
		return doc, s.templateSummary(entry), true, nil
	}
	return ConfigDocument{}, ConfigSummary{}, false, fmt.Errorf("%w: %q", errConfigNotFound, id)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create directory: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp config: %w", err)
	}
	name := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(name)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp config: %w", err)
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("replace config: %w", err)
	}
	cleanup = false
	return nil
}

func (s *Server) createConfig(doc *ConfigDocument) (ConfigDocument, ConfigSummary, error) {
	id := strings.TrimSpace(doc.ID)
	if !scenarioIDRe.MatchString(id) {
		return ConfigDocument{}, ConfigSummary{}, fmt.Errorf("config id must match ^[a-z0-9][a-z0-9-]{0,63}$ (got %q)", id)
	}
	doc.ID = id
	if s.scenarioByID[id] != nil {
		return ConfigDocument{}, ConfigSummary{}, fmt.Errorf("%w: %q is a starter template id; choose a different id", errConfigExists, id)
	}
	if _, err := os.Stat(s.libraryConfigPath(id)); err == nil {
		return ConfigDocument{}, ConfigSummary{}, fmt.Errorf("%w: %q", errConfigExists, id)
	} else if !errors.Is(err, os.ErrNotExist) {
		return ConfigDocument{}, ConfigSummary{}, fmt.Errorf("inspect config %s: %w", id, err)
	}
	data, err := s.canonicalConfigBytes(doc)
	if err != nil {
		return ConfigDocument{}, ConfigSummary{}, err
	}
	if err := writeFileAtomic(s.libraryConfigPath(id), data, 0o644); err != nil {
		return ConfigDocument{}, ConfigSummary{}, err
	}
	cfg, err := harness.ParseConfig(data, id+".json")
	if err != nil {
		return ConfigDocument{}, ConfigSummary{}, fmt.Errorf("verify saved config: %w", err)
	}
	saved := docFromConfig(cfg, id)
	return saved, s.librarySummary(saved, s.now().UTC()), nil
}

func (s *Server) updateConfig(id string, doc *ConfigDocument) (ConfigDocument, ConfigSummary, error) {
	id = strings.TrimSpace(id)
	if !scenarioIDRe.MatchString(id) {
		return ConfigDocument{}, ConfigSummary{}, errConfigNotFound
	}
	if bodyID := strings.TrimSpace(doc.ID); bodyID != "" && bodyID != id {
		return ConfigDocument{}, ConfigSummary{}, fmt.Errorf("config id %q does not match path %q", bodyID, id)
	}
	doc.ID = id
	path := s.libraryConfigPath(id)
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if s.scenarioByID[id] != nil {
				return ConfigDocument{}, ConfigSummary{}, fmt.Errorf("%w: %q is a starter template; duplicate it to a new id to edit", errConfigReadOnly, id)
			}
			return ConfigDocument{}, ConfigSummary{}, fmt.Errorf("%w: %q", errConfigNotFound, id)
		}
		return ConfigDocument{}, ConfigSummary{}, fmt.Errorf("inspect config %s: %w", id, err)
	}
	data, err := s.canonicalConfigBytes(doc)
	if err != nil {
		return ConfigDocument{}, ConfigSummary{}, err
	}
	if err := writeFileAtomic(path, data, 0o644); err != nil {
		return ConfigDocument{}, ConfigSummary{}, err
	}
	cfg, err := harness.ParseConfig(data, id+".json")
	if err != nil {
		return ConfigDocument{}, ConfigSummary{}, fmt.Errorf("verify saved config: %w", err)
	}
	saved := docFromConfig(cfg, id)
	return saved, s.librarySummary(saved, s.now().UTC()), nil
}

func (s *Server) deleteConfig(id string) error {
	id = strings.TrimSpace(id)
	if !scenarioIDRe.MatchString(id) {
		return errConfigNotFound
	}
	path := s.libraryConfigPath(id)
	err := os.Remove(path)
	if err == nil {
		return nil
	}
	if errors.Is(err, os.ErrNotExist) {
		if s.scenarioByID[id] != nil {
			return fmt.Errorf("%w: %q is a read-only starter template", errConfigReadOnly, id)
		}
		return fmt.Errorf("%w: %q", errConfigNotFound, id)
	}
	return fmt.Errorf("delete config %s: %w", id, err)
}

func (s *Server) validationForDoc(doc *ConfigDocument) configValidationResponse {
	cfg, err := s.buildWorkbenchConfig(doc)
	if err != nil {
		return configValidationResponse{Valid: false, Error: err.Error()}
	}
	out := configValidationResponse{
		Valid:         true,
		Provider:      cfg.Model.Provider,
		Model:         cfg.Model.Model,
		BaseURL:       cfg.Model.BaseURL,
		DemoAvailable: len(cfg.Model.DemoTurns) > 0,
	}
	if cfg.Model.Provider == "openai" {
		_, source, keyErr := harness.ResolveAPIKey(cfg)
		if keyErr == nil {
			out.Key.Available = true
			out.Key.Source = source
			out.LiveAvailable = true
		} else {
			out.Key.Error = keyErr.Error()
		}
	}
	return out
}

// ---------------------------------------------------------------- HTTP handlers

func decodeConfigRequest(w http.ResponseWriter, r *http.Request) (ConfigDocument, bool) {
	var req configDocumentRequest
	body := http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeAPIError(w, http.StatusBadRequest, "invalid_request", "request body is too large")
			return ConfigDocument{}, false
		}
		writeAPIError(w, http.StatusBadRequest, "invalid_request", "invalid JSON request: "+err.Error())
		return ConfigDocument{}, false
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", "request body must contain exactly one JSON object")
		return ConfigDocument{}, false
	}
	return req.Config, true
}

func (s *Server) handleConfigsList(w http.ResponseWriter, _ *http.Request) {
	resp, err := s.listConfigs()
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "internal_error", "could not list configs: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) writeConfigError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errConfigNotFound):
		writeAPIError(w, http.StatusNotFound, "config_not_found", err.Error())
	case errors.Is(err, errConfigExists):
		writeAPIError(w, http.StatusConflict, "config_exists", err.Error())
	case errors.Is(err, errConfigReadOnly):
		writeAPIError(w, http.StatusConflict, "config_read_only", err.Error())
	default:
		writeAPIError(w, http.StatusBadRequest, "invalid_config", err.Error())
	}
}

func (s *Server) handleConfigGet(w http.ResponseWriter, _ *http.Request, id string) {
	doc, summary, readonly, err := s.loadConfigByID(id)
	if err != nil {
		s.writeConfigError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"config": doc, "summary": summary, "readonly": readonly,
	})
}

func (s *Server) handleConfigValidate(w http.ResponseWriter, r *http.Request) {
	doc, ok := decodeConfigRequest(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.validationForDoc(&doc))
}

func (s *Server) handleConfigCreate(w http.ResponseWriter, r *http.Request) {
	doc, ok := decodeConfigRequest(w, r)
	if !ok {
		return
	}
	saved, summary, err := s.createConfig(&doc)
	if err != nil {
		switch {
		case errors.Is(err, errConfigExists):
			writeAPIError(w, http.StatusConflict, "config_exists", err.Error())
		default:
			writeAPIError(w, http.StatusBadRequest, "invalid_config", err.Error())
		}
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"config": saved, "summary": summary})
}

func (s *Server) handleConfigUpdate(w http.ResponseWriter, r *http.Request, id string) {
	doc, ok := decodeConfigRequest(w, r)
	if !ok {
		return
	}
	saved, summary, err := s.updateConfig(id, &doc)
	if err != nil {
		s.writeConfigError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"config": saved, "summary": summary})
}

func (s *Server) handleConfigDelete(w http.ResponseWriter, _ *http.Request, id string) {
	if err := s.deleteConfig(id); err != nil {
		s.writeConfigError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (s *Server) handleConfigExport(w http.ResponseWriter, r *http.Request) {
	doc, ok := decodeConfigRequest(w, r)
	if !ok {
		return
	}
	id := strings.TrimSpace(doc.ID)
	if id != "" && !scenarioIDRe.MatchString(id) {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", fmt.Sprintf("invalid config id %q", id))
		return
	}
	data, err := s.canonicalConfigBytes(&doc)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_config", err.Error())
		return
	}
	name := id
	if name == "" {
		name = "rodent-config"
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name+".json"))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}
