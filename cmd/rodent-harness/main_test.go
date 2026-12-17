package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crqch/rodent/internal/cli"
	"github.com/crqch/rodent/internal/daemon"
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
	t.Setenv("HOME", t.TempDir())
	t.Setenv("OPENCODE_API_KEY", "")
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
	if !strings.Contains(out.String(), `"valid": true`) || !strings.Contains(out.String(), `"agent": "scout"`) || !strings.Contains(out.String(), `"model": "deepseek-v4.1-flash"`) || !strings.Contains(out.String(), `"api_key_set": false`) {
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
	t.Setenv("HOME", t.TempDir())
	cfg := testConfig(t, "oncall-wan.json")
	t.Setenv("OPENCODE_API_KEY", "")
	var out, errOut bytes.Buffer
	if code := runCLI([]string{"run", "--config", cfg}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "OPENCODE_API_KEY") || !strings.Contains(errOut.String(), "not available") {
		t.Fatalf("missing key: code=%d err=%q", code, errOut.String())
	}
	// Missing explicit key file fails fast (no env fallback).
	t.Setenv("OPENCODE_API_KEY", "test-key")
	out.Reset()
	errOut.Reset()
	if code := runCLI([]string{"run", "--config", cfg, "--api-key-file", filepath.Join(t.TempDir(), "nope.key")}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "read API key file") {
		t.Fatalf("missing key file: code=%d err=%q", code, errOut.String())
	}
	// Insecure explicit key file fails fast.
	badKey := filepath.Join(t.TempDir(), "opencode.key")
	if err := os.WriteFile(badKey, []byte("oc_sk_test"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(badKey, 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	if code := runCLI([]string{"run", "--config", cfg, "--api-key-file", badKey}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "insecure permissions") {
		t.Fatalf("insecure key file: code=%d err=%q", code, errOut.String())
	}
	// Default fallback file works without env; then the missing daemon check triggers.
	home := t.TempDir()
	t.Setenv("HOME", home)
	keyPath := filepath.Join(home, ".config", "rodent", "opencode.key")
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, []byte("oc_sk_test_file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(keyPath, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENCODE_API_KEY", "")
	out.Reset()
	errOut.Reset()
	sock := filepath.Join(t.TempDir(), "missing.sock")
	if code := runCLI([]string{"run", "--config", cfg, "--socket", sock}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "rodentd is not reachable") {
		t.Fatalf("missing daemon with default key file: code=%d err=%q", code, errOut.String())
	}
}

func TestCLIDemoScenariosRunWithoutKey(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("OPENCODE_API_KEY", "")
	fixture, err := filepath.Abs(filepath.Join("..", "..", "experiments", "fixtures", "workspace"))
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	sock := filepath.Join(work, "rodentd.sock")
	state := filepath.Join(work, "state.json")
	runsDir := filepath.Join(work, "runs")
	srv, err := daemon.New(daemon.Options{SocketPath: sock, StatePath: state})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("daemon did not stop")
		}
	})
	deadline := time.Now().Add(3 * time.Second)
	for {
		conn, derr := net.DialTimeout("unix", sock, 50*time.Millisecond)
		if derr == nil {
			conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon socket not ready: %v", derr)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Validate with --demo needs no API key and reports the demo provider.
	var out, errOut bytes.Buffer
	if code := runCLI([]string{"validate", "--demo", "--config", testConfig(t, "scout-research.json"), "--workspace", fixture, "--json"}, &out, &errOut); code != 0 {
		t.Fatalf("demo validate: code=%d err=%q out=%s", code, errOut.String(), out.String())
	}
	var validation map[string]any
	if err := json.Unmarshal(out.Bytes(), &validation); err != nil {
		t.Fatalf("validate json: %v", err)
	}
	if validation["provider"] != "demo" || validation["base_url"] != "demo://scripted" || validation["api_key_required"] != false || validation["demo_turns"].(float64) != 3 {
		t.Fatalf("demo validation = %+v", validation)
	}

	// Run the scout demo with zero key/cost and verify policy-routed tools.
	out.Reset()
	errOut.Reset()
	if code := runCLI([]string{"run", "--demo", "--config", testConfig(t, "scout-research.json"), "--workspace", fixture, "--socket", sock, "--transcript-dir", runsDir, "--json"}, &out, &errOut); code != 0 {
		t.Fatalf("demo scout run: code=%d err=%q out=%s", code, errOut.String(), out.String())
	}
	var sum map[string]any
	if err := json.Unmarshal(out.Bytes(), &sum); err != nil {
		t.Fatalf("scout summary json: %v\n%s", err, out.String())
	}
	if sum["status"] != "completed" || sum["model"] != "demo-scripted" || sum["base_url"] != "demo://scripted" ||
		sum["turns"].(float64) != 3 || sum["tool_calls"].(float64) != 2 || sum["allowed_calls"].(float64) != 2 ||
		sum["denied_calls"].(float64) != 0 || sum["total_tokens"].(float64) != 360 || sum["allowance_usd"].(float64) != 0 {
		t.Fatalf("scout demo summary = %+v", sum)
	}
	if !strings.Contains(sum["final_message"].(string), "Demo complete") {
		t.Fatalf("scout demo final message = %q", sum["final_message"])
	}
	data, err := os.ReadFile(sum["transcript_path"].(string))
	if err != nil || !bytes.Contains(data, []byte(`"type":"policy_decision"`)) || !bytes.Contains(data, []byte(`"research-eg-01"`)) {
		t.Fatalf("scout transcript missing policy audit: err=%v", err)
	}

	// WAN demo: LINK_DOWN before the operator brings the peering up, allowed after.
	runOncall := func() map[string]any {
		t.Helper()
		var o, e bytes.Buffer
		if code := runCLI([]string{"run", "--demo", "--config", testConfig(t, "oncall-wan.json"), "--socket", sock, "--transcript-dir", runsDir, "--json"}, &o, &e); code != 0 {
			t.Fatalf("oncall demo run: code=%d err=%q out=%s", code, e.String(), o.String())
		}
		var m map[string]any
		if err := json.Unmarshal(o.Bytes(), &m); err != nil {
			t.Fatalf("oncall summary json: %v", err)
		}
		return m
	}
	down := runOncall()
	if down["allowed_calls"].(float64) != 1 || down["denied_calls"].(float64) != 1 || down["tool_calls"].(float64) != 2 {
		t.Fatalf("oncall down summary = %+v", down)
	}
	var cliOut, cliErr bytes.Buffer
	if code := cli.Run([]string{"--state", state, "--no-color", "wan", "up", "incident-bridge"}, &cliOut, &cliErr, nil); code != 0 || !strings.Contains(cliOut.String(), "UP") {
		t.Fatalf("operator wan up failed: code=%d out=%q err=%q", code, cliOut.String(), cliErr.String())
	}
	up := runOncall()
	if up["allowed_calls"].(float64) != 2 || up["denied_calls"].(float64) != 0 {
		t.Fatalf("oncall up summary = %+v", up)
	}
}
