// Command rodent-harness runs an LLM agent loop whose tool calls are routed
// through the rodent network policy daemon (rodentd).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/crqch/rodent/internal/harness"
	"github.com/crqch/rodent/internal/harness/provider"
	"github.com/crqch/rodent/internal/harness/toolkit"
	"github.com/crqch/rodent/internal/policy"
)

// version is the harness version; release builds override it with -ldflags.
var version = "0.1.0-beta.1"

func main() {
	os.Exit(runCLI(os.Args[1:], os.Stdout, os.Stderr))
}

func usageErr(stderr io.Writer, format string, args ...any) int {
	fmt.Fprintf(stderr, "rodent-harness: "+format+"\n", args...)
	return 2
}

func runCLI(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printHelp(stdout)
		return 0
	}
	switch args[0] {
	case "help", "--help", "-h":
		printHelp(stdout)
		return 0
	case "version", "--version":
		fmt.Fprintf(stdout, "rodent-harness %s\n", version)
		return 0
	case "run":
		return cmdRun(args[1:], stdout, stderr)
	case "validate":
		return cmdValidate(args[1:], stdout, stderr)
	case "ui":
		return cmdUI(args[1:], stdout, stderr)
	default:
		return usageErr(stderr, "unknown command %q\nrun 'rodent-harness help'", args[0])
	}
}

func printHelp(w io.Writer) {
	fmt.Fprintf(w, `rodent-harness %s — route agent tool calls through a rodent network

USAGE
  rodent-harness run --config <file> [--task TEXT | --task-file FILE] [options]
  rodent-harness validate --config <file> [options]
  rodent-harness ui [--addr 127.0.0.1:0] [--scenario-root DIR] [options]
  rodent-harness version
  rodent-harness help

RUN OPTIONS
  --config FILE          run configuration (JSON)
  --task TEXT            user task (overrides config.task)
  --task-file FILE       read the task from a file
  --workspace DIR        workspace root for fs.* and cmd.run adapters
  --socket PATH          rodentd Unix socket (overrides policy.socket)
  --transcript PATH      exact JSONL transcript path (default: <transcript_dir>/<run_id>.jsonl)
  --transcript-dir DIR   transcript directory override
  --run-id ID            explicit run id (also used in the default transcript name)
  --model ID             override model.model (default %s)
  --base-url URL         override model.base_url (default %s)
  --api-key-env NAME     override model.api_key_env (default %s)
  --api-key-file FILE    read the API key from FILE (must be mode 0600; supports ~)
  --demo                 replay model.demo_turns with no API key or model cost
  --json                 machine-readable summary on stdout; suppress progress logs

DEFAULTS
  provider   OpenAI-compatible Chat Completions
  model      %s
  base URL   %s
  API key    from model.api_key_file / --api-key-file (mode 0600), else
             $%s, else ~/.config/rodent/opencode.key (mode 0600)
  headers    User-Agent: %s, x-opencode-session: ses_<stable per run>
  policy     Unix socket %s (start it with: rodentd)
  demo mode  --demo (or model.provider="demo") replays model.demo_turns through
             the same rodentd policy and tool adapters, with zero key/cost

Every model tool call is sent to rodentd /v1/authorize first. A real tool
adapter runs only when the network returns allowed=true; /v1/complete then
records the real response size and trace. Denied calls return a network error
to the model. A JSONL transcript is always written for completed runs.

HARNESS WORKBENCH OPTIONS
  --addr HOST:PORT       loopback listen address (default 127.0.0.1:0 random port)
  --scenario-root DIR    starter template registry root (default experiments)
  --config-root DIR      managed editable config library (default .rodent/configs)
  --workspace-root DIR   allowed root for config workspaces (default .)
  --transcript-dir DIR   transcript directory (default .rodent/runs)
  --state FILE           engine state file (default $RODENT_STATE or .rodent/state.json)
  --socket PATH          override every config's rodentd Unix socket
  Opens a local-only loopback harness workbench for creating, editing,
  importing/exporting, and running strict harness configs (agent, prompt,
  model, tools/adapters, limits, workspace), with a causal timeline, run
  history, and read-only topology/reachability. The printed URL contains a
  session link exchanged for an HttpOnly cookie. Startup templates are read-only;
  saved configs live under the config root. No admin endpoints are added to
  rodentd; API keys stay server-side.

EXIT CODES
  0  run completed (even if some tool calls were blocked by policy)
  1  config, model, policy, or limit error
  2  usage error
`, version, harness.DefaultModel, harness.DefaultBaseURL, harness.DefaultAPIKeyEnv,
		harness.DefaultModel, harness.DefaultBaseURL, harness.DefaultAPIKeyEnv, harness.DefaultUserAgent, policy.DefaultSocketPath)
}

