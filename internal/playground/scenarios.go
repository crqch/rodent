package playground

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/crqch/rodent/internal/harness"
)

var scenarioIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

type scenarioMeta struct {
	ID       string   `json:"id"`
	Config   string   `json:"config"`
	Title    string   `json:"title"`
	Blurb    string   `json:"blurb"`
	Lesson   string   `json:"lesson"`
	Expected []string `json:"expected"`
}

type scenarioFile struct {
	Scenarios []scenarioMeta `json:"scenarios"`
}

// Scenario is the public, browser-safe description of one playground run.
type Scenario struct {
	ID            string               `json:"id"`
	Title         string               `json:"title"`
	Blurb         string               `json:"blurb"`
	Lesson        string               `json:"lesson"`
	Config        string               `json:"config"`
	Agent         string               `json:"agent"`
	Task          string               `json:"task"`
	Model         string               `json:"model"`
	Provider      string               `json:"provider"`
	NeedsKey      bool                 `json:"needs_key"`
	DemoAvailable bool                 `json:"demo_available"`
	DemoTurns     int                  `json:"demo_turns"`
	Limits        harness.LimitsConfig `json:"limits"`
	Tools         []ScenarioTool       `json:"tools"`
	Expected      []string             `json:"expected"`
}

type ScenarioTool struct {
	Name        string `json:"name"`
	Service     string `json:"service"`
	Adapter     string `json:"adapter"`
	Description string `json:"description,omitempty"`
}

type scenarioEntry struct {
	Scenario
	cfgPath string
	cfg     *harness.Config // read-only copy used for key availability checks
}

func loadScenarios(root, socketOverride, transcriptDir string) ([]scenarioEntry, string, error) {
	if strings.TrimSpace(root) == "" {
		root = "experiments"
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return nil, "", fmt.Errorf("resolve scenario root: %w", err)
	}
	registryPath := filepath.Join(rootAbs, "scenarios.json")
	data, err := os.ReadFile(registryPath)
	if err != nil {
		return nil, "", fmt.Errorf("read scenario registry %s: %w (run from a rodent checkout/archive root or pass --scenario-root)", registryPath, err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var file scenarioFile
	if err := dec.Decode(&file); err != nil {
		return nil, "", fmt.Errorf("parse %s: %w", registryPath, err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, "", fmt.Errorf("parse %s: unexpected trailing data", registryPath)
	}
	if len(file.Scenarios) == 0 {
		return nil, "", fmt.Errorf("%s contains no scenarios", registryPath)
	}

	seen := map[string]bool{}
	entries := make([]scenarioEntry, 0, len(file.Scenarios))
	for i, meta := range file.Scenarios {
		meta.ID = strings.TrimSpace(meta.ID)
		if !scenarioIDRe.MatchString(meta.ID) {
			return nil, "", fmt.Errorf("scenario %d has invalid id %q (use lowercase letters, digits, hyphens)", i, meta.ID)
		}
		if seen[meta.ID] {
			return nil, "", fmt.Errorf("scenario %q is duplicated", meta.ID)
		}
		seen[meta.ID] = true
		if strings.TrimSpace(meta.Config) == "" {
			return nil, "", fmt.Errorf("scenario %q: config is required", meta.ID)
		}
		rel := filepath.Clean(filepath.FromSlash(meta.Config))
		if filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, "", fmt.Errorf("scenario %q: config path must stay inside the scenario root", meta.ID)
		}
		cfgPath := filepath.Join(rootAbs, rel)
		cfg, err := harness.LoadConfig(cfgPath)
		if err != nil {
			return nil, "", fmt.Errorf("scenario %q: %w", meta.ID, err)
		}
		cfgCopy := *cfg
		if socketOverride != "" {
			cfgCopy.Policy.Socket = socketOverride
		}
		if transcriptDir != "" {
			cfgCopy.TranscriptDir = transcriptDir
		}
		if meta.Title == "" {
			meta.Title = meta.ID
		}
		if meta.Blurb == "" {
			meta.Blurb = meta.Title
		}
		sc := Scenario{
			ID: meta.ID, Title: meta.Title, Blurb: meta.Blurb, Lesson: meta.Lesson,
			Config: filepath.ToSlash(meta.Config), Agent: cfg.Agent, Task: cfg.Task,
			Model: cfg.Model.Model, Provider: cfg.Model.Provider,
			NeedsKey: cfg.Model.Provider == "openai", DemoAvailable: len(cfg.Model.DemoTurns) > 0,
			DemoTurns: len(cfg.Model.DemoTurns), Limits: cfg.Limits,
			Tools: make([]ScenarioTool, 0, len(cfg.Tools)), Expected: append([]string(nil), meta.Expected...),
		}
		if sc.Expected == nil {
			sc.Expected = []string{}
		}
		for _, spec := range cfg.Tools {
			name := spec.Name
			if name == "" {
				name = deriveToolName(spec.Service)
			}
			sc.Tools = append(sc.Tools, ScenarioTool{Name: name, Service: spec.Service, Adapter: spec.Adapter, Description: spec.Description})
		}
		entries = append(entries, scenarioEntry{Scenario: sc, cfgPath: cfgPath, cfg: &cfgCopy})
	}
	return entries, rootAbs, nil
}

// deriveToolName mirrors toolkit.Build's default function-name derivation for
// metadata display when a config omits spec.Name.
func deriveToolName(service string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(service) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	name := strings.Trim(b.String(), "_")
	if len(name) > 64 {
		name = name[:64]
	}
	return name
}
