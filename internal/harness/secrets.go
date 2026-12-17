package harness

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DefaultAPIKeyFile is the fallback location for an OpenCode API key when
// neither model.api_key_file nor the configured environment variable is set.
// The file must be readable only by the current user (mode 0600).
const DefaultAPIKeyFile = "~/.config/rodent/opencode.key"

// ErrAPIKeyUnavailable means no key was configured via file, environment, or
// the default fallback path. Other errors from ResolveAPIKey indicate a
// configured key file that exists but is unreadable, empty, or insecure.
var ErrAPIKeyUnavailable = errors.New("API key not available")

func expandHome(path string) (string, error) {
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return "", errors.New("cannot determine home directory")
		}
		if path == "~" {
			return home, nil
		}
		return filepath.Join(home, strings.TrimPrefix(path, "~/")), nil
	}
	return path, nil
}

func readKeyFile(path, display string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("read API key file %s: %w", display, err)
	}
	if info.IsDir() {
		return "", fmt.Errorf("API key path %s is a directory", display)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return "", fmt.Errorf("API key file %s has insecure permissions %04o; run: chmod 600 %s", display, perm, display)
	}
	if info.Size() > 64<<10 {
		return "", fmt.Errorf("API key file %s is too large (%d bytes)", display, info.Size())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read API key file %s: %w", display, err)
	}
	key := strings.TrimSpace(string(data))
	if key == "" {
		return "", fmt.Errorf("API key file %s is empty", display)
	}
	if strings.ContainsAny(key, " \t\r\n") {
		return "", fmt.Errorf("API key file %s must contain a single key without whitespace", display)
	}
	return key, nil
}

// ResolveAPIKey finds the model API key without ever logging or returning it
// in errors. Resolution order:
//
//  1. cfg.Model.APIKeyFile when explicitly set (supports ~ expansion); it must
//     be a 0600-style file (no group/other permissions). There is no env
//     fallback in this case, so a broken explicit path fails loudly.
//  2. Environment variable cfg.Model.APIKeyEnv (default OPENCODE_API_KEY).
//  3. DefaultAPIKeyFile (~/.config/rodent/opencode.key) when that file exists.
//
// The returned source is a non-secret description such as "env OPENCODE_API_KEY"
// or "file ~/.config/rodent/opencode.key".
func ResolveAPIKey(cfg *Config) (key, source string, err error) {
	if cfg == nil {
		return "", "", errors.New("nil config")
	}
	if file := strings.TrimSpace(cfg.Model.APIKeyFile); file != "" {
		path, perr := expandHome(file)
		if perr != nil {
			return "", "", fmt.Errorf("API key file %s: %w", file, perr)
		}
		k, rerr := readKeyFile(path, file)
		if rerr != nil {
			return "", "", rerr
		}
		return k, "file " + file, nil
	}
	envName := strings.TrimSpace(cfg.Model.APIKeyEnv)
	if envName == "" {
		envName = DefaultAPIKeyEnv
	}
	if v := strings.TrimSpace(os.Getenv(envName)); v != "" {
		return v, "env " + envName, nil
	}
	if path, perr := expandHome(DefaultAPIKeyFile); perr == nil {
		if _, serr := os.Stat(path); serr == nil {
			k, rerr := readKeyFile(path, DefaultAPIKeyFile)
			if rerr != nil {
				return "", "", rerr
			}
			return k, "file " + DefaultAPIKeyFile, nil
		} else if !errors.Is(serr, os.ErrNotExist) {
			return "", "", fmt.Errorf("API key file %s: %w", DefaultAPIKeyFile, serr)
		}
	}
	return "", "", fmt.Errorf("%w: set $%s, pass --api-key-file FILE, set model.api_key_file, or create %s with mode 0600",
		ErrAPIKeyUnavailable, envName, DefaultAPIKeyFile)
}
