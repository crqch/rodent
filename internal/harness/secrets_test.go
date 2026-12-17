package harness_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crqch/rodent/internal/harness"
)

func keyTestConfig(t *testing.T) *harness.Config {
	t.Helper()
	cfg := &harness.Config{Agent: "s", SystemPrompt: "x"}
	if err := cfg.ApplyDefaults(); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func writeKeyFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func TestResolveAPIKeyPrecedenceAndFallback(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("OPENCODE_API_KEY", "")
	cfg := keyTestConfig(t)

	// No env and no default file -> unavailable sentinel.
	_, _, err := harness.ResolveAPIKey(cfg)
	if !errors.Is(err, harness.ErrAPIKeyUnavailable) {
		t.Fatalf("missing key error = %v, want ErrAPIKeyUnavailable", err)
	}

	// Default fallback file.
	defaultPath := filepath.Join(home, ".config", "rodent", "opencode.key")
	writeKeyFile(t, defaultPath, "oc_sk_from_file\n", 0o600)
	key, source, err := harness.ResolveAPIKey(cfg)
	if err != nil || key != "oc_sk_from_file" || source != "file "+harness.DefaultAPIKeyFile {
		t.Fatalf("default file => key=%q source=%q err=%v", key, source, err)
	}

	// Environment variable wins over the default fallback file.
	t.Setenv("OPENCODE_API_KEY", "oc_sk_env\n")
	key, source, err = harness.ResolveAPIKey(cfg)
	if err != nil || key != "oc_sk_env" || source != "env OPENCODE_API_KEY" {
		t.Fatalf("env => key=%q source=%q err=%v", key, source, err)
	}

	// Explicit model.api_key_file wins over the environment and supports ~.
	writeKeyFile(t, filepath.Join(home, "explicit.key"), "oc_sk_explicit", 0o600)
	cfg.Model.APIKeyFile = "~/explicit.key"
	key, source, err = harness.ResolveAPIKey(cfg)
	if err != nil || key != "oc_sk_explicit" || source != "file ~/explicit.key" {
		t.Fatalf("explicit file => key=%q source=%q err=%v", key, source, err)
	}
}

func TestResolveAPIKeyRejectsInsecureAndInvalidFiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("OPENCODE_API_KEY", "oc_sk_env")
	cfg := keyTestConfig(t)

	defaultPath := filepath.Join(home, ".config", "rodent", "opencode.key")
	// An insecure default file is an error rather than a silent fallback.
	t.Setenv("OPENCODE_API_KEY", "")
	writeKeyFile(t, defaultPath, "oc_sk_default", 0o644)
	if _, _, err := harness.ResolveAPIKey(cfg); err == nil || !strings.Contains(err.Error(), "insecure permissions") || errors.Is(err, harness.ErrAPIKeyUnavailable) {
		t.Fatalf("insecure default file error = %v", err)
	}

	// Explicit file errors do not fall back to env or the default path.
	t.Setenv("OPENCODE_API_KEY", "oc_sk_env")
	if err := os.Chmod(defaultPath, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.Model.APIKeyFile = filepath.Join(home, "missing.key")
	if _, _, err := harness.ResolveAPIKey(cfg); err == nil || !strings.Contains(err.Error(), "read API key file") || errors.Is(err, harness.ErrAPIKeyUnavailable) {
		t.Fatalf("missing explicit file error = %v", err)
	}
	cfg.Model.APIKeyFile = defaultPath
	if err := os.Chmod(defaultPath, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, _, err := harness.ResolveAPIKey(cfg); err == nil || !strings.Contains(err.Error(), "insecure permissions") {
		t.Fatalf("insecure explicit file error = %v", err)
	}

	// Empty / multi-line files are rejected.
	bad := filepath.Join(home, "bad.key")
	writeKeyFile(t, bad, "   \n", 0o600)
	cfg.Model.APIKeyFile = bad
	if _, _, err := harness.ResolveAPIKey(cfg); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("empty key file error = %v", err)
	}
	writeKeyFile(t, bad, "line1\nline2\n", 0o600)
	if _, _, err := harness.ResolveAPIKey(cfg); err == nil || !strings.Contains(err.Error(), "without whitespace") {
		t.Fatalf("multi-line key file error = %v", err)
	}
}
