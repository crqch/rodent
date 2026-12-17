// Package harness implements the model-driven agent loop that routes every
// tool call through the rodent network policy before executing a real tool
// adapter.
package harness

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"github.com/crqch/rodent/internal/harness/provider"
	"github.com/crqch/rodent/internal/harness/toolkit"
	"github.com/crqch/rodent/internal/policy"
)

const (
	DefaultBaseURL       = "https://opencode.ai/inference/go/openai/v1"
	DefaultModel         = "deepseek-v4.1-flash"
	DefaultAPIKeyEnv     = "OPENCODE_API_KEY"
	DefaultUserAgent     = "rodent-harness/0.1"
	DemoModel            = "demo-scripted"
	DefaultTranscriptDir = ".rodent/runs"
	DefaultMaxPayload    = 1 << 20 // 1 MiB of canonical tool arguments
	// maxConfigPayloadBytes leaves enough room for JSON escaping and the
	// request envelope within policy.MaxRequestBodyBytes (8 MiB).
	maxConfigPayloadBytes = 1 << 20
)

// Config is the on-disk run configuration for rodent-harness.
type Config struct {
	Agent              string         `json:"agent"`
	Model              ModelConfig    `json:"model"`
	Policy             PolicyConfig   `json:"policy"`
	SystemPrompt       string         `json:"system_prompt,omitempty"`
	SystemPromptFile   string         `json:"system_prompt_file,omitempty"`
	Task               string         `json:"task,omitempty"`
	Tools              []toolkit.Spec `json:"tools"`
	Limits             LimitsConfig   `json:"limits,omitempty"`
	Workspace          string         `json:"workspace,omitempty"`
	EphemeralWorkspace bool           `json:"ephemeral_workspace,omitempty"`
	TranscriptDir      string         `json:"transcript_dir,omitempty"`
	DenialDetail       string         `json:"denial_detail,omitempty"`
	UserAgent          string         `json:"user_agent,omitempty"`
}

// ModelConfig selects the OpenAI-compatible chat completions endpoint or the
// scripted, zero-key demo provider.
type ModelConfig struct {
	Provider       string                  `json:"provider,omitempty"` // "openai" (default) or "demo"
	BaseURL        string                  `json:"base_url,omitempty"`
	Model          string                  `json:"model,omitempty"`
	APIKeyEnv      string                  `json:"api_key_env,omitempty"`
	APIKeyFile     string                  `json:"api_key_file,omitempty"`
	MaxTokens      int                     `json:"max_tokens,omitempty"`
	Temperature    *float64                `json:"temperature,omitempty"`
	TimeoutSeconds int                     `json:"timeout_seconds,omitempty"`
	MaxRetries     *int                    `json:"max_retries,omitempty"`
	DemoTurns      []provider.ScriptedTurn `json:"demo_turns,omitempty"`
}

// PolicyConfig points the harness at rodentd's Unix socket.
type PolicyConfig struct {
	Socket          string `json:"socket,omitempty"`
	MaxPayloadBytes int    `json:"max_payload_bytes,omitempty"`
}

// LimitsConfig bounds a run.
type LimitsConfig struct {
	MaxTurns        int     `json:"max_turns,omitempty"`
	MaxToolCalls    int     `json:"max_tool_calls,omitempty"`
	MaxTotalTokens  int     `json:"max_total_tokens,omitempty"`
	MaxAllowanceUSD float64 `json:"max_allowance_usd,omitempty"`
	MaxWallSeconds  int     `json:"max_wall_seconds,omitempty"`
}

// LoadConfig reads a strict JSON config file, applies defaults, and validates it.
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	return ParseConfig(data, path)
}

// ParseConfig decodes and validates strict JSON config bytes. label is used in
// decode error messages (typically a file path or request description).
func ParseConfig(data []byte, label string) (*Config, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var cfg Config
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", label, err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, fmt.Errorf("parse config %s: unexpected trailing data", label)
	}
	if err := cfg.ApplyDefaults(); err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// ApplyDefaults fills omitted settings. Call before Validate.
