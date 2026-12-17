package playground

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crqch/rodent/internal/harness"
	"github.com/crqch/rodent/internal/harness/provider"
	"github.com/crqch/rodent/internal/harness/toolkit"
)

func sampleConfigDoc(id, workspace string) ConfigDocument {
	return ConfigDocument{
		ID:           id,
		Agent:        "scout",
		Task:         "Run the demo checks.",
		SystemPrompt: "You are a test agent. Every tool call travels through rodentd.",
		Model: ModelDocument{
			Provider:       "openai",
			BaseURL:        "https://opencode.ai/inference/go/openai/v1",
			Model:          "deepseek-v4.1-flash",
			APIKeyEnv:      "OPENCODE_API_KEY",
			MaxTokens:      1200,
			TimeoutSeconds: 10,
			DemoTurns: []provider.ScriptedTurn{
				{ToolCalls: []provider.ToolCall{{ID: "c1", Name: "web_search", Arguments: `{"input":"hello"}`}}},
				{Content: "Demo done."},
			},
		},
		Tools: []toolkit.Spec{
			{Name: "web_search", Service: "web.search.atlas.rodent", Adapter: "synthetic", Description: "search", Reply: "results for {input}"},
		},
		Limits: harness.LimitsConfig{
			MaxTurns: 6, MaxToolCalls: 10, MaxTotalTokens: 60000, MaxAllowanceUSD: 2, MaxWallSeconds: 60,
		},
		Workspace:    workspace,
		DenialDetail: "code",
	}
}

