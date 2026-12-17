// Command rodentd is the local Unix-socket policy daemon for rodent agent
// harnesses.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/crqch/rodent/internal/daemon"
	"github.com/crqch/rodent/internal/policy"
)

const defaultStatePath = ".rodent/state.json"

const usageText = `rodentd ` + daemon.Version + ` — local data-plane gateway for agent harnesses

USAGE
  rodentd [--socket <path>] [--state <path>]

OPTIONS
  --socket <path>   Unix socket to listen on
                    (default: $RODENT_SOCKET or ` + policy.DefaultSocketPath + `)
  --state <path>    state file shared with the rodent CLI
                    (default: $RODENT_STATE or ` + defaultStatePath + `)
  --version         print version
  -h, --help        show this help

ENDPOINTS (HTTP over the Unix socket, JSON)
  GET  /v1/health
  POST /v1/authorize
  POST /v1/complete
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, os.Getenv))
}

func run(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	socketPath := getenv("RODENT_SOCKET")
	if socketPath == "" {
		socketPath = policy.DefaultSocketPath
	}
	statePath := getenv("RODENT_STATE")
	if statePath == "" {
		statePath = defaultStatePath
	}

	showHelp := false
	showVersion := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--help" || arg == "-h":
			showHelp = true
		case arg == "--version":
			showVersion = true
		case arg == "--socket" || arg == "--state":
			if i+1 >= len(args) {
				fmt.Fprintf(stderr, "rodentd: %s requires a value\n", arg)
				return 2
			}
			i++
			val := args[i]
			if val == "" {
				fmt.Fprintf(stderr, "rodentd: %s requires a non-empty value\n", arg)
				return 2
			}
			if arg == "--socket" {
				socketPath = val
			} else {
				statePath = val
			}
		case strings.HasPrefix(arg, "--socket="):
			val := strings.TrimPrefix(arg, "--socket=")
			if val == "" {
				fmt.Fprintln(stderr, "rodentd: --socket requires a non-empty value")
				return 2
			}
			socketPath = val
		case strings.HasPrefix(arg, "--state="):
			val := strings.TrimPrefix(arg, "--state=")
			if val == "" {
				fmt.Fprintln(stderr, "rodentd: --state requires a non-empty value")
				return 2
			}
			statePath = val
		default:
			fmt.Fprintf(stderr, "rodentd: unexpected argument %q\n", arg)
			return 2
		}
	}
	if showHelp {
		fmt.Fprint(stdout, usageText)
		return 0
	}
	if showVersion {
		fmt.Fprintf(stdout, "rodentd %s\n", daemon.Version)
		return 0
	}

	srv, err := daemon.New(daemon.Options{
		SocketPath: socketPath,
		StatePath:  statePath,
		Logf: func(format string, args ...any) {
			fmt.Fprintf(stdout, format+"\n", args...)
		},
	})
	if err != nil {
		fmt.Fprintf(stderr, "rodentd: %v\n", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := srv.Serve(ctx); err != nil {
		fmt.Fprintf(stderr, "rodentd: %v\n", err)
		return 1
	}
	return 0
}
