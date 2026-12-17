package harness_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crqch/rodent/internal/harness"
	"github.com/crqch/rodent/internal/policy"
)

func writeConfigFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadConfigDefaults(t *testing.T) {
	p := writeConfigFile(t, `{"agent":"scout","system_prompt":"hello","tools":[]}`)
	cfg, err := harness.LoadConfig(p)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Model.BaseURL != harness.DefaultBaseURL || cfg.Model.Model != harness.DefaultModel ||
		cfg.Model.APIKeyEnv != harness.DefaultAPIKeyEnv || cfg.Model.Provider != "openai" || cfg.Model.TimeoutSeconds != 120 {
		t.Fatalf("model defaults = %+v", cfg.Model)
	}
	if cfg.Policy.Socket != policy.DefaultSocketPath || cfg.Policy.MaxPayloadBytes != harness.DefaultMaxPayload {
		t.Fatalf("policy defaults = %+v", cfg.Policy)
	}
	if cfg.Limits.MaxTurns != 12 || cfg.Limits.MaxToolCalls != 24 || cfg.Limits.MaxWallSeconds != 300 {
		t.Fatalf("limit defaults = %+v", cfg.Limits)
	}
	if cfg.DenialDetail != "code" || cfg.UserAgent != harness.DefaultUserAgent || cfg.TranscriptDir != harness.DefaultTranscriptDir {
		t.Fatalf("defaults = %+v", cfg)
	}
	if cfg.Model.MaxRetries == nil || *cfg.Model.MaxRetries != 2 {
		t.Fatalf("default max_retries = %v, want 2", cfg.Model.MaxRetries)
	}
	prompt, err := cfg.ResolvePrompt()
	if err != nil || prompt != "hello" {
		t.Fatalf("prompt = %q err=%v", prompt, err)
	}
}

func TestLoadConfigRejectsBadInput(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"unknown field", `{"agent":"scout","system_prompt":"x","bogus":1}`, "unknown field"},
		{"trailing data", `{"agent":"scout","system_prompt":"x"} {"agent":"y"}`, "trailing data"},
		{"missing agent", `{"system_prompt":"x"}`, "agent is required"},
		{"bad provider", `{"agent":"s","system_prompt":"x","model":{"provider":"anthropic"}}`, "unsupported model.provider"},
		{"bad url", `{"agent":"s","system_prompt":"x","model":{"base_url":"ftp://example.com"}}`, "base_url"},
		{"bad denial", `{"agent":"s","system_prompt":"x","denial_detail":"everything"}`, "denial_detail"},
		{"both prompts", `{"agent":"s","system_prompt":"x","system_prompt_file":"p.txt"}`, "not both"},
		{"no prompt", `{"agent":"s"}`, "system_prompt or system_prompt_file"},
		{"ephemeral no workspace", `{"agent":"s","system_prompt":"x","ephemeral_workspace":true}`, "ephemeral_workspace requires"},
		{"bad limits", `{"agent":"s","system_prompt":"x","limits":{"max_turns":-1}}`, "max_turns"},
		{"bad retries", `{"agent":"s","system_prompt":"x","model":{"max_retries":-1}}`, "max_retries"},
		{"payload too large", `{"agent":"s","system_prompt":"x","policy":{"max_payload_bytes":2097152}}`, "max_payload_bytes"},
		{"bad tool field type", `{"agent":"s","system_prompt":"x","tools":[{"service":"x","adapter":"synthetic","allowed_programs":"nope"}]}`, "cannot unmarshal"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := harness.LoadConfig(writeConfigFile(t, tc.body))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestLoadConfigExplicitZeroRetries(t *testing.T) {
	p := writeConfigFile(t, `{"agent":"s","system_prompt":"x","model":{"max_retries":0},"tools":[]}`)
	cfg, err := harness.LoadConfig(p)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Model.MaxRetries == nil || *cfg.Model.MaxRetries != 0 {
		t.Fatalf("explicit max_retries=0 was not preserved: %v", cfg.Model.MaxRetries)
	}
}

func TestResolvePromptFile(t *testing.T) {
	dir := t.TempDir()
	pfile := filepath.Join(dir, "prompt.txt")
	if err := os.WriteFile(pfile, []byte("file prompt\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &harness.Config{Agent: "s", SystemPromptFile: pfile}
	if err := cfg.ApplyDefaults(); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	prompt, err := cfg.ResolvePrompt()
	if err != nil || prompt != "file prompt\n" {
		t.Fatalf("prompt = %q err=%v", prompt, err)
	}
	cfg.SystemPromptFile = filepath.Join(dir, "missing.txt")
	if _, err := cfg.ResolvePrompt(); err == nil {
		t.Fatal("expected missing prompt file error")
	}
}

func TestLoadConfigDemoProvider(t *testing.T) {
	p := writeConfigFile(t, `{"agent":"s","system_prompt":"x","model":{"provider":"demo","demo_turns":[{"content":"done"}]},"tools":[]}`)
	cfg, err := harness.LoadConfig(p)
	if err != nil {
		t.Fatalf("load demo config: %v", err)
	}
	if cfg.Model.Provider != "demo" || cfg.Model.Model != harness.DemoModel || len(cfg.Model.DemoTurns) != 1 {
		t.Fatalf("demo defaults = %+v", cfg.Model)
	}

	_, err = harness.LoadConfig(writeConfigFile(t, `{"agent":"s","system_prompt":"x","model":{"provider":"demo"},"tools":[]}`))
	if err == nil || !strings.Contains(err.Error(), "demo_turns is required") {
		t.Fatalf("missing demo turns error = %v", err)
	}
	_, err = harness.LoadConfig(writeConfigFile(t, `{"agent":"s","system_prompt":"x","model":{"provider":"demo","demo_turns":[{}]},"tools":[]}`))
	if err == nil || !strings.Contains(err.Error(), "is empty") {
		t.Fatalf("empty demo turn error = %v", err)
	}
	_, err = harness.LoadConfig(writeConfigFile(t, `{"agent":"s","system_prompt":"x","model":{"provider":"demo","demo_turns":[{"tool_calls":[{"name":"x","arguments":"[]"}]}]},"tools":[]}`))
	if err == nil || !strings.Contains(err.Error(), "arguments must be a JSON object string") {
		t.Fatalf("bad demo args error = %v", err)
	}
	_, err = harness.LoadConfig(writeConfigFile(t, `{"agent":"s","system_prompt":"x","model":{"provider":"bogus"},"tools":[]}`))
	if err == nil || !strings.Contains(err.Error(), "unsupported model.provider") {
		t.Fatalf("bad provider error = %v", err)
	}
}