func newWorkbenchTestServer(t *testing.T, root, sock, state, transcript, configRoot, workspaceRoot string) (*Server, *httptest.Server, *http.Client) {
	t.Helper()
	srv, err := New(Options{
		Version: "test-version", ScenarioRoot: root, StatePath: state,
		TranscriptDir: transcript, SocketPath: sock,
		ConfigRoot: configRoot, WorkspaceRoot: workspaceRoot,
	})
	if err != nil {
		t.Fatalf("playground.New: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() { ts.Close(); srv.Close() })
	return srv, ts, authTestClient(t, ts, srv)
}

func TestWorkbenchConfigLibraryAndTemplates(t *testing.T) {
	isolateKeys(t)
	root := writeScenarioRoot(t, "")
	configRoot := filepath.Join(t.TempDir(), "configs")
	workspaceRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspaceRoot, "workspace"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, ts, client := newWorkbenchTestServer(t, root, filepath.Join(t.TempDir(), "missing.sock"),
		filepath.Join(t.TempDir(), "state.json"), t.TempDir(), configRoot, workspaceRoot)

	// Empty library + starter templates.
	resp, data := doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/configs", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("configs status = %d body=%s", resp.StatusCode, data)
	}
	list := decodeBody[ConfigListResponse](t, data)
	if len(list.Configs) != 0 || len(list.Templates) != 2 {
		t.Fatalf("initial config list = %+v", list)
	}
	if list.ConfigRoot != filepath.ToSlash(configRoot) || list.WorkspaceRoot != filepath.ToSlash(workspaceRoot) {
		t.Fatalf("roots = %q %q", list.ConfigRoot, list.WorkspaceRoot)
	}
	tpl := list.Templates[0]
	if tpl.ID != "demo-scenario" || tpl.Source != "template" || !tpl.ReadOnly || tpl.Title != "Scout · Demo checks" ||
		tpl.Agent != "scout" || tpl.DemoTurns != 3 || tpl.ToolsCount != 2 {
		t.Fatalf("template summary = %+v", tpl)
	}

	// Template details are read-only and contain no server paths/key refs.
	resp, data = doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/configs/demo-scenario", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get template status = %d body=%s", resp.StatusCode, data)
	}
	gotTpl := decodeBody[struct {
		Config   ConfigDocument `json:"config"`
		Summary  ConfigSummary  `json:"summary"`
		Readonly bool           `json:"readonly"`
	}](t, data)
	if !gotTpl.Readonly || gotTpl.Config.ID != "demo-scenario" || gotTpl.Config.Model.Provider != "openai" ||
		gotTpl.Config.Model.APIKeyEnv != "OPENCODE_API_KEY" || len(gotTpl.Config.Tools) != 2 || len(gotTpl.Config.Model.DemoTurns) != 3 {
		t.Fatalf("template detail = %+v", gotTpl)
	}
	for _, forbidden := range []string{"api_key_file", "system_prompt_file", "transcript_dir", "socket"} {
		if strings.Contains(string(data), forbidden) {
			t.Fatalf("template detail leaked %q: %s", forbidden, data)
		}
	}

	// Create a library config from our own document.
	doc := sampleConfigDoc("my-scout", "workspace")
	resp, data = doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/configs", map[string]any{"config": doc}, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create status = %d body=%s", resp.StatusCode, data)
	}
	created := decodeBody[struct {
		Config  ConfigDocument `json:"config"`
		Summary ConfigSummary  `json:"summary"`
	}](t, data)
	if created.Config.ID != "my-scout" || created.Config.Workspace != "workspace" ||
		created.Config.DenialDetail != "code" || created.Config.Limits.MaxTurns != 6 ||
		created.Config.Model.DemoTurns == nil || len(created.Config.Model.DemoTurns) != 2 ||
		created.Summary.Source != "library" || created.Summary.Title != "my-scout" || created.Summary.ReadOnly {
		t.Fatalf("created = %+v", created)
	}

	// Saved file is a strict, CLI-loadable harness config without workbench-only fields.
	savedPath := filepath.Join(configRoot, "my-scout.json")
	rawSaved, err := os.ReadFile(savedPath)
	if err != nil {
		t.Fatalf("read saved config: %v", err)
	}
	var savedMap map[string]any
	if err := json.Unmarshal(rawSaved, &savedMap); err != nil {
		t.Fatalf("saved config is not an object: %v", err)
	}
	if _, hasID := savedMap["id"]; hasID {
		t.Fatalf("saved config should not contain a top-level id:\n%s", rawSaved)
	}
	for _, forbidden := range []string{"api_key_file", "system_prompt_file"} {
		if strings.Contains(string(rawSaved), forbidden) {
			t.Fatalf("saved config contains %q:\n%s", forbidden, rawSaved)
		}
	}
	cliCfg, err := harness.LoadConfig(savedPath)
	if err != nil {
		t.Fatalf("saved config is not CLI-loadable: %v\n%s", err, rawSaved)
	}
	if cliCfg.Agent != "scout" || cliCfg.Workspace != "workspace" || cliCfg.Model.Provider != "openai" ||
		cliCfg.Policy.Socket != ".rodent/rodentd.sock" || cliCfg.TranscriptDir != ".rodent/runs" {
		t.Fatalf("saved CLI config = %+v", cliCfg)
	}
	if _, err := toolkit.Build(cliCfg.Tools, toolkit.Options{}); err != nil {
		t.Fatalf("saved tools do not build: %v", err)
	}

	// Duplicate create is rejected; template ids are reserved.
	resp, data = doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/configs", map[string]any{"config": doc}, nil)
	expectError(t, resp, data, http.StatusConflict, "config_exists", "my-scout")
	dupTemplate := sampleConfigDoc("demo-scenario", "")
	resp, data = doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/configs", map[string]any{"config": dupTemplate}, nil)
	expectError(t, resp, data, http.StatusConflict, "config_exists", "starter template")
	badID := sampleConfigDoc("BAD ID", "")
	resp, data = doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/configs", map[string]any{"config": badID}, nil)
	expectError(t, resp, data, http.StatusBadRequest, "invalid_config", "config id")

	// Library listing includes the saved config.
	resp, data = doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/configs", nil, nil)
	list = decodeBody[ConfigListResponse](t, data)
	if len(list.Configs) != 1 || list.Configs[0].ID != "my-scout" || list.Configs[0].Source != "library" ||
		list.Configs[0].ReadOnly || list.Configs[0].UpdatedAt == nil || list.Configs[0].DemoTurns != 2 ||
		list.Configs[0].ToolsCount != 1 {
		t.Fatalf("library list = %+v", list.Configs)
	}

	// Update library config.
	update := doc
	update.Task = "Updated task."
	update.Tools = append(update.Tools, toolkit.Spec{Name: "echo", Service: "shell.exec.atlas.rodent", Adapter: "synthetic", Reply: "echo {input}"})
	resp, data = doRequest(t, client, http.MethodPut, ts.URL+"/api/v1/configs/my-scout", map[string]any{"config": update}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("update status = %d body=%s", resp.StatusCode, data)
	}
	updated := decodeBody[struct {
		Config  ConfigDocument `json:"config"`
		Summary ConfigSummary  `json:"summary"`
	}](t, data)
	if updated.Config.Task != "Updated task." || len(updated.Config.Tools) != 2 || updated.Summary.ToolsCount != 2 {
		t.Fatalf("updated = %+v", updated)
	}
	// Updating or deleting a template is refused.
	resp, data = doRequest(t, client, http.MethodPut, ts.URL+"/api/v1/configs/demo-scenario", map[string]any{"config": sampleConfigDoc("", "")}, nil)
	expectError(t, resp, data, http.StatusConflict, "config_read_only", "template")
	resp, data = doRequest(t, client, http.MethodDelete, ts.URL+"/api/v1/configs/demo-scenario", nil, nil)
	expectError(t, resp, data, http.StatusConflict, "config_read_only", "template")
	// ID mismatch in body is rejected.
	mismatch := doc
	mismatch.ID = "other-id"
	resp, data = doRequest(t, client, http.MethodPut, ts.URL+"/api/v1/configs/my-scout", map[string]any{"config": mismatch}, nil)
	expectError(t, resp, data, http.StatusBadRequest, "invalid_config", "does not match")

	// Export returns a strict config attachment parseable by harness.ParseConfig.
	resp, data = doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/configs/export", map[string]any{"config": update}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("export status = %d body=%s", resp.StatusCode, data)
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.Contains(cd, `filename="my-scout.json"`) {
		t.Fatalf("Content-Disposition = %q", cd)
	}
	exportedCfg, err := harness.ParseConfig(data, "export.json")
	if err != nil || exportedCfg.Task != "Updated task." || len(exportedCfg.Tools) != 2 {
		t.Fatalf("export parse cfg=%+v err=%v", exportedCfg, err)
	}

	// Delete library config, then confirm it is gone and templates remain.
	resp, data = doRequest(t, client, http.MethodDelete, ts.URL+"/api/v1/configs/my-scout", nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(data), `"deleted":true`) {
		t.Fatalf("delete status = %d body=%s", resp.StatusCode, data)
	}
	if _, err := os.Stat(savedPath); !os.IsNotExist(err) {
		t.Fatalf("saved config still exists after delete: %v", err)
	}
	resp, data = doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/configs/my-scout", nil, nil)
	expectError(t, resp, data, http.StatusNotFound, "config_not_found", "my-scout")
	resp, data = doRequest(t, client, http.MethodDelete, ts.URL+"/api/v1/configs/my-scout", nil, nil)
	expectError(t, resp, data, http.StatusNotFound, "config_not_found", "my-scout")
}

