package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func testConfig(t *testing.T, name string) string {
	t.Helper()
	p, err := filepath.Abs(filepath.Join("..", "..", "experiments", "configs", name))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCLIVersionHelpUsage(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := runCLI([]string{"version"}, &out, &errOut); code != 0 || strings.TrimSpace(out.String()) != "rodent-harness "+version {
		t.Fatalf("version: code=%d out=%q err=%q", code, out.String(), errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if code := runCLI([]string{"help"}, &out, &errOut); code != 0 || !strings.Contains(out.String(), "USAGE") || !strings.Contains(out.String(), "OPENCODE_API_KEY") {
		t.Fatalf("help: code=%d out=%q", code, out.String())
	}
	out.Reset()
	errOut.Reset()
	if code := runCLI([]string{"bogus"}, &out, &errOut); code != 2 || !strings.Contains(errOut.String(), "unknown command") {
		t.Fatalf("unknown command: code=%d err=%q", code, errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if code := runCLI([]string{"run"}, &out, &errOut); code != 2 || !strings.Contains(errOut.String(), "--config") {
		t.Fatalf("run without config: code=%d err=%q", code, errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if code := runCLI([]string{"run", "--config", "x", "--task", "a", "--task-file", "b"}, &out, &errOut); code != 2 || !strings.Contains(errOut.String(), "mutually exclusive") {
		t.Fatalf("task conflict: code=%d err=%q", code, errOut.String())
	}
}

func TestCLIValidate(t *testing.T) {
	cfg := testConfig(t, "scout-research.json")
	fixture, err := filepath.Abs(filepath.Join("..", "..", "experiments", "fixtures", "workspace"))
	if err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := runCLI([]string{"validate", "--config", cfg, "--workspace", fixture}, &out, &errOut); code != 0 {
		t.Fatalf("validate: code=%d out=%q err=%q", code, out.String(), errOut.String())
	}
	for _, want := range []string{"config OK", "agent      scout", "model      deepseek-v4.1-flash @ https://opencode.ai/inference/go/openai/v1", "tools      4 (web_search, notes_store, sandbox_run, shell_exec)"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("validate output missing %q:\n%s", want, out.String())
		}
	}
	out.Reset()
	errOut.Reset()
	if code := runCLI([]string{"validate", "--config", cfg, "--workspace", fixture, "--json"}, &out, &errOut); code != 0 {
		t.Fatalf("validate json: code=%d err=%q", code, errOut.String())
	}
	if !strings.Contains(out.String(), `"valid": true`) || !strings.Contains(out.String(), `"agent": "scout"`) || !strings.Contains(out.String(), `"model": "deepseek-v4.1-flash"`) {
		t.Fatalf("validate json output = %s", out.String())
	}
	// Bad workspace override fails validation of workspace-bound tools.
	out.Reset()
	errOut.Reset()
	if code := runCLI([]string{"validate", "--config", cfg, "--workspace", filepath.Join(t.TempDir(), "missing")}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "workspace") {
		t.Fatalf("bad workspace: code=%d err=%q", code, errOut.String())
	}
}

func TestCLIRunFailsFastOnMissingKeyOrDaemon(t *testing.T) {
	cfg := testConfig(t, "oncall-wan.json")
	t.Setenv("OPENCODE_API_KEY", "")
	var out, errOut bytes.Buffer
	if code := runCLI([]string{"run", "--config", cfg}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "OPENCODE_API_KEY") {
		t.Fatalf("missing key: code=%d err=%q", code, errOut.String())
	}
	t.Setenv("OPENCODE_API_KEY", "test-key")
	out.Reset()
	errOut.Reset()
	sock := filepath.Join(t.TempDir(), "missing.sock")
	if code := runCLI([]string{"run", "--config", cfg, "--socket", sock}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "rodentd is not reachable") {
		t.Fatalf("missing daemon: code=%d err=%q", code, errOut.String())
	}
}