type runFlags struct {
	configPath    string
	task          string
	taskFile      string
	workspace     string
	socket        string
	transcript    string
	transcriptDir string
	runID         string
	model         string
	baseURL       string
	apiKeyEnv     string
	apiKeyFile    string
	demo          bool
	jsonOut       bool
}

func splitFlag(arg string) (name, val string, hasVal bool) {
	if strings.HasPrefix(arg, "--") {
		if n, v, ok := strings.Cut(arg, "="); ok {
			return n, v, true
		}
	}
	return arg, "", false
}

func parseRunFlags(args []string, stdout, stderr io.Writer) (*runFlags, int) {
	f := &runFlags{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		name, inline, hasInline := splitFlag(arg)
		needVal := func() (string, bool) {
			if hasInline {
				return inline, true
			}
			if i+1 >= len(args) {
				usageErr(stderr, "%s requires a value", name)
				return "", false
			}
			i++
			return args[i], true
		}
		switch name {
		case "--config":
			v, ok := needVal()
			if !ok {
				return nil, 2
			}
			f.configPath = v
		case "--task":
			v, ok := needVal()
			if !ok {
				return nil, 2
			}
			f.task = v
		case "--task-file":
			v, ok := needVal()
			if !ok {
				return nil, 2
			}
			f.taskFile = v
		case "--workspace":
			v, ok := needVal()
			if !ok {
				return nil, 2
			}
			f.workspace = v
		case "--socket":
			v, ok := needVal()
			if !ok {
				return nil, 2
			}
			f.socket = v
		case "--transcript":
			v, ok := needVal()
			if !ok {
				return nil, 2
			}
			f.transcript = v
		case "--transcript-dir":
			v, ok := needVal()
			if !ok {
				return nil, 2
			}
			f.transcriptDir = v
		case "--run-id":
			v, ok := needVal()
			if !ok {
				return nil, 2
			}
			f.runID = v
		case "--model":
			v, ok := needVal()
			if !ok {
				return nil, 2
			}
			f.model = v
		case "--base-url":
			v, ok := needVal()
			if !ok {
				return nil, 2
			}
			f.baseURL = v
		case "--api-key-env":
			v, ok := needVal()
			if !ok {
				return nil, 2
			}
			f.apiKeyEnv = v
		case "--api-key-file":
			v, ok := needVal()
			if !ok {
				return nil, 2
			}
			f.apiKeyFile = v
		case "--demo":
			f.demo = true
		case "--json":
			f.jsonOut = true
		case "--help", "-h":
			printHelp(stdout)
			return nil, 0
		default:
			usageErr(stderr, "unknown run flag %q\nrun 'rodent-harness help'", arg)
			return nil, 2
		}
	}
	if f.configPath == "" {
		usageErr(stderr, "run requires --config <file>\nrun 'rodent-harness help'")
		return nil, 2
	}
	if f.task != "" && f.taskFile != "" {
		usageErr(stderr, "--task and --task-file are mutually exclusive")
		return nil, 2
	}
	if f.transcript != "" && f.transcriptDir != "" {
		usageErr(stderr, "--transcript and --transcript-dir are mutually exclusive")
		return nil, 2
	}
	return f, -1
}