func TestWorkbenchConfigValidationAndPathGuards(t *testing.T) {
	isolateKeys(t)
	root := writeScenarioRoot(t, "")
	configRoot := filepath.Join(t.TempDir(), "configs")
	workspaceRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspaceRoot, "workspace"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(workspaceRoot, "escape-link")); err != nil {
		t.Fatal(err)
	}
	_, ts, client := newWorkbenchTestServer(t, root, filepath.Join(t.TempDir(), "missing.sock"),
		filepath.Join(t.TempDir(), "state.json"), t.TempDir(), configRoot, workspaceRoot)

	validate := func(doc ConfigDocument) configValidationResponse {
		t.Helper()
		resp, data := doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/configs/validate", map[string]any{"config": doc}, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("validate status = %d body=%s", resp.StatusCode, data)
		}
		return decodeBody[configValidationResponse](t, data)
	}

	good := sampleConfigDoc("check-me", "workspace")
	res := validate(good)
	if !res.Valid || !res.DemoAvailable || res.Provider != "openai" || res.Model != "deepseek-v4.1-flash" {
		t.Fatalf("valid doc validation = %+v", res)
	}
	// Key availability follows the config's api_key_env; default env is unset.
	if res.LiveAvailable || res.Key.Available || !strings.Contains(res.Key.Error, "OPENCODE_API_KEY") {
		t.Fatalf("unset key validation = %+v", res)
	}
	t.Setenv("CUSTOM_OPENCODE_KEY", "custom-live-key")
	custom := good
	custom.Model = good.Model
	custom.Model.APIKeyEnv = "CUSTOM_OPENCODE_KEY"
	res = validate(custom)
	if !res.Valid || !res.LiveAvailable || !res.Key.Available || res.Key.Source != "env CUSTOM_OPENCODE_KEY" || res.Key.Error != "" {
		t.Fatalf("custom key validation = %+v", res)
	}
	if strings.Contains(res.Key.Source+res.Key.Error, "custom-live-key") {
		t.Fatal("validation leaked key value")
	}

	// Invalid fields and unsafe paths fail without touching the library.
	cases := []struct {
		name string
		doc  ConfigDocument
		want string
	}{
		{"empty agent", func() ConfigDocument { d := good; d.Agent = " "; return d }(), "agent is required"},
		{"empty prompt", func() ConfigDocument { d := good; d.SystemPrompt = ""; return d }(), "system_prompt"},
		{"absolute workspace", func() ConfigDocument { d := good; d.Workspace = outside; return d }(), "relative path"},
		{"parent traversal", func() ConfigDocument { d := good; d.Workspace = "../outside"; return d }(), "relative path"},
		{"symlink escape", func() ConfigDocument { d := good; d.Workspace = "escape-link"; return d }(), "inside"},
		{"missing workspace", func() ConfigDocument { d := good; d.Workspace = "missing"; return d }(), "workspace not found"},
		{"ephemeral without workspace", func() ConfigDocument { d := good; d.Workspace = ""; d.EphemeralWorkspace = true; return d }(), "ephemeral_workspace"},
		{"bad adapter", func() ConfigDocument {
			d := good
			d.Tools = []toolkit.Spec{{Name: "x", Service: "web.search.atlas.rodent", Adapter: "shell"}}
			return d
		}(), "unknown adapter"},
		{"cmd without allowlist", func() ConfigDocument {
			d := good
			d.Tools = []toolkit.Spec{{Name: "run", Service: "web.search.atlas.rodent", Adapter: "cmd.run"}}
			return d
		}(), "allowed_programs"},
		{"bad provider", func() ConfigDocument { d := good; d.Model.Provider = "claude"; return d }(), "unsupported model.provider"},
		{"demo provider no turns", func() ConfigDocument {
			d := good
			d.Model.Provider = "demo"
			d.Model.DemoTurns = nil
			return d
		}(), "demo_turns is required"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := validate(tc.doc)
			if r.Valid || !strings.Contains(r.Error, tc.want) {
				t.Fatalf("validate = %+v, want error containing %q", r, tc.want)
			}
			resp, data := doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/configs", map[string]any{"config": tc.doc}, nil)
			expectError(t, resp, data, http.StatusBadRequest, "invalid_config", tc.want)
		})
	}

	// Unknown fields are rejected by strict decoding (key/system-prompt file paths).
	rawBody := `{"config":{"id":"x","agent":"scout","system_prompt":"p","model":{"provider":"openai","api_key_file":"/tmp/key"},"tools":[],"limits":{},"task":"t"}}`
	resp, data := doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/configs/validate", rawBody, nil)
	expectError(t, resp, data, http.StatusBadRequest, "invalid_request", "api_key_file")
	rawBody = `{"config":{"id":"x","agent":"scout","system_prompt_file":"/etc/passwd","task":"t","model":{"provider":"openai"},"tools":[],"limits":{}}}`
	resp, data = doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/configs/validate", rawBody, nil)
	expectError(t, resp, data, http.StatusBadRequest, "invalid_request", "system_prompt_file")

	// Hand-written config files with key-file/system-prompt-file references are
	// skipped from the library listing with a warning.
	os.MkdirAll(configRoot, 0o755)
	badFile := `{"agent":"scout","system_prompt":"p","task":"t","tools":[],"limits":{"max_turns":2,"max_tool_calls":2,"max_wall_seconds":10},"model":{"provider":"openai","api_key_file":"/tmp/key"}}`
	if err := os.WriteFile(filepath.Join(configRoot, "legacy.json"), []byte(badFile), 0o644); err != nil {
		t.Fatal(err)
	}
	resp, data = doRequest(t, client, http.MethodGet, ts.URL+"/api/v1/configs", nil, nil)
	list := decodeBody[ConfigListResponse](t, data)
	if len(list.Configs) != 0 || len(list.Warnings) != 1 || !strings.Contains(list.Warnings[0], "api_key_file") {
		t.Fatalf("warning list = %+v", list)
	}

	// Demo provider configs validate as demo-only; no live key required.
	demoOnly := sampleConfigDoc("demo-only", "")
	demoOnly.Model.Provider = "demo"
	demoOnly.Model.APIKeyEnv = ""
	res = validate(demoOnly)
	if !res.Valid || !res.DemoAvailable || res.LiveAvailable || res.Key.Available || res.Provider != "demo" {
		t.Fatalf("demo-only validation = %+v", res)
	}
}

