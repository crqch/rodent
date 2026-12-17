// Package daemon implements rodentd, a local Unix-socket HTTP gateway that
// lets agent harnesses authorize and complete tool flows against the rodent
// network emulator. It intentionally exposes only the data-plane endpoints:
// health, authorize, and complete.
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/crqch/rodent/internal/engine"
	"github.com/crqch/rodent/internal/policy"
)

// Version is the rodentd release version; release builds override it with -ldflags.
var Version = "0.1.0-beta.1"

const (
	socketDialTimeout = 300 * time.Millisecond
	shutdownTimeout   = 5 * time.Second
)

// Options configures a Server.
type Options struct {
	SocketPath string
	StatePath  string
	Now        func() time.Time // default time.Now
	Logf       func(format string, args ...any)
}

// Server is the rodentd data-plane server. All state file work is serialized
// per Server and coordinated with the rodent CLI through the shared state lock.
type Server struct {
	socketPath string
	statePath  string
	now        func() time.Time
	logf       func(format string, args ...any)
	mu         sync.Mutex
}

// New validates options and constructs a Server. It does not touch the state
// file or the socket; those are opened lazily by requests and Serve.
func New(opts Options) (*Server, error) {
	if strings.TrimSpace(opts.SocketPath) == "" {
		return nil, errors.New("socket path is required")
	}
	if strings.TrimSpace(opts.StatePath) == "" {
		return nil, errors.New("state path is required")
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &Server{
		socketPath: opts.SocketPath,
		statePath:  opts.StatePath,
		now:        now,
		logf:       opts.Logf,
	}, nil
}

// Handler returns the pure HTTP handler for the data-plane API. It is usable
// directly with httptest without opening a Unix socket.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(s.route)
}

func (s *Server) route(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/v1/health":
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeError(w, http.StatusMethodNotAllowed, "method_not_allowed",
				fmt.Sprintf("method %s is not allowed for %s", r.Method, r.URL.Path))
			return
		}
		s.handleHealth(w)
	case "/v1/authorize":
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeError(w, http.StatusMethodNotAllowed, "method_not_allowed",
				fmt.Sprintf("method %s is not allowed for %s", r.Method, r.URL.Path))
			return
		}
		s.handleAuthorize(w, r)
	case "/v1/complete":
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeError(w, http.StatusMethodNotAllowed, "method_not_allowed",
				fmt.Sprintf("method %s is not allowed for %s", r.Method, r.URL.Path))
			return
		}
		s.handleComplete(w, r)
	default:
		writeError(w, http.StatusNotFound, "not_found",
			fmt.Sprintf("unknown path %q", r.URL.Path))
	}
}

type healthResponse struct {
	Status  string `json:"status"`
	Version string `json:"version"`
}

func (s *Server) handleHealth(w http.ResponseWriter) {
	writeJSON(w, http.StatusOK, healthResponse{Status: "ok", Version: Version})
}

func (s *Server) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	var req policy.AuthorizeRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", requestBodyError(err))
		return
	}
	resp, err := s.authorize(req)
	if err != nil {
		writeRequestError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleComplete(w http.ResponseWriter, r *http.Request) {
	var req policy.CompleteRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", requestBodyError(err))
		return
	}
	resp, err := s.complete(req)
	if err != nil {
		writeRequestError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// authorize performs one serialized state transaction: lock the shared state
// lock, load the state fresh from disk, run engine.Authorize, save on success,
// and release the lock.
func (s *Server) authorize(req policy.AuthorizeRequest) (*policy.AuthorizeResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	e, lock, err := s.loadEngine()
	if err != nil {
		return nil, err
	}
	defer releaseLock(lock)

	auth, err := e.Authorize(req.Agent, req.Target, engine.TraceOptions{
		Payload:    req.Payload,
		Port:       req.Port,
		Protocol:   req.Protocol,
		TTL:        req.TTL,
		MaxPayload: req.MaxPayload,
	})
	if err != nil {
		return nil, &requestError{status: http.StatusBadRequest, typ: "invalid_request", msg: err.Error()}
	}
	if err := saveStateFile(s.statePath, e.State); err != nil {
		return nil, &requestError{status: http.StatusInternalServerError, typ: "state_error", msg: err.Error()}
	}

	resp := &policy.AuthorizeResponse{
		Allowed: auth.Allowed,
		FlowID:  auth.FlowID,
		Trace:   auth.Trace,
	}
	if auth.Trace != nil {
		resp.Verdict = auth.Trace.Verdict
		resp.Code = auth.Trace.Code
	}
	return resp, nil
}

// complete performs one serialized state transaction: lock the shared state
// lock, load the state fresh from disk, prune expired entries, run
// engine.Complete, save on success, and release the lock.
func (s *Server) complete(req policy.CompleteRequest) (*policy.CompleteResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	e, lock, err := s.loadEngine()
	if err != nil {
		return nil, err
	}
	defer releaseLock(lock)

	e.Prune()
	trace, err := e.Complete(&engine.Authorization{FlowID: req.FlowID, Allowed: true}, engine.Completion{
		Response:  req.Response,
		BytesResp: req.BytesResp,
		Summary:   req.Summary,
		Synthetic: req.Synthetic,
	})
	if err != nil {
		if errors.Is(err, engine.ErrPendingNotFound) {
			return nil, &requestError{status: http.StatusNotFound, typ: "pending_not_found", msg: err.Error()}
		}
		return nil, &requestError{status: http.StatusConflict, typ: "conflict", msg: err.Error()}
	}
	if err := saveStateFile(s.statePath, e.State); err != nil {
		return nil, &requestError{status: http.StatusInternalServerError, typ: "state_error", msg: err.Error()}
	}
	return &policy.CompleteResponse{Trace: trace}, nil
}

// decodeJSON enforces the 8 MiB body limit, rejects unknown fields, and
// rejects trailing JSON values.
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, policy.MaxRequestBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("request body must contain a single JSON value")
		}
		return err
	}
	return nil
}