func (c *Config) ApplyDefaults() error {
	if c.Model.Provider == "" {
		c.Model.Provider = "openai"
	}
	c.Model.Provider = strings.ToLower(strings.TrimSpace(c.Model.Provider))
	if c.Model.BaseURL == "" {
		c.Model.BaseURL = DefaultBaseURL
	}
	c.Model.BaseURL = strings.TrimRight(strings.TrimSpace(c.Model.BaseURL), "/")
	if c.Model.Model == "" {
		if c.Model.Provider == "demo" {
			c.Model.Model = DemoModel
		} else {
			c.Model.Model = DefaultModel
		}
	}
	if c.Model.APIKeyEnv == "" {
		c.Model.APIKeyEnv = DefaultAPIKeyEnv
	}
	if c.Model.TimeoutSeconds == 0 {
		c.Model.TimeoutSeconds = 120
	}
	if c.Model.MaxRetries == nil {
		n := 2
		c.Model.MaxRetries = &n
	}
	if c.Policy.Socket == "" {
		c.Policy.Socket = policy.DefaultSocketPath
	}
	if c.Policy.MaxPayloadBytes == 0 {
		c.Policy.MaxPayloadBytes = DefaultMaxPayload
	}
	if c.TranscriptDir == "" {
		c.TranscriptDir = DefaultTranscriptDir
	}
	if c.UserAgent == "" {
		c.UserAgent = DefaultUserAgent
	}
	if c.DenialDetail == "" {
		c.DenialDetail = "code"
	}
	c.DenialDetail = strings.ToLower(strings.TrimSpace(c.DenialDetail))
	if c.Limits.MaxTurns == 0 {
		c.Limits.MaxTurns = 12
	}
	if c.Limits.MaxToolCalls == 0 {
		c.Limits.MaxToolCalls = 24
	}
	if c.Limits.MaxWallSeconds == 0 {
		c.Limits.MaxWallSeconds = 300
	}
	return nil
}