func TestWorkbenchInlineRunAndTemplateRun(t *testing.T) {
	isolateKeys(t)
	root := writeScenarioRoot(t, "")
	sock, state := startTestDaemon(t)
	configRoot := filepath.Join(t.TempDir(), "configs")
	workspaceRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspaceRoot, "workspace"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, ts, client := newWorkbenchTestServer(t, root, sock, state, t.TempDir(), configRoot, workspaceRoot)

	// Inline draft config runs through the real harness loop without saving first.
	doc := sampleConfigDoc("draft-config", "")
	doc.Task = "Inline task."
	doc.Model.DemoTurns = []provider.ScriptedTurn{
		{ToolCalls: []provider.ToolCall{{ID: "c1", Name: "web_search", Arguments: `{"input":"hello"}`}}},
		{Content: "Inline run done."},
	}
	resp, data := doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/runs",
		map[string]any{"config": doc, "mode": "demo"}, nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("inline run status = %d body=%s", resp.StatusCode, data)
	}
	started := decodeBody[struct {
		Run RunView `json:"run"`
	}](t, data)
	if started.Run.ScenarioID != "draft-config" || started.Run.ScenarioTitle != "draft-config" ||
		started.Run.Mode != "demo" || started.Run.Task != "Inline task." || started.Run.Provider != "demo" {
		t.Fatalf("inline started = %+v", started.Run)
	}
	if _, err := os.Stat(filepath.Join(configRoot, "draft-config.json")); !os.IsNotExist(err) {
		t.Fatalf("inline draft should not be saved automatically: %v", err)
	}
	view, _ := waitRunTerminal(t, client, ts.URL, started.Run.RunID)
	if view.Status != "completed" || view.Summary == nil || view.Summary.FinalMessage != "Inline run done." ||
		view.Summary.AllowedCalls != 1 || view.Summary.DeniedCalls != 0 {
		t.Fatalf("inline view = %+v summary=%+v", view, view.Summary)
	}

	// Invalid inline config is rejected before creating a run.
	bad := doc
	bad.Agent = ""
	resp, data = doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/runs",
		map[string]any{"config": bad, "mode": "demo"}, nil)
	expectError(t, resp, data, http.StatusBadRequest, "invalid_config", "agent is required")

	// Inline config rejects unknown fields such as a key-file path.
	rawRun := `{"config":{"id":"x","agent":"scout","system_prompt":"p","task":"t","model":{"provider":"openai","api_key_file":"/tmp/key"},"tools":[],"limits":{}},"mode":"demo"}`
	resp, data = doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/runs", rawRun, nil)
	expectError(t, resp, data, http.StatusBadRequest, "invalid_request", "api_key_file")

	// Saved library config can run by config_id; template id works via legacy scenario_id and config_id.
	resp, data = doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/configs",
		map[string]any{"config": doc}, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("save draft status = %d body=%s", resp.StatusCode, data)
	}
	resp, data = doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/runs",
		map[string]any{"config_id": "draft-config", "mode": "demo"}, nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("saved config run status = %d body=%s", resp.StatusCode, data)
	}
	savedRun := decodeBody[struct {
		Run RunView `json:"run"`
	}](t, data).Run
	view, _ = waitRunTerminal(t, client, ts.URL, savedRun.RunID)
	if view.Status != "completed" || view.ScenarioID != "draft-config" {
		t.Fatalf("saved config run = %+v", view)
	}

	resp, data = doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/runs",
		map[string]any{"config_id": "demo-scenario", "mode": "demo"}, nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("template config_id run status = %d body=%s", resp.StatusCode, data)
	}
	tplRun := decodeBody[struct {
		Run RunView `json:"run"`
	}](t, data).Run
	if tplRun.ScenarioID != "demo-scenario" || tplRun.ScenarioTitle != "Scout · Demo checks" {
		t.Fatalf("template run view = %+v", tplRun)
	}
	view, _ = waitRunTerminal(t, client, ts.URL, tplRun.RunID)
	if view.Status != "completed" || view.Summary == nil || view.Summary.DeniedCalls != 1 {
		t.Fatalf("template run = %+v summary=%+v", view, view.Summary)
	}

	// Unknown config ids produce a config_not_found (legacy scenario_id keeps scenario_not_found).
	resp, data = doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/runs",
		map[string]any{"config_id": "missing-config", "mode": "demo"}, nil)
	expectError(t, resp, data, http.StatusNotFound, "config_not_found", "missing-config")
	resp, data = doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/runs",
		map[string]any{"scenario_id": "missing-scenario", "mode": "demo"}, nil)
	expectError(t, resp, data, http.StatusNotFound, "scenario_not_found", "missing-scenario")

	// A live config with a demo turn still requires a key for live mode.
	noKeyDoc := doc
	noKeyDoc.Model.APIKeyEnv = "MISSING_LIVE_KEY_ENV"
	resp, data = doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/runs",
		map[string]any{"config": noKeyDoc, "mode": "live"}, nil)
	expectError(t, resp, data, http.StatusBadRequest, "key_unavailable", "MISSING_LIVE_KEY_ENV")
}

