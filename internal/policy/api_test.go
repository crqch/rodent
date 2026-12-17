package policy_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/crqch/rodent/internal/engine"
	"github.com/crqch/rodent/internal/policy"
)

func TestSocketClientAuthorizeCompleteAndErrors(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "rodentd.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer ln.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("/v1/health", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return
		}
		_ = json.NewEncoder(w).Encode(policy.HealthResponse{Status: "ok", Version: "0.1.0-beta.1"})
	})
	mux.HandleFunc("/v1/authorize", func(w http.ResponseWriter, r *http.Request) {
		var req policy.AuthorizeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if req.Agent == "bad" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(policy.ErrorResponse{Error: policy.ErrorBody{Type: "invalid_request", Message: "unknown agent"}})
			return
		}
		if req.Agent == "ghost" {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("plain failure"))
			return
		}
		_ = json.NewEncoder(w).Encode(policy.AuthorizeResponse{
			Allowed: true, FlowID: "fl-000042", Verdict: "authorized", Code: "AUTHORIZED",
			Trace: &engine.Trace{FlowID: "fl-000042", Verdict: "authorized", Code: "AUTHORIZED", Src: engine.Endpoint{ID: req.Agent}, Dst: engine.Endpoint{Name: req.Target}},
		})
	})
	mux.HandleFunc("/v1/complete", func(w http.ResponseWriter, r *http.Request) {
		var req policy.CompleteRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		if req.FlowID != "fl-000042" {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(policy.ErrorResponse{Error: policy.ErrorBody{Type: "pending_not_found", Message: "no pending flow"}})
			return
		}
		_ = json.NewEncoder(w).Encode(policy.CompleteResponse{Trace: &engine.Trace{
			FlowID: req.FlowID, Verdict: "delivered", Code: "DELIVERED", Response: req.Response, BytesResp: req.BytesResp,
		}})
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	c := policy.NewSocketClient(sock)
	defer c.Close()
	if c.SocketPath() != sock {
		t.Fatalf("socket path = %q", c.SocketPath())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	health, err := c.Health(ctx)
	if err != nil || health.Status != "ok" || health.Version != "0.1.0-beta.1" {
		t.Fatalf("health = %+v err=%v", health, err)
	}
	auth, err := c.Authorize(ctx, policy.AuthorizeRequest{Agent: "scout", Target: "web.search", Payload: "hello", MaxPayload: 1 << 20})
	if err != nil {
		t.Fatalf("authorize: %v", err)
	}
	if !auth.Allowed || auth.FlowID != "fl-000042" || auth.Trace == nil || auth.Trace.Code != "AUTHORIZED" {
		t.Fatalf("unexpected authorize response: %+v", auth)
	}
	comp, err := c.Complete(ctx, policy.CompleteRequest{FlowID: auth.FlowID, Response: "preview", BytesResp: 4096, Summary: "wrote 4096 bytes"})
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if comp.Trace == nil || comp.Trace.Verdict != "delivered" || comp.Trace.BytesResp != 4096 {
		t.Fatalf("unexpected complete response: %+v", comp.Trace)
	}

	// Structured API error.
	_, err = c.Authorize(ctx, policy.AuthorizeRequest{Agent: "bad", Target: "x"})
	var apiErr *policy.APIError
	if !errors.As(err, &apiErr) || !policy.IsAPIError(err) || apiErr.StatusCode != 400 || apiErr.Type != "invalid_request" || apiErr.Message != "unknown agent" {
		t.Fatalf("api error = %#v (err=%v)", apiErr, err)
	}
	// Raw non-JSON error body is wrapped in APIError too.
	_, err = c.Authorize(ctx, policy.AuthorizeRequest{Agent: "ghost", Target: "x"})
	apiErr = nil
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 500 || apiErr.Message != "plain failure" {
		t.Fatalf("raw api error = %#v (err=%v)", apiErr, err)
	}
	// Unknown pending flow -> 404 pending_not_found.
	_, err = c.Complete(ctx, policy.CompleteRequest{FlowID: "fl-999999"})
	apiErr = nil
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 404 || apiErr.Type != "pending_not_found" {
		t.Fatalf("complete missing flow error = %#v (err=%v)", apiErr, err)
	}
}

func TestSocketClientUnreachable(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "missing.sock")
	c := policy.NewSocketClient(sock)
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := c.Authorize(ctx, policy.AuthorizeRequest{Agent: "scout", Target: "web.search"})
	if err == nil || !contains(err.Error(), sock) || policy.IsAPIError(err) {
		t.Fatalf("unreachable error = %v", err)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
