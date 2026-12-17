package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/crqch/rodent/internal/playground"
)

func uiLoopbackHost(host string) (string, bool) {
	h := strings.Trim(strings.TrimSpace(host), "[]")
	if strings.EqualFold(h, "localhost") {
		return "127.0.0.1", true
	}
	ip := net.ParseIP(h)
	if ip == nil || !ip.IsLoopback() {
		return "", false
	}
	return ip.String(), true
}

func cmdUI(args []string, stdout, stderr io.Writer) int {
	addr := "127.0.0.1:0"
	opts := playground.Options{Version: version}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		name, inline, hasInline := splitFlag(arg)
		needVal := func() (string, bool) {
			if hasInline {
				return inline, true
			}
			if i+1 >= len(args) {
				usageErr(stderr, "%s requires a value", name)
				return "", false
			}
			i++
			return args[i], true
		}
		switch name {
		case "--addr":
			v, ok := needVal()
			if !ok {
				return 2
			}
			addr = v
		case "--scenario-root":
			v, ok := needVal()
			if !ok {
				return 2
			}
			opts.ScenarioRoot = v
		case "--config-root":
			v, ok := needVal()
			if !ok {
				return 2
			}
			opts.ConfigRoot = v
		case "--workspace-root":
			v, ok := needVal()
			if !ok {
				return 2
			}
			opts.WorkspaceRoot = v
		case "--transcript-dir":
			v, ok := needVal()
			if !ok {
				return 2
			}
			opts.TranscriptDir = v
		case "--state":
			v, ok := needVal()
			if !ok {
				return 2
			}
			opts.StatePath = v
		case "--socket":
			v, ok := needVal()
			if !ok {
				return 2
			}
			opts.SocketPath = v
		case "--help", "-h":
			printHelp(stdout)
			return 0
		default:
			return usageErr(stderr, "unknown ui flag %q\nrun 'rodent-harness help'", arg)
		}
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || strings.TrimSpace(port) == "" {
		return usageErr(stderr, "invalid --addr %q (use a loopback host and port, e.g. 127.0.0.1:0)", addr)
	}
	portNum, err := strconv.Atoi(port)
	if err != nil || portNum < 0 || portNum > 65535 {
		return usageErr(stderr, "invalid --addr port %q", port)
	}
	listenHost, ok := uiLoopbackHost(host)
	if !ok {
		return usageErr(stderr, "ui only listens on loopback addresses (127.0.0.1, ::1, or localhost), got %q", addr)
	}

	srv, err := playground.New(opts)
	if err != nil {
		fmt.Fprintf(stderr, "rodent-harness: ui: %v\n", err)
		return 1
	}
	defer srv.Close()

	ln, err := net.Listen("tcp", net.JoinHostPort(listenHost, strconv.Itoa(portNum)))
	if err != nil {
		fmt.Fprintf(stderr, "rodent-harness: ui: cannot listen on %s: %v\n", addr, err)
		return 1
	}
	defer ln.Close()
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		fmt.Fprintf(stderr, "rodent-harness: ui: unexpected listener address %s\n", ln.Addr())
		return 1
	}
	url := "http://" + net.JoinHostPort(tcpAddr.IP.String(), strconv.Itoa(tcpAddr.Port)) + srv.AccessPath()

	httpSrv := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() { errCh <- httpSrv.Serve(ln) }()

	fmt.Fprintf(stdout, "rodent-harness workbench %s\n", version)
	fmt.Fprintf(stdout, "  open    %s\n", url)
	fmt.Fprintf(stdout, "  lab     templates %s · configs %s · workspace root %s\n", srv.ScenarioRoot(), srv.ConfigRoot(), srv.WorkspaceRoot())
	fmt.Fprintf(stdout, "  state   %s · transcripts %s\n", srv.StatePath(), srv.TranscriptDir())
	fmt.Fprintf(stdout, "  daemon  unix:%s\n", srv.SocketPath())
	fmt.Fprintf(stdout, "  note    local-only loopback server; every tool adapter still runs as your user\n")
	fmt.Fprintf(stdout, "  stop    Ctrl-C\n")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	select {
	case <-ctx.Done():
		srv.Close()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
		return 0
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintf(stderr, "rodent-harness: ui: %v\n", err)
			return 1
		}
		return 0
	}
}