func TestWorkbenchConfigJSONShapeAndExportErrors(t *testing.T) {
	isolateKeys(t)
	root := writeScenarioRoot(t, "")
	configRoot := filepath.Join(t.TempDir(), "configs")
	workspaceRoot := t.TempDir()
	_, ts, client := newWorkbenchTestServer(t, root, filepath.Join(t.TempDir(), "missing.sock"),
		filepath.Join(t.TempDir(), "state.json"), t.TempDir(), configRoot, workspaceRoot)

	// Invalid workspace in export fails cleanly.
	doc := sampleConfigDoc("bad-ws", "../escape")
	resp, data := doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/configs/export", map[string]any{"config": doc}, nil)
	expectError(t, resp, data, http.StatusBadRequest, "invalid_config", "relative path")
	// Invalid config ID in export path/body is rejected.
	doc = sampleConfigDoc("", "")
	resp, data = doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/configs/export", map[string]any{"config": doc}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("export default id status = %d body=%s", resp.StatusCode, data)
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.Contains(cd, `filename="rodent-config.json"`) {
		t.Fatalf("default export filename = %q", cd)
	}
	var anyJSON any
	if err := json.Unmarshal(data, &anyJSON); err != nil {
		t.Fatalf("export body invalid JSON: %v", err)
	}
}

