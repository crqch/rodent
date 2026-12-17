// Package toolkit implements workspace-scoped real tool adapters and a
// synthetic adapter for the agent harness. Tools do not make network policy
// decisions themselves; the harness authorizes each tool call's mapped
// Service through the rodent network policy before calling Execute.
package toolkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	adapterSynthetic = "synthetic"
	adapterFSRead    = "fs.read"
	adapterFSWrite   = "fs.write"
	adapterFSList    = "fs.list"
	adapterCmdRun    = "cmd.run"
	adapterHTTPFetch = "http.fetch"
)

const (
	defaultCmdTimeoutSeconds  = 10
	defaultHTTPTimeoutSeconds = 15
	maxTimeoutSeconds         = 300

	defaultMaxOutputBytes = 64 << 10
	maxOutputBytesLimit   = 16 << 20

	defaultMaxFileBytes = 256 << 10
	maxFileBytesLimit   = 64 << 20

	maxRedirects = 3
)

const (
	syntheticSchema = `{"type":"object","properties":{"input":{"type":"string"}},"required":["input"],"additionalProperties":false}`
	fsReadSchema    = `{"type":"object","properties":{"path":{"type":"string"}},"required":["path"],"additionalProperties":false}`
	fsWriteSchema   = `{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"}},"required":["path","content"],"additionalProperties":false}`
	fsListSchema    = `{"type":"object","properties":{"path":{"type":"string"}},"additionalProperties":false}`
	cmdRunSchema    = `{"type":"object","properties":{"program":{"type":"string"},"args":{"type":"array","items":{"type":"string"}}},"required":["program"],"additionalProperties":false}`
	httpFetchSchema = `{"type":"object","properties":{"url":{"type":"string"},"method":{"type":"string","enum":["GET","POST"]},"body":{"type":"string"}},"required":["url"],"additionalProperties":false}`
)

// Spec describes one tool exposed to the model.
type Spec struct {
	Name            string          `json:"name"`    // function name exposed to model; empty => derive from Service
	Service         string          `json:"service"` // network destination passed to policy (manifest tool id or FQDN)
	Adapter         string          `json:"adapter"` // synthetic | fs.read | fs.write | fs.list | cmd.run | http.fetch
	Description     string          `json:"description,omitempty"`
	Parameters      json.RawMessage `json:"parameters,omitempty"`       // optional JSON schema override (must be a JSON object)
	Reply           string          `json:"reply,omitempty"`            // synthetic template
	AllowedPrograms []string        `json:"allowed_programs,omitempty"` // cmd.run allowlist
	AllowedHosts    []string        `json:"allowed_hosts,omitempty"`    // http.fetch allowlist
	AllowPrivate    bool            `json:"allow_private,omitempty"`    // http.fetch explicit opt-in (tests / trusted local)
	TimeoutSeconds  int             `json:"timeout_seconds,omitempty"`
	MaxOutputBytes  int             `json:"max_output_bytes,omitempty"`
	MaxFileBytes    int             `json:"max_file_bytes,omitempty"`
}

// Call is one model-requested tool invocation.
type Call struct {
	Args    json.RawMessage // arguments object from the model
	Payload string          // canonical payload sent to the network (used by synthetic templates)
}

// Result is the outcome returned to the model.
type Result struct {
	Output  string // text returned to the model
	Bytes   int    // len(Output)
	Summary string // short human/audit summary
}

// Tool is a validated, ready-to-execute tool adapter.
type Tool struct {
	Name        string
	Service     string
	Description string
	Parameters  json.RawMessage

	adapter      string
	reply        string
	workspace    string
	allowedProgs map[string]struct{}
	allowedHosts []hostRule
	allowPrivate bool
	timeout      time.Duration
	maxOutput    int
	maxFile      int
}

// Options configures Build.
type Options struct {
	Workspace string // required for fs.* and cmd.run; resolved to an absolute real path at Build time
}

