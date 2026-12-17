package daemon_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/crqch/rodent/internal/daemon"
	"github.com/crqch/rodent/internal/engine"
	"github.com/crqch/rodent/internal/policy"
)

func fixedClock(t time.Time) func() time.Time {
	return func() time.Time { return t }
}

func newTestServer(t *testing.T, statePath string, now func() time.Time) *daemon.Server {
	t.Helper()
	srv, err := daemon.New(daemon.Options{
		SocketPath: filepath.Join(t.TempDir(), "rodentd.sock"),
		StatePath:  statePath,
		Now:        now,
	})
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	return srv
}

func newTestHTTP(t *testing.T, statePath string, now func() time.Time) (*httptest.Server, *daemon.Server) {
	t.Helper()
	srv := newTestServer(t, statePath, now)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, srv
}

func request(t *testing.T, ts *httptest.Server, method, path, body string) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("%s %s: Content-Type = %q, want application/json", method, path, ct)
	}
	return resp.StatusCode, resp.Header, raw
}

func postJSON(t *testing.T, ts *httptest.Server, path string, in any) (int, []byte) {
	t.Helper()
	body, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	status, _, raw := request(t, ts, http.MethodPost, path, string(body))
	return status, raw
}

func decodeAuthorize(t *testing.T, raw []byte) policy.AuthorizeResponse {
	t.Helper()
	var resp policy.AuthorizeResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode authorize response %q: %v", raw, err)
	}
	return resp
}

func decodeComplete(t *testing.T, raw []byte) policy.CompleteResponse {
	t.Helper()
	var resp policy.CompleteResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode complete response %q: %v", raw, err)
	}
	return resp
}

func expectError(t *testing.T, status int, raw []byte, wantStatus int, wantType string) policy.ErrorResponse {
	t.Helper()
	if status != wantStatus {
		t.Fatalf("status = %d, want %d (body %s)", status, wantStatus, raw)
	}
	var env policy.ErrorResponse
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode error response %q: %v", raw, err)
	}
	if env.Error.Type != wantType {
		t.Fatalf("error type = %q, want %q (body %s)", env.Error.Type, wantType, raw)
	}
	if strings.TrimSpace(env.Error.Message) == "" {
		t.Fatalf("error message is empty (body %s)", raw)
	}
	return env
}

func readState(t *testing.T, path string) engine.State {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read state %s: %v", path, err)
	}
	if len(data) == 0 || data[len(data)-1] != '\n' {
		t.Fatalf("state file %s is missing trailing newline", path)
	}
	var st engine.State
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatalf("state file %s does not match engine.State: %v", path, err)
	}
	return st
}

func assertStateLockFree(t *testing.T, statePath string) {
	t.Helper()
	f, err := os.OpenFile(statePath+".lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatalf("open state lock: %v", err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("state lock is still held after request: %v", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatalf("unlock state lock: %v", err)
	}
}

func TestNewValidatesPaths(t *testing.T) {
	if _, err := daemon.New(daemon.Options{}); err == nil {
		t.Fatal("expected error for empty options")
	}
	if _, err := daemon.New(daemon.Options{StatePath: "state.json"}); err == nil {
		t.Fatal("expected error for empty socket path")
	}
	if _, err := daemon.New(daemon.Options{SocketPath: "rodentd.sock"}); err == nil {
		t.Fatal("expected error for empty state path")
	}
	if _, err := daemon.New(daemon.Options{SocketPath: "rodentd.sock", StatePath: "state.json"}); err != nil {
		t.Fatalf("valid options rejected: %v", err)
	}
}

func TestHealth(t *testing.T) {
	ts, _ := newTestHTTP(t, filepath.Join(t.TempDir(), "state.json"), nil)

	status, _, raw := request(t, ts, http.MethodGet, "/v1/health", "")
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", status, raw)
	}
	var got struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode health response %q: %v", raw, err)
	}
	if got.Status != "ok" || got.Version != daemon.Version {
		t.Fatalf("health = %+v, want status ok version %s", got, daemon.Version)
	}

	status, hdr, raw := request(t, ts, http.MethodPost, "/v1/health", "")
	if status != http.StatusMethodNotAllowed {
		t.Fatalf("POST /v1/health status = %d, want 405", status)
	}
	if allow := hdr.Get("Allow"); allow != http.MethodGet {
		t.Fatalf("Allow = %q, want GET", allow)
	}
	expectError(t, status, raw, http.StatusMethodNotAllowed, "method_not_allowed")
}