func applyConfigOverrides(cfg *harness.Config, f *runFlags) error {
	if f.workspace != "" {
		cfg.Workspace = f.workspace
	}
	if f.socket != "" {
		cfg.Policy.Socket = f.socket
	}
	if f.transcriptDir != "" {
		cfg.TranscriptDir = f.transcriptDir
	}
	if f.model != "" {
		cfg.Model.Model = f.model
	}
	if f.baseURL != "" {
		cfg.Model.BaseURL = strings.TrimRight(f.baseURL, "/")
	}
	if f.apiKeyEnv != "" {
		cfg.Model.APIKeyEnv = f.apiKeyEnv
	}
	if f.apiKeyFile != "" {
		cfg.Model.APIKeyFile = f.apiKeyFile
	}
	if f.demo {
		cfg.Model.Provider = "demo"
		if f.model == "" {
			cfg.Model.Model = harness.DemoModel
		}
	}
	return cfg.Validate()
}

func cmdValidate(args []string, stdout, stderr io.Writer) int {
	configPath := ""
	workspace := ""
	socket := ""
	apiKeyFile := ""
	demo := false
	jsonOut := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		name, inline, hasInline := splitFlag(arg)
		needVal := func() (string, bool) {
			if hasInline {
				return inline, true
			}
			if i+1 >= len(args) {
				usageErr(stderr, "%s requires a value", name)
				return "", false
			}
			i++
			return args[i], true
		}
		switch name {
		case "--config":
			v, ok := needVal()
			if !ok {
				return 2
			}
			configPath = v
		case "--workspace":
			v, ok := needVal()
			if !ok {
				return 2
			}
			workspace = v
		case "--socket":
			v, ok := needVal()
			if !ok {
				return 2
			}
			socket = v
		case "--api-key-file":
			v, ok := needVal()
			if !ok {
				return 2
			}
			apiKeyFile = v
		case "--demo":
			demo = true
		case "--json":
			jsonOut = true
		case "--help", "-h":
			printHelp(stdout)
			return 0
		default:
			return usageErr(stderr, "unknown validate flag %q", arg)
		}
	}
	if configPath == "" {
		return usageErr(stderr, "validate requires --config <file>")
	}
	cfg, err := harness.LoadConfig(configPath)
	if err != nil {
		fmt.Fprintf(stderr, "rodent-harness: %v\n", err)
		return 1
	}
	f := &runFlags{workspace: workspace, socket: socket, apiKeyFile: apiKeyFile, demo: demo}
	if err := applyConfigOverrides(cfg, f); err != nil {
		fmt.Fprintf(stderr, "rodent-harness: %v\n", err)
		return 1
	}
	prompt, err := cfg.ResolvePrompt()
	if err != nil {
		fmt.Fprintf(stderr, "rodent-harness: %v\n", err)
		return 1
	}
	tools, err := toolkit.Build(cfg.Tools, toolkit.Options{Workspace: cfg.Workspace})
	if err != nil {
		fmt.Fprintf(stderr, "rodent-harness: tools: %v\n", err)
		return 1
	}
	keyRequired := cfg.Model.Provider == "openai"
	displayBaseURL := cfg.Model.BaseURL
	if !keyRequired {
		displayBaseURL = "demo://scripted"
	}
	keySet := false
	keySource := ""
	if keyRequired {
		var keyErr error
		_, keySource, keyErr = harness.ResolveAPIKey(cfg)
		keySet = keyErr == nil
		if keyErr != nil && !errors.Is(keyErr, harness.ErrAPIKeyUnavailable) {
			fmt.Fprintf(stderr, "rodent-harness: %v\n", keyErr)
			return 1
		}
	}
	toolNames := make([]string, 0, len(tools))
	for _, t := range tools {
		toolNames = append(toolNames, t.Name)
	}
	if jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{
			"valid": true, "agent": cfg.Agent, "provider": cfg.Model.Provider, "model": cfg.Model.Model, "base_url": displayBaseURL,
			"api_key_env": cfg.Model.APIKeyEnv, "api_key_file": cfg.Model.APIKeyFile,
			"api_key_required": keyRequired, "api_key_set": keySet, "api_key_source": keySource,
			"demo_turns": len(cfg.Model.DemoTurns), "policy_socket": cfg.Policy.Socket,
			"workspace": cfg.Workspace, "system_prompt_chars": len(prompt), "tools": toolNames,
			"max_turns": cfg.Limits.MaxTurns, "max_tool_calls": cfg.Limits.MaxToolCalls,
		})
		return 0
	}
	fmt.Fprintf(stdout, "config OK: %s\n", configPath)
	fmt.Fprintf(stdout, "  agent      %s\n", cfg.Agent)
	fmt.Fprintf(stdout, "  model      %s @ %s\n", cfg.Model.Model, displayBaseURL)
	keyNote := "set via " + keySource
	if !keyRequired {
		keyNote = fmt.Sprintf("not required (demo provider, %d scripted turns; no API calls)", len(cfg.Model.DemoTurns))
	} else if !keySet {
		keyNote = "not set — required for run (use --api-key-file, $" + cfg.Model.APIKeyEnv + ", or " + harness.DefaultAPIKeyFile + ")"
	}
	fmt.Fprintf(stdout, "  api key    %s\n", keyNote)
	fmt.Fprintf(stdout, "  policy     unix:%s\n", cfg.Policy.Socket)
	if cfg.Workspace != "" {
		fmt.Fprintf(stdout, "  workspace  %s\n", cfg.Workspace)
	}
	fmt.Fprintf(stdout, "  prompt     %d chars\n", len(prompt))
	fmt.Fprintf(stdout, "  tools      %d (%s)\n", len(tools), strings.Join(toolNames, ", "))
	fmt.Fprintf(stdout, "  limits     turns=%d tool_calls=%d wall=%ds tokens=%d allowance=$%.2f\n",
		cfg.Limits.MaxTurns, cfg.Limits.MaxToolCalls, cfg.Limits.MaxWallSeconds, cfg.Limits.MaxTotalTokens, cfg.Limits.MaxAllowanceUSD)
	return 0
}