// Build validates specs and constructs tools. If any spec uses fs.* or
// cmd.run, opts.Workspace must be an existing directory.
func Build(specs []Spec, opts Options) ([]*Tool, error) {
	tools := make([]*Tool, 0, len(specs))
	seen := make(map[string]int, len(specs))

	var workspace string
	workspaceReady := false
	getWorkspace := func() (string, error) {
		if workspaceReady {
			return workspace, nil
		}
		ws, err := resolveWorkspace(opts.Workspace)
		if err != nil {
			return "", err
		}
		workspace = ws
		workspaceReady = true
		return workspace, nil
	}

	for i, spec := range specs {
		label := fmt.Sprintf("tool spec %d", i)
		if strings.TrimSpace(spec.Service) == "" {
			return nil, fmt.Errorf("%s: service is required", label)
		}

		adapter := spec.Adapter
		switch adapter {
		case adapterSynthetic, adapterFSRead, adapterFSWrite, adapterFSList, adapterCmdRun, adapterHTTPFetch:
		default:
			return nil, fmt.Errorf("%s (%s): unknown adapter %q (want one of synthetic, fs.read, fs.write, fs.list, cmd.run, http.fetch)", label, spec.Service, adapter)
		}

		name := spec.Name
		if name == "" {
			name = deriveName(spec.Service)
		}
		if !validToolName(name) {
			return nil, fmt.Errorf("%s (%s): invalid tool name %q: must match ^[A-Za-z0-9_-]{1,64}$", label, spec.Service, name)
		}
		if prev, dup := seen[name]; dup {
			return nil, fmt.Errorf("%s: duplicate tool name %q (already used by tool spec %d)", label, name, prev)
		}
		seen[name] = i

		description := spec.Description
		if description == "" {
			description = spec.Service
		}

		params, err := buildParameters(adapter, spec.Parameters)
		if err != nil {
			return nil, fmt.Errorf("%s (%s): %w", label, name, err)
		}
		if err := validateLimits(name, spec); err != nil {
			return nil, err
		}

		t := &Tool{
			Name:        name,
			Service:     spec.Service,
			Description: description,
			Parameters:  params,
			adapter:     adapter,
			reply:       spec.Reply,
		}

		switch adapter {
		case adapterSynthetic:
			// Nothing else to configure.

		case adapterFSRead, adapterFSWrite, adapterFSList:
			ws, err := getWorkspace()
			if err != nil {
				return nil, fmt.Errorf("%s (%s): %w", label, name, err)
			}
			t.workspace = ws
			if adapter == adapterFSRead || adapter == adapterFSWrite {
				t.maxFile = spec.MaxFileBytes
				if t.maxFile == 0 {
					t.maxFile = defaultMaxFileBytes
				}
			}

		case adapterCmdRun:
			if len(spec.AllowedPrograms) == 0 {
				return nil, fmt.Errorf("%s (%s): cmd.run requires a non-empty allowed_programs list", label, name)
			}
			progs := make(map[string]struct{}, len(spec.AllowedPrograms))
			for _, program := range spec.AllowedPrograms {
				if err := validateProgramName(program); err != nil {
					return nil, fmt.Errorf("%s (%s): invalid allowed_programs entry %q: %w", label, name, program, err)
				}
				progs[program] = struct{}{}
			}
			t.allowedProgs = progs
			t.timeout = timeoutDuration(spec.TimeoutSeconds, defaultCmdTimeoutSeconds)
			t.maxOutput = spec.MaxOutputBytes
			if t.maxOutput == 0 {
				t.maxOutput = defaultMaxOutputBytes
			}
			ws, err := getWorkspace()
			if err != nil {
				return nil, fmt.Errorf("%s (%s): %w", label, name, err)
			}
			t.workspace = ws

		case adapterHTTPFetch:
			t.timeout = timeoutDuration(spec.TimeoutSeconds, defaultHTTPTimeoutSeconds)
			t.maxOutput = spec.MaxOutputBytes
			if t.maxOutput == 0 {
				t.maxOutput = defaultMaxOutputBytes
			}
			t.allowPrivate = spec.AllowPrivate
			rules, err := normalizeAllowedHosts(spec.AllowedHosts)
			if err != nil {
				return nil, fmt.Errorf("%s (%s): allowed_hosts: %w", label, name, err)
			}
			t.allowedHosts = rules
		}

		tools = append(tools, t)
	}
	return tools, nil
}