func TestAuthorizeAllowedAndComplete(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	fixed := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	ts, _ := newTestHTTP(t, statePath, fixedClock(fixed))

	if _, err := os.Stat(statePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state file exists before first state request: %v", err)
	}

	status, raw := postJSON(t, ts, "/v1/authorize", policy.AuthorizeRequest{
		Agent:   "scout",
		Target:  "web.search",
		Payload: "rust async runtimes",
	})
	if status != http.StatusOK {
		t.Fatalf("authorize status = %d, want 200 (body %s)", status, raw)
	}
	auth := decodeAuthorize(t, raw)
	if !auth.Allowed || auth.FlowID == "" || auth.Trace == nil {
		t.Fatalf("authorize response = %+v", auth)
	}
	if auth.Verdict != "authorized" || auth.Code != "AUTHORIZED" {
		t.Fatalf("verdict/code = %q/%q, want authorized/AUTHORIZED", auth.Verdict, auth.Code)
	}
	if auth.Trace.Verdict != "authorized" || auth.Trace.Code != "AUTHORIZED" || auth.Trace.FlowID != auth.FlowID {
		t.Fatalf("authorized trace = verdict %q code %q flow %q", auth.Trace.Verdict, auth.Trace.Code, auth.Trace.FlowID)
	}

	// State file shape matches engine.State and holds the pending flow.
	st := readState(t, statePath)
	if st.Version != engine.StateVersion || st.ManifestName != "built-in agentnet.net" || st.ManifestText == "" {
		t.Fatalf("state header = version %d manifest %q", st.Version, st.ManifestName)
	}
	if len(st.Runtime.Pending) != 1 || st.Runtime.Pending[0].FlowID != auth.FlowID {
		t.Fatalf("pending = %+v, want flow %s", st.Runtime.Pending, auth.FlowID)
	}
	if p := st.Runtime.Pending[0]; p.Trace == nil || p.Trace.FlowID != auth.FlowID {
		t.Fatalf("pending trace = %+v", p.Trace)
	}
	if p := st.Runtime.Pending[0]; !p.ExpiresAt.Equal(fixed.Add(engine.PendingTimeout)) {
		t.Fatalf("pending expiry = %v, want %v", p.ExpiresAt, fixed.Add(engine.PendingTimeout))
	}
	if len(st.Runtime.Flows) != 0 || len(st.Runtime.Events) != 0 {
		t.Fatalf("authorize committed delivery: flows=%d events=%d", len(st.Runtime.Flows), len(st.Runtime.Events))
	}
	info, err := os.Stat(statePath)
	if err != nil {
		t.Fatalf("stat state: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o644 {
		t.Fatalf("state mode = %o, want 644", perm)
	}
	assertStateLockFree(t, statePath)

	status, raw = postJSON(t, ts, "/v1/complete", policy.CompleteRequest{
		FlowID:    auth.FlowID,
		Response:  "preview: 5 synthetic results",
		BytesResp: 1234,
		Summary:   "searched the synthetic index",
	})
	if status != http.StatusOK {
		t.Fatalf("complete status = %d, want 200 (body %s)", status, raw)
	}
	comp := decodeComplete(t, raw)
	if comp.Trace == nil {
		t.Fatal("complete response has nil trace")
	}
	tr := comp.Trace
	if tr.FlowID != auth.FlowID || tr.Verdict != "delivered" || tr.Code != "DELIVERED" {
		t.Fatalf("delivered trace = flow %q verdict %q code %q", tr.FlowID, tr.Verdict, tr.Code)
	}
	if tr.Response != "preview: 5 synthetic results" || tr.BytesResp != 1234 {
		t.Fatalf("trace response/bytes = %q/%d", tr.Response, tr.BytesResp)
	}
	svcFound := false
	for _, step := range tr.Steps {
		if step.Layer == "svc" {
			svcFound = true
			if step.Detail != "searched the synthetic index" {
				t.Fatalf("svc detail = %q", step.Detail)
			}
		}
	}
	if !svcFound {
		t.Fatalf("delivered trace missing svc step: %+v", tr.Steps)
	}

	st = readState(t, statePath)
	if len(st.Runtime.Pending) != 0 {
		t.Fatalf("pending after complete = %+v", st.Runtime.Pending)
	}
	if len(st.Runtime.Flows) != 1 {
		t.Fatalf("flows after complete = %+v", st.Runtime.Flows)
	}
	flow := st.Runtime.Flows[0]
	if flow.ID != auth.FlowID || flow.State != "ESTABLISHED" || flow.BytesResp != 1234 {
		t.Fatalf("flow = %+v", flow)
	}
	deliveredEvent := false
	for _, ev := range st.Runtime.Events {
		if ev.FlowID == auth.FlowID && ev.Verdict == "delivered" && ev.Code == "DELIVERED" {
			deliveredEvent = true
		}
	}
	if !deliveredEvent {
		t.Fatalf("delivered event missing: %+v", st.Runtime.Events)
	}
	assertStateLockFree(t, statePath)

	status, raw = postJSON(t, ts, "/v1/complete", policy.CompleteRequest{
		FlowID:    auth.FlowID,
		Response:  "again",
		BytesResp: 5,
	})
	expectError(t, status, raw, http.StatusNotFound, "pending_not_found")
}

func TestAuthorizeBlocked(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	fixed := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	ts, _ := newTestHTTP(t, statePath, fixedClock(fixed))

	status, raw := postJSON(t, ts, "/v1/authorize", policy.AuthorizeRequest{
		Agent:   "scout",
		Target:  "shell.exec",
		Payload: "rm -rf /",
	})
	if status != http.StatusOK {
		t.Fatalf("blocked authorize status = %d, want 200 (body %s)", status, raw)
	}
	auth := decodeAuthorize(t, raw)
	if auth.Allowed {
		t.Fatalf("allowed = true, want false")
	}
	if auth.FlowID == "" || auth.Trace == nil {
		t.Fatalf("blocked response = %+v", auth)
	}
	if auth.Verdict != "blocked" || auth.Code != "EGRESS_DENY" {
		t.Fatalf("verdict/code = %q/%q, want blocked/EGRESS_DENY", auth.Verdict, auth.Code)
	}
	if auth.Trace.Verdict != "blocked" || auth.Trace.Code != "EGRESS_DENY" || auth.Trace.Summary == "" {
		t.Fatalf("blocked trace = %+v", auth.Trace)
	}

	st := readState(t, statePath)
	if len(st.Runtime.Pending) != 0 || len(st.Runtime.Flows) != 0 {
		t.Fatalf("blocked state pending=%d flows=%d", len(st.Runtime.Pending), len(st.Runtime.Flows))
	}
	if len(st.Runtime.Events) != 1 || st.Runtime.Events[0].FlowID != auth.FlowID || st.Runtime.Events[0].Verdict != "blocked" {
		t.Fatalf("blocked events = %+v", st.Runtime.Events)
	}
	assertStateLockFree(t, statePath)

	status, raw = postJSON(t, ts, "/v1/complete", policy.CompleteRequest{
		FlowID:   auth.FlowID,
		Response: "should not complete",
	})
	expectError(t, status, raw, http.StatusNotFound, "pending_not_found")

	st = readState(t, statePath)
	if len(st.Runtime.Pending) != 0 || len(st.Runtime.Flows) != 0 || len(st.Runtime.Events) != 1 {
		t.Fatalf("complete mutated blocked state: pending=%d flows=%d events=%d",
			len(st.Runtime.Pending), len(st.Runtime.Flows), len(st.Runtime.Events))
	}
}

func TestSharedStateAcrossServerInstances(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	fixed := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	now := fixedClock(fixed)
	a, _ := newTestHTTP(t, statePath, now)
	b, _ := newTestHTTP(t, statePath, now)

	status, raw := postJSON(t, a, "/v1/authorize", policy.AuthorizeRequest{
		Agent:   "scout",
		Target:  "web.search",
		Payload: "cross-instance",
	})
	if status != http.StatusOK {
		t.Fatalf("authorize via A status = %d (body %s)", status, raw)
	}
	auth := decodeAuthorize(t, raw)
	if !auth.Allowed {
		t.Fatalf("authorize via A blocked: %+v", auth.Trace)
	}

	// Server B has never seen this flow in memory; it must reload the state
	// file written by A and find the pending authorization.
	status, raw = postJSON(t, b, "/v1/complete", policy.CompleteRequest{
		FlowID:    auth.FlowID,
		Response:  "completed elsewhere",
		BytesResp: 42,
	})
	if status != http.StatusOK {
		t.Fatalf("complete via B status = %d (body %s)", status, raw)
	}
	comp := decodeComplete(t, raw)
	if comp.Trace == nil || comp.Trace.FlowID != auth.FlowID || comp.Trace.Verdict != "delivered" {
		t.Fatalf("complete via B trace = %+v", comp.Trace)
	}

	st := readState(t, statePath)
	if len(st.Runtime.Pending) != 0 || len(st.Runtime.Flows) != 1 || st.Runtime.Flows[0].ID != auth.FlowID {
		t.Fatalf("shared state after B complete: pending=%d flows=%+v", len(st.Runtime.Pending), st.Runtime.Flows)
	}
}

func TestStateReloadAfterExternalEdit(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	fixed := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	ts, _ := newTestHTTP(t, statePath, fixedClock(fixed))

	// Authorize a flow that uses research-eg-06 (scout -> reviewer).
	status, raw := postJSON(t, ts, "/v1/authorize", policy.AuthorizeRequest{
		Agent:   "scout",
		Target:  "reviewer.northstar.rodent",
		Payload: "CVE check",
	})
	if status != http.StatusOK {
		t.Fatalf("authorize status = %d (body %s)", status, raw)
	}
	auth := decodeAuthorize(t, raw)
	if !auth.Allowed {
		t.Fatalf("authorize blocked: %+v", auth.Trace)
	}

	// Simulate the operator CLI disabling the rule between requests by editing
	// the shared state file directly.
	st := readState(t, statePath)
	lan := st.Topology.Lan("research")
	if lan == nil {
		t.Fatal("research lan missing from state topology")
	}
	foundRule := false
	for i := range lan.Egress {
		if lan.Egress[i].ID == "research-eg-06" {
			lan.Egress[i].Enabled = false
			foundRule = true
		}
	}
	if !foundRule {
		t.Fatal("rule research-eg-06 missing from state topology")
	}
	data, err := json.MarshalIndent(&st, "", "  ")
	if err != nil {
		t.Fatalf("marshal edited state: %v", err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(statePath, data, 0o644); err != nil {
		t.Fatalf("write edited state: %v", err)
	}

	// The pending flow approved before the edit can still be completed.
	status, raw = postJSON(t, ts, "/v1/complete", policy.CompleteRequest{
		FlowID:    auth.FlowID,
		Response:  "reviewed",
		BytesResp: 8,
	})
	if status != http.StatusOK {
		t.Fatalf("complete pending after edit status = %d (body %s)", status, raw)
	}
	comp := decodeComplete(t, raw)
	if comp.Trace == nil || comp.Trace.Verdict != "delivered" || comp.Trace.LinkID != "atlas-northstar" {
		t.Fatalf("completed trace = %+v", comp.Trace)
	}

	// A new authorization must observe the edited rule, proving the daemon has
	// no stale in-memory topology.
	status, raw = postJSON(t, ts, "/v1/authorize", policy.AuthorizeRequest{
		Agent:   "scout",
		Target:  "reviewer.northstar.rodent",
		Payload: "second check",
	})
	if status != http.StatusOK {
		t.Fatalf("second authorize status = %d (body %s)", status, raw)
	}
	second := decodeAuthorize(t, raw)
	if second.Allowed || second.Verdict != "blocked" || second.Code != "EGRESS_DENY" {
		t.Fatalf("second authorize = allowed %v verdict/code %q/%q, want blocked/EGRESS_DENY",
			second.Allowed, second.Verdict, second.Code)
	}
}

func TestRequestErrors(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	fixed := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	ts, _ := newTestHTTP(t, statePath, fixedClock(fixed))

	cases := []struct {
		name string
		body string
	}{
		{"malformed JSON", `{"agent":`},
		{"empty body", ``},
		{"unknown field", `{"agent":"scout","target":"web.search","bogus":true}`},
		{"trailing JSON", `{"agent":"scout","target":"web.search"} {"extra":1}`},
		{"wrong field type", `{"agent":"scout","target":"web.search","port":"443"}`},
		{"not an object", `["scout"]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, _, raw := request(t, ts, http.MethodPost, "/v1/authorize", tc.body)
			expectError(t, status, raw, http.StatusBadRequest, "invalid_request")
		})
	}

	// Malformed complete request bodies use the same envelope.
	status, _, raw := request(t, ts, http.MethodPost, "/v1/complete", `{"flow_id":`)
	expectError(t, status, raw, http.StatusBadRequest, "invalid_request")

	status, _, raw = request(t, ts, http.MethodPost, "/v1/complete",
		`{"flow_id":"fl-000001","bogus":1}`)
	expectError(t, status, raw, http.StatusBadRequest, "invalid_request")

	// Engine validation errors.
	validation := []struct {
		name string
		req  policy.AuthorizeRequest
	}{
		{"unknown agent", policy.AuthorizeRequest{Agent: "nobody", Target: "web.search"}},
		{"empty target", policy.AuthorizeRequest{Agent: "scout", Target: "   "}},
		{"bad target selector", policy.AuthorizeRequest{Agent: "scout", Target: "192.0.2.99"}},
		{"invalid port", policy.AuthorizeRequest{Agent: "scout", Target: "web.search", Port: 70000}},
		{"invalid protocol", policy.AuthorizeRequest{Agent: "scout", Target: "web.search", Protocol: "icmp"}},
		{"invalid ttl", policy.AuthorizeRequest{Agent: "scout", Target: "web.search", TTL: 300}},
		{"oversized payload", policy.AuthorizeRequest{Agent: "scout", Target: "web.search", Payload: strings.Repeat("a", 1025)}},
	}
	for _, tc := range validation {
		t.Run(tc.name, func(t *testing.T) {
			status, raw := postJSON(t, ts, "/v1/authorize", tc.req)
			expectError(t, status, raw, http.StatusBadRequest, "invalid_request")
		})
	}

	// Failed operations must not commit pending flows, flows, or events.
	st := readState(t, statePath)
	if len(st.Runtime.Pending) != 0 || len(st.Runtime.Flows) != 0 || len(st.Runtime.Events) != 0 {
		t.Fatalf("failed requests mutated runtime: pending=%d flows=%d events=%d",
			len(st.Runtime.Pending), len(st.Runtime.Flows), len(st.Runtime.Events))
	}

	// Complete with missing, empty, or unknown flow id is a pending lookup miss.
	status, raw = postJSON(t, ts, "/v1/complete", policy.CompleteRequest{Response: "no flow id"})
	expectError(t, status, raw, http.StatusNotFound, "pending_not_found")
	status, raw = postJSON(t, ts, "/v1/complete", policy.CompleteRequest{FlowID: "  ", Response: "blank flow id"})
	expectError(t, status, raw, http.StatusNotFound, "pending_not_found")
	status, raw = postJSON(t, ts, "/v1/complete", policy.CompleteRequest{FlowID: "fl-999999", Response: "unknown"})
	expectError(t, status, raw, http.StatusNotFound, "pending_not_found")

	// Unknown path.
	status, _, raw = request(t, ts, http.MethodGet, "/v1/nope", "")
	expectError(t, status, raw, http.StatusNotFound, "not_found")

	// Wrong methods on known paths.
	for _, tc := range []struct {
		method string
		path   string
		allow  string
	}{
		{http.MethodGet, "/v1/authorize", http.MethodPost},
		{http.MethodGet, "/v1/complete", http.MethodPost},
		{http.MethodDelete, "/v1/complete", http.MethodPost},
	} {
		status, hdr, raw := request(t, ts, tc.method, tc.path, "")
		if allow := hdr.Get("Allow"); allow != tc.allow {
			t.Fatalf("%s %s Allow = %q, want %q", tc.method, tc.path, allow, tc.allow)
		}
		expectError(t, status, raw, http.StatusMethodNotAllowed, "method_not_allowed")
	}

	// Body larger than 8 MiB is rejected as invalid_request.
	huge := `{"agent":"scout","target":"web.search","payload":"` + strings.Repeat("a", 8<<20) + `"}`
	status, _, raw = request(t, ts, http.MethodPost, "/v1/authorize", huge)
	expectError(t, status, raw, http.StatusBadRequest, "invalid_request")
}

func TestCorruptStateReturnsStateError(t *testing.T) {
	dir := t.TempDir()
	fixed := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

	t.Run("invalid JSON", func(t *testing.T) {
		statePath := filepath.Join(dir, "invalid.json")
		if err := os.WriteFile(statePath, []byte("{not json"), 0o644); err != nil {
			t.Fatal(err)
		}
		ts, _ := newTestHTTP(t, statePath, fixedClock(fixed))
		status, raw := postJSON(t, ts, "/v1/authorize", policy.AuthorizeRequest{Agent: "scout", Target: "web.search"})
		expectError(t, status, raw, http.StatusInternalServerError, "state_error")
	})

	t.Run("unsupported version", func(t *testing.T) {
		statePath := filepath.Join(dir, "version.json")
		if err := os.WriteFile(statePath, []byte(`{"version":99}`), 0o644); err != nil {
			t.Fatal(err)
		}
		ts, _ := newTestHTTP(t, statePath, fixedClock(fixed))
		status, raw := postJSON(t, ts, "/v1/authorize", policy.AuthorizeRequest{Agent: "scout", Target: "web.search"})
		expectError(t, status, raw, http.StatusInternalServerError, "state_error")
		status, raw = postJSON(t, ts, "/v1/complete", policy.CompleteRequest{FlowID: "fl-000001", Response: "x"})
		expectError(t, status, raw, http.StatusInternalServerError, "state_error")
	})

	t.Run("state path is directory", func(t *testing.T) {
		statePath := filepath.Join(dir, "statedir")
		if err := os.MkdirAll(statePath, 0o755); err != nil {
			t.Fatal(err)
		}
		ts, _ := newTestHTTP(t, statePath, fixedClock(fixed))
		status, raw := postJSON(t, ts, "/v1/authorize", policy.AuthorizeRequest{Agent: "scout", Target: "web.search"})
		expectError(t, status, raw, http.StatusInternalServerError, "state_error")
	})

	t.Run("lock parent is a file", func(t *testing.T) {
		blocker := filepath.Join(dir, "blocker")
		if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		statePath := filepath.Join(blocker, "state.json")
		ts, _ := newTestHTTP(t, statePath, fixedClock(fixed))
		status, raw := postJSON(t, ts, "/v1/authorize", policy.AuthorizeRequest{Agent: "scout", Target: "web.search"})
		expectError(t, status, raw, http.StatusInternalServerError, "state_error")
	})
}

func TestAuthorizeCompleteAcrossWAN(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	fixed := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	ts, _ := newTestHTTP(t, statePath, fixedClock(fixed))

	status, raw := postJSON(t, ts, "/v1/authorize", policy.AuthorizeRequest{
		Agent:   "scout",
		Target:  "reviewer.northstar.rodent",
		Payload: "hi",
	})
	if status != http.StatusOK {
		t.Fatalf("authorize status = %d (body %s)", status, raw)
	}
	auth := decodeAuthorize(t, raw)
	if !auth.Allowed || auth.Trace == nil {
		t.Fatalf("WAN authorization = %+v", auth)
	}
	if auth.Trace.Verdict != "authorized" || auth.Trace.LinkID != "atlas-northstar" {
		t.Fatalf("authorized trace verdict=%q link=%q", auth.Trace.Verdict, auth.Trace.LinkID)
	}
	if !strings.Contains(auth.Trace.Path, "atlas-northstar") {
		t.Fatalf("authorized trace path = %q, want atlas-northstar", auth.Trace.Path)
	}

	st := readState(t, statePath)
	if len(st.Runtime.Pending) != 1 || st.Runtime.Pending[0].FlowID != auth.FlowID {
		t.Fatalf("pending = %+v", st.Runtime.Pending)
	}
	if len(st.Runtime.Flows) != 0 {
		t.Fatalf("flows committed at authorize: %+v", st.Runtime.Flows)
	}

	status, raw = postJSON(t, ts, "/v1/complete", policy.CompleteRequest{
		FlowID:    auth.FlowID,
		Response:  "review complete",
		BytesResp: 2048,
		Summary:   "reviewed the change",
	})
	if status != http.StatusOK {
		t.Fatalf("complete status = %d (body %s)", status, raw)
	}
	comp := decodeComplete(t, raw)
	if comp.Trace == nil || comp.Trace.FlowID != auth.FlowID {
		t.Fatalf("complete trace = %+v", comp.Trace)
	}
	if comp.Trace.Verdict != "delivered" || comp.Trace.Code != "DELIVERED" || comp.Trace.LinkID != "atlas-northstar" {
		t.Fatalf("delivered trace verdict=%q code=%q link=%q",
			comp.Trace.Verdict, comp.Trace.Code, comp.Trace.LinkID)
	}
	if comp.Trace.BytesResp != 2048 {
		t.Fatalf("trace bytes_resp = %d, want 2048", comp.Trace.BytesResp)
	}

	st = readState(t, statePath)
	if len(st.Runtime.Flows) != 1 || st.Runtime.Flows[0].LinkID != "atlas-northstar" {
		t.Fatalf("flows = %+v", st.Runtime.Flows)
	}
	if flow := st.Runtime.Flows[0]; flow.BytesResp != 2048 {
		t.Fatalf("flow bytes_resp = %d, want 2048", flow.BytesResp)
	}
	stats := st.Runtime.LinkStats["atlas-northstar"]
	if stats.Flows != 1 || stats.Packets != 8 || stats.Bytes <= 2048 {
		t.Fatalf("wan link stats = %+v", stats)
	}
}

func TestCompleteExpiredPending(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	var mu sync.Mutex
	current := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	now := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return current
	}
	ts, _ := newTestHTTP(t, statePath, now)

	status, raw := postJSON(t, ts, "/v1/authorize", policy.AuthorizeRequest{
		Agent:   "scout",
		Target:  "web.search",
		Payload: "expires",
	})
	if status != http.StatusOK {
		t.Fatalf("authorize status = %d (body %s)", status, raw)
	}
	auth := decodeAuthorize(t, raw)
	if !auth.Allowed {
		t.Fatalf("authorize blocked: %+v", auth.Trace)
	}

	mu.Lock()
	current = current.Add(engine.PendingTimeout + time.Second)
	mu.Unlock()

	status, raw = postJSON(t, ts, "/v1/complete", policy.CompleteRequest{
		FlowID:    auth.FlowID,
		Response:  "too late",
		BytesResp: 8,
	})
	expectError(t, status, raw, http.StatusNotFound, "pending_not_found")
}

func TestServeUnixSocket(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "rodentd.sock")
	statePath := filepath.Join(dir, "state.json")
	fixed := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

	var logMu sync.Mutex
	var logs []string
	srv, err := daemon.New(daemon.Options{
		SocketPath: sock,
		StatePath:  statePath,
		Now:        fixedClock(fixed),
		Logf: func(format string, args ...any) {
			logMu.Lock()
			defer logMu.Unlock()
			logs = append(logs, fmt.Sprintf(format, args...))
		},
	})
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	if _, err := os.Stat(sock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket exists before Serve: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ctx) }()
	waitForUnixSocket(t, sock)

	info, err := os.Stat(sock)
	if err != nil {
		t.Fatalf("stat socket: %v", err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		t.Fatalf("socket path mode = %v, want socket", info.Mode())
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("socket mode = %o, want 600", perm)
	}
	logMu.Lock()
	logText := strings.Join(logs, "\n")
	logMu.Unlock()
	wantLog := fmt.Sprintf("rodentd listening on unix://%s (state %s)", sock, statePath)
	if !strings.Contains(logText, wantLog) {
		t.Fatalf("logs = %q, want line containing %q", logText, wantLog)
	}

	// A second daemon on the active socket must fail without disturbing it.
	second, err := daemon.New(daemon.Options{SocketPath: sock, StatePath: statePath})
	if err != nil {
		t.Fatalf("second daemon.New: %v", err)
	}
	secondCtx, secondCancel := context.WithTimeout(context.Background(), 2*time.Second)
	err = second.Serve(secondCtx)
	secondCancel()
	if err == nil || !strings.Contains(err.Error(), "already listening") {
		t.Fatalf("second Serve error = %v, want already listening", err)
	}
	if _, err := os.Stat(sock); err != nil {
		t.Fatalf("active socket disappeared after second Serve: %v", err)
	}

	client := policy.NewSocketClient(sock)
	defer client.Close()
	callCtx, callCancel := context.WithTimeout(ctx, 5*time.Second)
	defer callCancel()

	auth, err := client.Authorize(callCtx, policy.AuthorizeRequest{
		Agent:   "scout",
		Target:  "web.search",
		Payload: "over unix socket",
	})
	if err != nil {
		t.Fatalf("socket authorize: %v", err)
	}
	if !auth.Allowed || auth.FlowID == "" || auth.Trace == nil || auth.Trace.Verdict != "authorized" {
		t.Fatalf("socket authorize response = %+v", auth)
	}
	comp, err := client.Complete(callCtx, policy.CompleteRequest{
		FlowID:    auth.FlowID,
		Response:  "socket reply",
		BytesResp: len("socket reply"),
		Synthetic: true,
	})
	if err != nil {
		t.Fatalf("socket complete: %v", err)
	}
	if comp.Trace == nil || comp.Trace.Verdict != "delivered" || comp.Trace.FlowID != auth.FlowID {
		t.Fatalf("socket complete response = %+v", comp.Trace)
	}

	st := readState(t, statePath)
	if len(st.Runtime.Pending) != 0 || len(st.Runtime.Flows) != 1 || st.Runtime.Flows[0].ID != auth.FlowID {
		t.Fatalf("state after socket flow: pending=%d flows=%+v", len(st.Runtime.Pending), st.Runtime.Flows)
	}

	cancel()
	select {
	case err := <-serveErr:
		if err != nil {
			t.Fatalf("Serve returned %v after cancellation, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not stop after context cancellation")
	}
	if _, err := os.Stat(sock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket still exists after Serve returned: %v", err)
	}
}

func TestServeReplacesStaleSocket(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "rodentd.sock")
	statePath := filepath.Join(dir, "state.json")
	// Simulate a crashed daemon: a Unix socket path that exists but nobody listens.
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen stale socket: %v", err)
	}
	if ul, ok := ln.(*net.UnixListener); ok {
		ul.SetUnlinkOnClose(false)
	}
	if err := ln.Close(); err != nil {
		t.Fatalf("close stale listener: %v", err)
	}
	if fi, err := os.Lstat(sock); err != nil || fi.Mode()&os.ModeSocket == 0 {
		t.Fatalf("stale socket file was not created: mode=%v err=%v", fi.Mode(), err)
	}

	srv, err := daemon.New(daemon.Options{SocketPath: sock, StatePath: statePath})
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ctx) }()
	waitForUnixSocket(t, sock)

	info, err := os.Stat(sock)
	if err != nil {
		t.Fatalf("stat socket: %v", err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		t.Fatalf("stale path was not replaced by a socket: %v", info.Mode())
	}

	cancel()
	select {
	case err := <-serveErr:
		if err != nil {
			t.Fatalf("Serve returned %v after cancellation, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not stop after context cancellation")
	}
	if _, err := os.Stat(sock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket still exists after Serve returned: %v", err)
	}
}

func TestServeRefusesToReplaceNonSocket(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "state.json")
	if err := os.WriteFile(sock, []byte("precious state"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv, err := daemon.New(daemon.Options{SocketPath: sock, StatePath: filepath.Join(dir, "other-state.json")})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err = srv.Serve(ctx)
	if err == nil || !strings.Contains(err.Error(), "not a Unix socket") {
		t.Fatalf("Serve error = %v, want refusal for non-socket path", err)
	}
	data, rerr := os.ReadFile(sock)
	if rerr != nil || string(data) != "precious state" {
		t.Fatalf("Serve modified non-socket file: data=%q err=%v", data, rerr)
	}
}

func waitForUnixSocket(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		conn, err := net.DialTimeout("unix", path, 100*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("unix socket %s did not become dialable: %v", path, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