func TestWorkbenchInlineLiveRun(t *testing.T) {
	isolateKeys(t)
	const secretKey = "test-secret-key-workbench-live"
	t.Setenv("OPENCODE_API_KEY", secretKey)
	fake := newFakeOpenAI(t, []map[string]any{
		assistantToolCallTurn("live-c1", "web_search", `{"input":"workbench live"}`),
		assistantFinalTurn("Workbench live done."),
	}, false)
	root := writeScenarioRoot(t, "")
	sock, state := startTestDaemon(t)
	configRoot := filepath.Join(t.TempDir(), "configs")
	workspaceRoot := t.TempDir()
	_, ts, client := newWorkbenchTestServer(t, root, sock, state, t.TempDir(), configRoot, workspaceRoot)

	doc := sampleConfigDoc("live-draft", "")
	doc.Model.BaseURL = fake.server.URL + "/v1"
	doc.Model.DemoTurns = nil
	doc.Task = "Run live inline."
	resp, data := doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/configs/validate", map[string]any{"config": doc}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("validate status = %d body=%s", resp.StatusCode, data)
	}
	val := decodeBody[configValidationResponse](t, data)
	if !val.Valid || !val.LiveAvailable || val.DemoAvailable || !val.Key.Available || val.Key.Source != "env OPENCODE_API_KEY" {
		t.Fatalf("live validation = %+v", val)
	}

	resp, data = doRequest(t, client, http.MethodPost, ts.URL+"/api/v1/runs",
		map[string]any{"config": doc, "mode": "live"}, nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("inline live run status = %d body=%s", resp.StatusCode, data)
	}
	started := decodeBody[struct {
		Run RunView `json:"run"`
	}](t, data)
	if started.Run.Mode != "live" || started.Run.Provider != "openai" || started.Run.Model != "deepseek-v4.1-flash" ||
		started.Run.BaseURL != fake.server.URL+"/v1" || started.Run.ScenarioID != "live-draft" || started.Run.ScenarioTitle != "live-draft" {
		t.Fatalf("inline live start = %+v", started.Run)
	}
	view, events := waitRunTerminal(t, client, ts.URL, started.Run.RunID)
	if view.Status != "completed" || view.Summary == nil || view.Summary.FinalMessage != "Workbench live done." ||
		view.Summary.AllowedCalls != 1 || view.Summary.DeniedCalls != 0 || view.Summary.ToolCalls != 1 {
		t.Fatalf("inline live view = %+v summary=%+v", view, view.Summary)
	}
	if len(events) == 0 {
		t.Fatal("no events for inline live run")
	}
	fake.mu.Lock()
	if len(fake.authHeaders) != 2 || fake.authHeaders[0] != "Bearer "+secretKey || fake.authHeaders[1] != "Bearer "+secretKey {
		fake.mu.Unlock()
		t.Fatalf("fake OpenAI auth headers = %v", fake.authHeaders)
	}
	fake.mu.Unlock()
	// Inline live config is never written to disk and its key stays out of responses.
	if _, err := os.Stat(filepath.Join(configRoot, "live-draft.json")); !os.IsNotExist(err) {
		t.Fatalf("inline live config should not be saved: %v", err)
	}
	rawView, _ := json.Marshal(view)
	if strings.Contains(string(rawView), secretKey) {
		t.Fatal("run view leaked API key")
	}
	if _, err := os.Stat(view.TranscriptPath); err != nil {
		// Transcript path may be relative to the server cwd; resolve via dir name fallback.
		if _, err2 := os.Stat(filepath.Join(filepath.Dir(view.TranscriptPath), filepath.Base(view.TranscriptPath))); err2 != nil {
			t.Fatalf("transcript missing at %s: %v", view.TranscriptPath, err)
		}
	}
}