// Execute runs one tool invocation. Callers must authorize call.Service
// through the network policy before calling Execute.
func (t *Tool) Execute(ctx context.Context, call Call) (Result, error) {
	if t == nil {
		return Result{}, errors.New("nil tool")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	switch t.adapter {
	case adapterSynthetic:
		return t.execSynthetic(call), nil
	case adapterFSRead:
		return t.execFSRead(call)
	case adapterFSWrite:
		return t.execFSWrite(call)
	case adapterFSList:
		return t.execFSList(call)
	case adapterCmdRun:
		return t.execCmdRun(ctx, call)
	case adapterHTTPFetch:
		return t.execHTTPFetch(ctx, call)
	default:
		return Result{}, fmt.Errorf("tool %q: unknown adapter %q", t.Name, t.adapter)
	}
}

func deriveName(service string) string {
	var b strings.Builder
	for _, r := range service {
		switch {
		case r >= 'A' && r <= 'Z',
			r >= 'a' && r <= 'z',
			r >= '0' && r <= '9',
			r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

func validToolName(name string) bool {
	if len(name) < 1 || len(name) > 64 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'A' && c <= 'Z',
			c >= 'a' && c <= 'z',
			c >= '0' && c <= '9',
			c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

func buildParameters(adapter string, override json.RawMessage) (json.RawMessage, error) {
	if len(bytes.TrimSpace(override)) > 0 {
		return validateParameterOverride(override)
	}
	var def string
	switch adapter {
	case adapterSynthetic:
		def = syntheticSchema
	case adapterFSRead:
		def = fsReadSchema
	case adapterFSWrite:
		def = fsWriteSchema
	case adapterFSList:
		def = fsListSchema
	case adapterCmdRun:
		def = cmdRunSchema
	case adapterHTTPFetch:
		def = httpFetchSchema
	default:
		return nil, fmt.Errorf("unknown adapter %q", adapter)
	}
	return json.RawMessage([]byte(def)), nil
}

func validateParameterOverride(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, errors.New("parameters must be a JSON object")
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil, fmt.Errorf("parameters must be a valid JSON object: %w", err)
	}
	if obj == nil {
		return nil, errors.New("parameters must be a JSON object")
	}
	out := make(json.RawMessage, len(raw))
	copy(out, raw)
	return out, nil
}

func validateLimits(name string, spec Spec) error {
	if spec.TimeoutSeconds < 0 || spec.TimeoutSeconds > maxTimeoutSeconds {
		return fmt.Errorf("tool %q: timeout_seconds must be between 0 and %d (0 uses adapter default), got %d", name, maxTimeoutSeconds, spec.TimeoutSeconds)
	}
	if spec.MaxOutputBytes < 0 || spec.MaxOutputBytes > maxOutputBytesLimit {
		return fmt.Errorf("tool %q: max_output_bytes must be between 0 and %d (0 uses adapter default), got %d", name, maxOutputBytesLimit, spec.MaxOutputBytes)
	}
	if spec.MaxFileBytes < 0 || spec.MaxFileBytes > maxFileBytesLimit {
		return fmt.Errorf("tool %q: max_file_bytes must be between 0 and %d (0 uses adapter default), got %d", name, maxFileBytesLimit, spec.MaxFileBytes)
	}
	return nil
}

func timeoutDuration(seconds, def int) time.Duration {
	if seconds == 0 {
		seconds = def
	}
	return time.Duration(seconds) * time.Second
}

func resolveWorkspace(ws string) (string, error) {
	if strings.TrimSpace(ws) == "" {
		return "", errors.New("workspace is required for fs.* and cmd.run tools")
	}
	abs, err := filepath.Abs(ws)
	if err != nil {
		return "", fmt.Errorf("resolve workspace %q: %w", ws, err)
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("workspace %q does not exist", ws)
		}
		return "", fmt.Errorf("resolve workspace %q: %w", ws, err)
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", fmt.Errorf("stat workspace %q: %w", ws, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("workspace %q is not a directory", ws)
	}
	return real, nil
}

func validateProgramName(program string) error {
	if program == "" || strings.TrimSpace(program) == "" {
		return errors.New("must not be empty")
	}
	if strings.ContainsAny(program, `/\`) {
		return errors.New("must not contain path separators")
	}
	if strings.IndexByte(program, 0) >= 0 {
		return errors.New("must not contain NUL bytes")
	}
	return nil
}

func (t *Tool) execSynthetic(call Call) Result {
	var output string
	if t.reply != "" {
		replacer := strings.NewReplacer(
			"{input}", call.Payload,
			"{service}", t.Service,
			"{name}", t.Name,
		)
		output = replacer.Replace(t.reply)
	} else {
		output = fmt.Sprintf("synthetic reply from %s: %s", t.Service, call.Payload)
	}
	return Result{
		Output:  output,
		Bytes:   len(output),
		Summary: fmt.Sprintf("synthetic reply (%d bytes)", len(output)),
	}
}

// decodeArgs decodes a strict JSON object into dst. Unknown fields, wrong
// field types, non-object values, and trailing data are rejected.
func decodeArgs(raw json.RawMessage, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("invalid arguments: expected a JSON object")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	for name, value := range fields {
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return fmt.Errorf("invalid arguments: field %q must not be null", name)
		}
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("invalid arguments: unexpected trailing data")
		}
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}