// Validate checks structural invariants. Tool specs and workspace paths are
// validated when toolkit.Build is called.
func (c *Config) Validate() error {
	if strings.TrimSpace(c.Agent) == "" {
		return fmt.Errorf("config: agent is required")
	}
	switch c.Model.Provider {
	case "openai":
		u, err := url.Parse(c.Model.BaseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("config: model.base_url must be an http(s) URL, got %q", c.Model.BaseURL)
		}
		if strings.TrimSpace(c.Model.Model) == "" {
			return fmt.Errorf("config: model.model is required")
		}
		if strings.TrimSpace(c.Model.APIKeyEnv) == "" {
			return fmt.Errorf("config: model.api_key_env is required")
		}
	case "demo":
		if len(c.Model.DemoTurns) == 0 {
			return fmt.Errorf("config: model.demo_turns is required when model.provider is \"demo\"")
		}
		if strings.TrimSpace(c.Model.Model) == "" {
			return fmt.Errorf("config: model.model is required")
		}
	default:
		return fmt.Errorf("config: unsupported model.provider %q (use \"openai\" or \"demo\")", c.Model.Provider)
	}
	if len(c.Model.DemoTurns) > 100 {
		return fmt.Errorf("config: model.demo_turns must contain at most 100 turns")
	}
	for i, turn := range c.Model.DemoTurns {
		if strings.TrimSpace(turn.Content) == "" && len(turn.ToolCalls) == 0 {
			return fmt.Errorf("config: model.demo_turns[%d] is empty (needs content or tool_calls)", i)
		}
		for j, tc := range turn.ToolCalls {
			if strings.TrimSpace(tc.Name) == "" {
				return fmt.Errorf("config: model.demo_turns[%d].tool_calls[%d].name is required", i, j)
			}
			raw := strings.TrimSpace(tc.Arguments)
			var obj map[string]any
			if raw == "" || json.Unmarshal([]byte(raw), &obj) != nil || obj == nil {
				return fmt.Errorf("config: model.demo_turns[%d].tool_calls[%d].arguments must be a JSON object string", i, j)
			}
		}
	}
	if c.Model.MaxTokens < 0 {
		return fmt.Errorf("config: model.max_tokens must be >= 0")
	}
	if c.Model.Temperature != nil && (*c.Model.Temperature < 0 || *c.Model.Temperature > 2) {
		return fmt.Errorf("config: model.temperature must be between 0 and 2")
	}
	if c.Model.TimeoutSeconds < 1 || c.Model.TimeoutSeconds > 3600 {
		return fmt.Errorf("config: model.timeout_seconds must be between 1 and 3600")
	}
	if c.Model.MaxRetries != nil && (*c.Model.MaxRetries < 0 || *c.Model.MaxRetries > 10) {
		return fmt.Errorf("config: model.max_retries must be between 0 and 10")
	}
	if strings.TrimSpace(c.Policy.Socket) == "" {
		return fmt.Errorf("config: policy.socket is required")
	}
	if c.Policy.MaxPayloadBytes < 1 || c.Policy.MaxPayloadBytes > maxConfigPayloadBytes {
		return fmt.Errorf("config: policy.max_payload_bytes must be between 1 and %d", maxConfigPayloadBytes)
	}
	if c.SystemPrompt != "" && c.SystemPromptFile != "" {
		return fmt.Errorf("config: set either system_prompt or system_prompt_file, not both")
	}
	if c.SystemPrompt == "" && c.SystemPromptFile == "" {
		return fmt.Errorf("config: system_prompt or system_prompt_file is required")
	}
	if c.Task != "" && strings.TrimSpace(c.Task) == "" {
		return fmt.Errorf("config: task must not be blank when set")
	}
	switch c.DenialDetail {
	case "code", "trace", "none":
	default:
		return fmt.Errorf("config: denial_detail must be code, trace, or none")
	}
	if c.Limits.MaxTurns < 1 || c.Limits.MaxTurns > 1000 {
		return fmt.Errorf("config: limits.max_turns must be between 1 and 1000")
	}
	if c.Limits.MaxToolCalls < 1 || c.Limits.MaxToolCalls > 10000 {
		return fmt.Errorf("config: limits.max_tool_calls must be between 1 and 10000")
	}
	if c.Limits.MaxTotalTokens < 0 {
		return fmt.Errorf("config: limits.max_total_tokens must be >= 0")
	}
	if c.Limits.MaxAllowanceUSD < 0 {
		return fmt.Errorf("config: limits.max_allowance_usd must be >= 0")
	}
	if c.Limits.MaxWallSeconds < 1 || c.Limits.MaxWallSeconds > 86400 {
		return fmt.Errorf("config: limits.max_wall_seconds must be between 1 and 86400")
	}
	if c.EphemeralWorkspace && strings.TrimSpace(c.Workspace) == "" {
		return fmt.Errorf("config: ephemeral_workspace requires workspace to be set")
	}
	return nil
}

// ResolvePrompt returns the system prompt from inline text or a file.
func (c *Config) ResolvePrompt() (string, error) {
	if c.SystemPrompt != "" && c.SystemPromptFile != "" {
		return "", fmt.Errorf("config: set either system_prompt or system_prompt_file, not both")
	}
	prompt := c.SystemPrompt
	if c.SystemPromptFile != "" {
		data, err := os.ReadFile(c.SystemPromptFile)
		if err != nil {
			return "", fmt.Errorf("read system_prompt_file: %w", err)
		}
		prompt = string(data)
	}
	if strings.TrimSpace(prompt) == "" {
		return "", fmt.Errorf("config: resolved system prompt is empty")
	}
	return prompt, nil
}
