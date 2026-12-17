package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/crqch/rodent/internal/engine"
)

type fileSig struct {
	mod  int64
	size int64
}

func sigOf(path string) fileSig {
	fi, err := os.Stat(path)
	if err != nil {
		return fileSig{}
	}
	return fileSig{mod: fi.ModTime().UnixNano(), size: fi.Size()}
}

// cmdMonitor follows the state file and prints events appended by other
// rodent invocations. It never holds the state lock, so it cannot block
// traffic-generating commands.
func (a *App) cmdMonitor(args []string) error {
	fromNow := false
	for _, arg := range args {
		switch arg {
		case "--from-now":
			fromNow = true
		default:
			return usageError("unexpected argument %q\nusage: rodent monitor [--from-now]", arg)
		}
	}
	// Make sure the state file exists before we start watching it.
	e, release, err := a.loadState()
	if err != nil {
		return err
	}
	release()
	path := a.statePath()
	_ = e

	st, err := readStateSnapshot(path)
	if err != nil {
		return fmt.Errorf("read state for monitor: %w", err)
	}
	enc := json.NewEncoder(a.Out)
	emit := func(ev engine.Event) error {
		if a.JSON {
			return enc.Encode(ev)
		}
		a.printEvent(ev)
		return nil
	}

	// Mark all existing events as seen; optionally print the tail as context.
	lastID := uint64(0)
	if len(st.Runtime.Events) > 0 {
		lastID = st.Runtime.Events[len(st.Runtime.Events)-1].ID
	}
	if !a.JSON {
		fmt.Fprintf(a.Out, "%s  %s\n", a.Pal.bold("MONITOR"), a.Pal.dim(fmt.Sprintf("watching %s · Ctrl-C to stop", path)))
	}
	if !fromNow {
		start := len(st.Runtime.Events) - 5
		if start < 0 {
			start = 0
		}
		for _, ev := range st.Runtime.Events[start:] {
			if err := emit(ev); err != nil {
				return err
			}
		}
	}
	if !a.JSON {
		fmt.Fprintf(a.Out, "%s\n", a.Pal.dim("── live ──"))
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ticker := time.NewTicker(120 * time.Millisecond)
	defer ticker.Stop()
	sig := sigOf(path)
	for {
		select {
		case <-ctx.Done():
			if !a.JSON {
				fmt.Fprintf(a.Out, "\n%s\n", a.Pal.dim("monitor stopped"))
			}
			return nil
		case <-ticker.C:
			next := sigOf(path)
			if next == sig {
				continue
			}
			sig = next
			snap, err := readStateSnapshot(path)
			if err != nil {
				continue // state is being replaced; retry on the next tick
			}
			// A reset or apply rewinds the event counter. Start following the
			// new log from its beginning instead of waiting for IDs to catch up.
			logHead := snap.Runtime.NextEventID - 1
			if logHead < lastID {
				if !a.JSON {
					fmt.Fprintf(a.Out, "%s\n", a.Pal.dim("── state re-applied · following new event log ──"))
				}
				lastID = 0
			}
			for _, ev := range snap.Runtime.Events {
				if ev.ID > lastID {
					if err := emit(ev); err != nil {
						return err
					}
					lastID = ev.ID
				}
			}
		}
	}
}