func requestBodyError(err error) string {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		return fmt.Sprintf("request body exceeds the %d byte limit", policy.MaxRequestBodyBytes)
	}
	if errors.Is(err, io.EOF) {
		return "request body is empty"
	}
	return "invalid request body: " + err.Error()
}

type requestError struct {
	status int
	typ    string
	msg    string
}

func (e *requestError) Error() string { return e.msg }

func writeRequestError(w http.ResponseWriter, err error) {
	var re *requestError
	if errors.As(err, &re) {
		writeError(w, re.status, re.typ, re.msg)
		return
	}
	writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
}

func writeError(w http.ResponseWriter, status int, typ, msg string) {
	writeJSON(w, status, policy.ErrorResponse{
		Error: policy.ErrorBody{Type: typ, Message: msg},
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		status = http.StatusInternalServerError
		data = []byte(`{"error":{"type":"internal_error","message":"encode response failed"}}`)
	}
	data = append(data, '\n')
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

// Serve listens on the configured Unix socket and serves the HTTP API until
// ctx is cancelled. It removes the socket before returning and returns nil on
// normal cancellation.
func (s *Server) Serve(ctx context.Context) error {
	if err := os.MkdirAll(filepath.Dir(s.socketPath), 0o755); err != nil {
		return fmt.Errorf("create socket directory: %w", err)
	}

	if fi, err := os.Lstat(s.socketPath); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return fmt.Errorf("refusing to replace %s: existing path is not a Unix socket", s.socketPath)
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Geteuid() {
			return fmt.Errorf("refusing to replace socket %s: owned by uid %d, not current uid %d", s.socketPath, st.Uid, os.Geteuid())
		}
		conn, derr := net.DialTimeout("unix", s.socketPath, socketDialTimeout)
		if derr == nil {
			_ = conn.Close()
			return fmt.Errorf("rodentd is already listening on %s", s.socketPath)
		}
		if rerr := os.Remove(s.socketPath); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
			return fmt.Errorf("remove stale socket %s: %w", s.socketPath, rerr)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect socket path %s: %w", s.socketPath, err)
	}

	ln, err := net.Listen("unix", s.socketPath)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", s.socketPath, err)
	}
	defer func() {
		_ = os.Remove(s.socketPath)
	}()
	if err := os.Chmod(s.socketPath, 0o600); err != nil {
		_ = ln.Close()
		return fmt.Errorf("chmod socket %s: %w", s.socketPath, err)
	}

	httpSrv := &http.Server{Handler: s.Handler()}
	errCh := make(chan error, 1)
	go func() {
		errCh <- httpSrv.Serve(ln)
	}()
	if s.logf != nil {
		s.logf("rodentd listening on unix://%s (state %s)", s.socketPath, s.statePath)
	}

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		shErr := httpSrv.Shutdown(shutdownCtx)
		if shErr != nil {
			_ = httpSrv.Close()
		}
		<-errCh
		if shErr != nil {
			return fmt.Errorf("shutdown: %w", shErr)
		}
		return nil
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("serve: %w", err)
		}
		return nil
	}
}