func cmdRun(args []string, stdout, stderr io.Writer) int {
	f, code := parseRunFlags(args, stdout, stderr)
	if f == nil {
		return code
	}
	cfg, err := harness.LoadConfig(f.configPath)
	if err != nil {
		fmt.Fprintf(stderr, "rodent-harness: %v\n", err)
		return 1
	}
	if err := applyConfigOverrides(cfg, f); err != nil {
		fmt.Fprintf(stderr, "rodent-harness: %v\n", err)
		return 2
	}
	prompt, err := cfg.ResolvePrompt()
	if err != nil {
		fmt.Fprintf(stderr, "rodent-harness: %v\n", err)
		return 1
	}
	task := cfg.Task
	if f.task != "" {
		task = f.task
	}
	if f.taskFile != "" {
		data, err := os.ReadFile(f.taskFile)
		if err != nil {
			fmt.Fprintf(stderr, "rodent-harness: read task file: %v\n", err)
			return 1
		}
		task = strings.TrimSpace(string(data))
	}
	if strings.TrimSpace(task) == "" {
		fmt.Fprintf(stderr, "rodent-harness: task is required (use --task, --task-file, or config.task)\n")
		return 2
	}
	apiKey := ""
	if cfg.Model.Provider == "openai" {
		var keyErr error
		apiKey, _, keyErr = harness.ResolveAPIKey(cfg)
		if keyErr != nil {
			fmt.Fprintf(stderr, "rodent-harness: %v\n", keyErr)
			return 1
		}
	}
	if conn, dialErr := net.DialTimeout("unix", cfg.Policy.Socket, 500*time.Millisecond); dialErr != nil {
		fmt.Fprintf(stderr, "rodent-harness: rodentd is not reachable at %s (%v); start it with: rodentd\n", cfg.Policy.Socket, dialErr)
		return 1
	} else {
		_ = conn.Close()
	}
	runID := strings.TrimSpace(f.runID)
	if cfg.EphemeralWorkspace && runID == "" {
		runID = harness.NewRunID(time.Now())
	}
	ws, err := harness.PrepareWorkspace(cfg.EphemeralWorkspace, cfg.Workspace, cfg.TranscriptDir, runID)
	if err != nil {
		fmt.Fprintf(stderr, "rodent-harness: workspace: %v\n", err)
		return 1
	}
	cfg.Workspace = ws
	tools, err := toolkit.Build(cfg.Tools, toolkit.Options{Workspace: cfg.Workspace})
	if err != nil {
		fmt.Fprintf(stderr, "rodent-harness: tools: %v\n", err)
		return 1
	}

	var modelClient provider.Client
	modelName := cfg.Model.Model
	baseURL := cfg.Model.BaseURL
	if cfg.Model.Provider == "demo" {
		modelClient = provider.NewDemoClient(cfg.Model.DemoTurns)
		baseURL = "demo://scripted"
	} else {
		httpClient := &http.Client{Timeout: time.Duration(cfg.Model.TimeoutSeconds) * time.Second}
		openAI := provider.NewOpenAIClient(cfg.Model.BaseURL, apiKey, httpClient)
		if cfg.Model.MaxRetries != nil {
			openAI.MaxRetries = *cfg.Model.MaxRetries
		}
		openAI.UserAgent = cfg.UserAgent
		modelClient = openAI
	}
	policyClient := policy.NewSocketClient(cfg.Policy.Socket)
	defer policyClient.Close()

	runner := &harness.Runner{
		Config: cfg, SystemPrompt: prompt, Tools: tools,
		PolicyClient: policyClient, ModelClient: modelClient,
		ModelName: modelName, BaseURL: baseURL,
	}
	if !f.jsonOut {
		runner.Logf = func(format string, args ...any) {
			fmt.Fprintf(stdout, format+"\n", args...)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	summary, runErr := runner.Run(ctx, harness.RunOptions{
		Task: task, RunID: runID, TranscriptPath: f.transcript,
	})

	if f.jsonOut {
		if summary != nil {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(summary)
		}
		if runErr != nil {
			fmt.Fprintf(stderr, "rodent-harness: %v\n", runErr)
			return 1
		}
		return 0
	}
	if runErr != nil {
		fmt.Fprintf(stderr, "rodent-harness: %v\n", runErr)
		if summary != nil && summary.TranscriptPath != "" {
			fmt.Fprintf(stderr, "transcript: %s\n", summary.TranscriptPath)
		}
		return 1
	}
	fmt.Fprintf(stdout, "\ncompleted  agent=%s  model=%s  turns=%d  tool_calls=%d  allowed=%d  denied=%d  tool_errors=%d\n",
		summary.Agent, summary.Model, summary.Turns, summary.ToolCalls, summary.AllowedCalls, summary.DeniedCalls, summary.ToolErrors)
	fmt.Fprintf(stdout, "tokens=%d (prompt=%d, completion=%d)  allowance=$%.4f  duration=%.1fs\n",
		summary.TotalTokens, summary.PromptTokens, summary.CompletionTokens, summary.AllowanceUSD, float64(summary.DurationMS)/1000.0)
	fmt.Fprintf(stdout, "transcript: %s\n\n%s\n", summary.TranscriptPath, summary.FinalMessage)
	return 0
}
