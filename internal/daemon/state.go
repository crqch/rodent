package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"syscall"

	"github.com/crqch/rodent/internal/engine"
	"github.com/crqch/rodent/internal/manifest"
	"github.com/crqch/rodent/lab"
)

// acquireLock takes the same exclusive advisory lock on <state>.lock that the
// rodent CLI uses, creating the state directory if needed.
func acquireLock(path string) (*os.File, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create state directory: %w", err)
	}
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open state lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("lock state: %w", err)
	}
	return f, nil
}

func releaseLock(f *os.File) {
	if f == nil {
		return
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	_ = f.Close()
}

// loadEngine acquires the state lock and loads the state file fresh from disk.
// A missing state file is initialized from the embedded default lab and saved
// immediately, mirroring the CLI's loadState behavior.
func (s *Server) loadEngine() (*engine.Engine, *os.File, error) {
	lock, err := acquireLock(s.statePath)
	if err != nil {
		return nil, nil, &requestError{status: http.StatusInternalServerError, typ: "state_error", msg: err.Error()}
	}
	e, err := s.loadStateLocked()
	if err != nil {
		releaseLock(lock)
		return nil, nil, &requestError{status: http.StatusInternalServerError, typ: "state_error", msg: err.Error()}
	}
	return e, lock, nil
}

func (s *Server) loadStateLocked() (*engine.Engine, error) {
	data, err := os.ReadFile(s.statePath)
	if errors.Is(err, os.ErrNotExist) {
		topo, perr := manifest.Parse(lab.DefaultManifest)
		if perr != nil {
			return nil, fmt.Errorf("built-in manifest is broken: %w", perr)
		}
		st := engine.NewState(*topo, "built-in agentnet.net", lab.DefaultManifest, s.now().UTC())
		e := engine.New(st)
		e.Now = s.now
		if serr := saveStateFile(s.statePath, e.State); serr != nil {
			return nil, serr
		}
		return e, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read state: %w", err)
	}
	var st engine.State
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("state file %s is not valid JSON: %w", s.statePath, err)
	}
	if st.Version != engine.StateVersion {
		return nil, fmt.Errorf("state version %d is not supported (expected %d)", st.Version, engine.StateVersion)
	}
	e := engine.New(&st)
	e.Now = s.now
	return e, nil
}

// saveStateFile atomically replaces the state file using a temp file in the
// same directory, MarshalIndent JSON with a trailing newline, and mode 0644,
// matching the CLI's state format.
func saveStateFile(path string, st *engine.State) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create state directory: %w", err)
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("encode state: %w", err)
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(dir, ".state-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp state: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp state: %w", err)
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp state: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp state: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("replace state: %w", err)
	}
	cleanup = false
	return nil
}
