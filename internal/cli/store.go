package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/crqch/rodent/internal/engine"
	"github.com/crqch/rodent/internal/manifest"
	"github.com/crqch/rodent/internal/model"
	"github.com/crqch/rodent/lab"
)

const defaultStatePath = ".rodent/state.json"

func (a *App) statePath() string {
	if a.StatePath != "" {
		return a.StatePath
	}
	if p := os.Getenv("RODENT_STATE"); p != "" {
		return p
	}
	return defaultStatePath
}

func (a *App) clock() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func acquireLock(path string, exclusive bool) (*os.File, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create state directory: %w", err)
	}
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open state lock: %w", err)
	}
	how := syscall.LOCK_SH
	if exclusive {
		how = syscall.LOCK_EX
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		f.Close()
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

func (a *App) newEngineFromManifest(name, src string) (*engine.Engine, error) {
	topo, err := manifest.Parse(src)
	if err != nil {
		return nil, err
	}
	st := engine.NewState(*topo, name, src, a.clock().UTC())
	e := engine.New(st)
	e.Now = a.clock
	return e, nil
}

func (a *App) defaultEngine() (*engine.Engine, error) {
	e, err := a.newEngineFromManifest("built-in agentnet.net", lab.DefaultManifest)
	if err != nil {
		return nil, fmt.Errorf("built-in manifest is broken: %w", err)
	}
	return e, nil
}

func cloneEngine(e *engine.Engine) (*engine.Engine, error) {
	st, err := e.State.Clone()
	if err != nil {
		return nil, err
	}
	ne := engine.New(st)
	ne.Now = e.Now
	return ne, nil
}

// loadState acquires an exclusive lock, loads the state file (creating it from
// the built-in lab if missing), and returns the engine plus a release func.
func (a *App) loadState() (*engine.Engine, func(), error) {
	path := a.statePath()
	lock, err := acquireLock(path, true)
	if err != nil {
		return nil, nil, err
	}
	release := func() { releaseLock(lock) }
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		e, derr := a.defaultEngine()
		if derr != nil {
			release()
			return nil, nil, derr
		}
		if serr := a.saveState(e); serr != nil {
			release()
			return nil, nil, serr
		}
		return e, release, nil
	}
	if err != nil {
		release()
		return nil, nil, fmt.Errorf("read state: %w", err)
	}
	var st engine.State
	if err := json.Unmarshal(data, &st); err != nil {
		release()
		return nil, nil, fmt.Errorf("state file %s is not valid JSON (%v); run 'rodent reset' or 'rodent apply <manifest>' to rebuild it", path, err)
	}
	if st.Version != engine.StateVersion {
		release()
		return nil, nil, fmt.Errorf("state version %d is not supported (expected %d); run 'rodent apply <manifest>'", st.Version, engine.StateVersion)
	}
	e := engine.New(&st)
	e.Now = a.clock
	return e, release, nil
}

func (a *App) saveState(e *engine.Engine) error {
	path := a.statePath()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(e.State, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(dir, ".state-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// readStateSnapshot reads and parses the state without taking a lock or
// creating anything. monitor uses it to follow atomic file replacements.
func readStateSnapshot(path string) (*engine.State, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var st engine.State
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

func countRules(t *model.Topology) (total, enabled int) {
	for i := range t.Lans {
		for _, r := range append(append([]model.Rule{}, t.Lans[i].Egress...), t.Lans[i].Ingress...) {
			total++
			if r.Enabled {
				enabled++
			}
		}
	}
	return
}

func topologyDigest(t *model.Topology, manifestName string) string {
	total, enabled := countRules(t)
	up := 0
	for _, l := range t.WanLinks {
		if l.Status == "up" {
			up++
		}
	}
	return fmt.Sprintf("%s: %d sites · %d VLANs · %d agents · %d tools · %d WAN links (%d up) · %d rules (%d enabled)",
		manifestName, len(t.Sites), len(t.Lans), len(t.Agents), len(t.Tools), len(t.WanLinks), up, total, enabled)
}

// resolveLanChainArgs checks the common positional pieces for fw commands.
func ensureNoExtra(args []string, usage string) error {
	if len(args) > 0 {
		return usageError("unexpected argument %q\n%s", args[0], usage)
	}
	return nil
}
