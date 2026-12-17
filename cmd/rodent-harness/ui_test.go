package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIUIFlagsAndErrors(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := runCLI([]string{"ui", "--help"}, &out, &errOut); code != 0 {
		t.Fatalf("ui --help code = %d err=%q", code, errOut.String())
	}
	for _, want := range []string{"HARNESS WORKBENCH OPTIONS", "--scenario-root", "--config-root", "--workspace-root", "--addr", "rodent-harness ui"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("ui help missing %q:\n%s", want, out.String())
		}
	}
	if code := runCLI([]string{"help"}, &out, &errOut); code != 0 {
		t.Fatalf("help code = %d", code)
	}
	if !strings.Contains(out.String(), "rodent-harness ui") {
		t.Fatalf("main help missing ui subcommand:\n%s", out.String())
	}

	tests := []struct {
		name     string
		args     []string
		code     int
		contains string
	}{
		{"non-loopback", []string{"ui", "--addr", "0.0.0.0:0"}, 2, "loopback"},
		{"non-loopback ipv6", []string{"ui", "--addr", "[::]:0"}, 2, "loopback"},
		{"bad addr", []string{"ui", "--addr", "nope"}, 2, "invalid --addr"},
		{"bad port", []string{"ui", "--addr", "127.0.0.1:99999"}, 2, "invalid --addr port"},
		{"missing value", []string{"ui", "--state"}, 2, "requires a value"},
		{"missing config root value", []string{"ui", "--config-root"}, 2, "requires a value"},
		{"unknown flag", []string{"ui", "--bogus"}, 2, "unknown ui flag"},
		{"missing scenario registry", []string{"ui", "--scenario-root", filepath.Join(t.TempDir(), "missing"), "--state", filepath.Join(t.TempDir(), "state.json"), "--transcript-dir", t.TempDir()}, 1, "scenario registry"},
		{"missing workspace root", []string{"ui", "--scenario-root", filepath.Join(repoRoot, "experiments"), "--workspace-root", filepath.Join(t.TempDir(), "missing"), "--config-root", t.TempDir(), "--state", filepath.Join(t.TempDir(), "state.json"), "--transcript-dir", t.TempDir()}, 1, "workspace root"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out.Reset()
			errOut.Reset()
			code := runCLI(tc.args, &out, &errOut)
			if code != tc.code {
				t.Fatalf("code = %d, want %d; out=%q err=%q", code, tc.code, out.String(), errOut.String())
			}
			if !strings.Contains(errOut.String(), tc.contains) {
				t.Fatalf("stderr = %q, want substring %q", errOut.String(), tc.contains)
			}
		})
	}
}

func TestUILoopbackHost(t *testing.T) {
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"127.0.0.1", "127.0.0.1", true},
		{"localhost", "127.0.0.1", true},
		{"::1", "::1", true},
		{"[::1]", "::1", true},
		{"0.0.0.0", "", false},
		{"", "", false},
		{"evil.example", "", false},
		{"192.168.1.10", "", false},
	}
	for _, tc := range cases {
		got, ok := uiLoopbackHost(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("uiLoopbackHost(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}
