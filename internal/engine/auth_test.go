package engine_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/crqch/rodent/internal/engine"
)

func TestAuthorizeAllowedThenComplete(t *testing.T) {
	e, clock := newTestEngine(t)
	auth, err := e.Authorize("scout", "web.search", engine.TraceOptions{Payload: "rust async runtimes"})
	if err != nil {
		t.Fatalf("authorize: %v", err)
	}
	if !auth.Allowed || auth.FlowID == "" || auth.Trace == nil {
		t.Fatalf("authorization = %+v", auth)
	}
	if auth.Trace.Verdict != "authorized" || auth.Trace.Code != "AUTHORIZED" {
		t.Fatalf("authorized trace verdict = %s/%s", auth.Trace.Verdict, auth.Trace.Code)
	}
	if got := strings.Join(layers(auth.Trace), ","); got != "dns,fw,arp,l2" {
		t.Fatalf("authorized layers = %s", got)
	}
	if len(e.State.Runtime.Pending) != 1 || e.State.Runtime.Pending[0].FlowID != auth.FlowID {
		t.Fatalf("pending = %+v", e.State.Runtime.Pending)
	}
	if !e.State.Runtime.Pending[0].ExpiresAt.Equal(clock.Add(engine.PendingTimeout)) {
		t.Fatalf("pending expiry = %v, want %v", e.State.Runtime.Pending[0].ExpiresAt, clock.Add(engine.PendingTimeout))
	}
	if len(e.State.Runtime.Flows) != 0 || len(e.State.Runtime.Events) != 0 {
		t.Fatalf("authorize committed delivery: flows=%+v events=%+v", e.State.Runtime.Flows, e.State.Runtime.Events)
	}
	_, _, _, rule := e.State.Topology.FindRule("research-eg-01")
	if rule == nil || rule.Hits != 1 {
		t.Fatalf("rule hits after authorize = %+v", rule)
	}
	if f := e.FDBEntry("atlas", 10, "02:42:0a:0a:0a:15"); f == nil {
		t.Fatalf("source FDB not learned on authorize")
	}
	foundARP := false
	for _, a := range e.State.Runtime.ARP {
		if a.Device == "scout" && a.IP == "10.10.10.101" {
			foundARP = true
		}
	}
	if !foundARP {
		t.Fatalf("ARP not learned on authorize: %+v", e.State.Runtime.ARP)
	}

	tr, err := e.Complete(auth, engine.Completion{Response: "synthetic reply", BytesResp: len("synthetic reply"), Synthetic: true})
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if tr.Verdict != "delivered" || tr.Code != "DELIVERED" {
		t.Fatalf("delivered trace = %s/%s", tr.Verdict, tr.Code)
	}
	if got := strings.Join(layers(tr), ","); got != "dns,fw,arp,l2,tcp,svc,ct" {
		t.Fatalf("delivered layers = %s", got)
	}
	if len(e.State.Runtime.Flows) != 1 || len(e.State.Runtime.Events) != 1 || len(e.State.Runtime.Pending) != 0 {
		t.Fatalf("after complete: flows=%d events=%d pending=%d",
			len(e.State.Runtime.Flows), len(e.State.Runtime.Events), len(e.State.Runtime.Pending))
	}
	if _, err := e.Complete(auth, engine.Completion{Response: "again", BytesResp: 5}); !errors.Is(err, engine.ErrPendingNotFound) {
		t.Fatalf("second complete error = %v, want ErrPendingNotFound", err)
	}
}

func TestAuthorizeCompleteAcrossStateReload(t *testing.T) {
	e, clock := newTestEngine(t)
	auth, err := e.Authorize("scout", "reviewer.northstar.rodent", engine.TraceOptions{Payload: "CVE check"})
	if err != nil {
		t.Fatalf("authorize: %v", err)
	}
	if !auth.Allowed {
		t.Fatalf("blocked: %+v", auth.Trace)
	}
	blob, err := json.Marshal(e.State)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var reloaded engine.State
	if err := json.Unmarshal(blob, &reloaded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	e2 := engine.New(&reloaded)
	e2.Now = func() time.Time { return *clock }
	if len(e2.State.Runtime.Pending) != 1 {
		t.Fatalf("reloaded pending = %+v", e2.State.Runtime.Pending)
	}
	tr, err := e2.Complete(auth, engine.Completion{Response: "done", BytesResp: len("done"), Synthetic: true})
	if err != nil {
		t.Fatalf("complete after reload: %v", err)
	}
	if tr.Verdict != "delivered" || tr.LinkID != "atlas-northstar" {
		t.Fatalf("reloaded trace = %s link=%q", tr.Summary, tr.LinkID)
	}
	if len(e2.State.Runtime.Flows) != 1 {
		t.Fatalf("flows = %+v", e2.State.Runtime.Flows)
	}
	flow := e2.State.Runtime.Flows[0]
	if flow.EgressRule != "research-eg-06" || flow.IngressRule != "build-in-01" ||
		flow.LinkID != "atlas-northstar" || flow.BytesResp != 4 || flow.BytesReq != len("CVE check") {
		t.Fatalf("flow = %+v", flow)
	}
	if st := e2.State.Runtime.LinkStats["atlas-northstar"]; st.Flows != 1 || st.Packets != 8 || st.Bytes <= 4 {
		t.Fatalf("wan stats = %+v", st)
	}
	if len(e2.State.Runtime.Events) != 1 || e2.State.Runtime.Events[0].Verdict != "delivered" {
		t.Fatalf("events = %+v", e2.State.Runtime.Events)
	}
}

func TestAuthorizeBlocked(t *testing.T) {
	e, _ := newTestEngine(t)
	auth, err := e.Authorize("scout", "shell.exec", engine.TraceOptions{Payload: "rm -rf /"})
	if err != nil {
		t.Fatalf("authorize: %v", err)
	}
	if auth.Allowed || auth.Trace == nil || auth.Trace.Verdict != "blocked" || auth.Trace.Code != "EGRESS_DENY" {
		t.Fatalf("blocked authorization = %+v", auth)
	}
	if len(e.State.Runtime.Pending) != 0 || len(e.State.Runtime.Flows) != 0 || len(e.State.Runtime.Events) != 1 {
		t.Fatalf("blocked state: pending=%d flows=%d events=%d",
			len(e.State.Runtime.Pending), len(e.State.Runtime.Flows), len(e.State.Runtime.Events))
	}
	if _, err := e.Complete(auth, engine.Completion{Response: "should fail"}); err == nil {
		t.Fatal("expected error completing blocked authorization")
	}
	if len(e.State.Runtime.Flows) != 0 || len(e.State.Runtime.Events) != 1 {
		t.Fatalf("complete mutated blocked state: flows=%d events=%d",
			len(e.State.Runtime.Flows), len(e.State.Runtime.Events))
	}
}

func TestPruneExpiredPending(t *testing.T) {
	e, clock := newTestEngine(t)
	auth, err := e.Authorize("scout", "web.search", engine.TraceOptions{})
	if err != nil {
		t.Fatalf("authorize: %v", err)
	}
	*clock = clock.Add(engine.PendingTimeout)
	e.Prune()
	if len(e.State.Runtime.Pending) != 0 {
		t.Fatalf("expired pending not pruned: %+v", e.State.Runtime.Pending)
	}
	if _, err := e.Complete(auth, engine.Completion{Response: "late"}); !errors.Is(err, engine.ErrPendingNotFound) {
		t.Fatalf("complete error = %v, want ErrPendingNotFound", err)
	}
}

func TestMaxPayloadOverride(t *testing.T) {
	e, _ := newTestEngine(t)
	tooBig := strings.Repeat("x", 1025)
	if _, err := e.Authorize("scout", "web.search", engine.TraceOptions{Payload: tooBig}); err == nil {
		t.Fatal("expected default payload limit error")
	}
	payload := strings.Repeat("y", 1500)
	auth, err := e.Authorize("scout", "web.search", engine.TraceOptions{Payload: payload, MaxPayload: 2048})
	if err != nil {
		t.Fatalf("authorize with max payload override: %v", err)
	}
	if !auth.Allowed {
		t.Fatalf("authorization blocked: %+v", auth.Trace)
	}
	tr, err := e.Complete(auth, engine.Completion{Response: "ok", BytesResp: -1, Synthetic: true})
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if tr.BytesReq != 1500 || tr.BytesResp != len("ok") {
		t.Fatalf("bytes req=%d resp=%d", tr.BytesReq, tr.BytesResp)
	}
	full := strings.Repeat("z", 3000)
	if _, err := e.Authorize("scout", "web.search", engine.TraceOptions{Payload: full, MaxPayload: 2048}); err == nil {
		t.Fatal("expected max payload override error")
	}
}

func TestRealCompletionCustomResponseAndWanCharging(t *testing.T) {
	e, _ := newTestEngine(t)
	auth, err := e.Authorize("scout", "reviewer.northstar.rodent", engine.TraceOptions{Payload: "please review"})
	if err != nil {
		t.Fatalf("authorize: %v", err)
	}
	if !auth.Allowed {
		t.Fatalf("blocked: %+v", auth.Trace)
	}
	if st := e.State.Runtime.LinkStats["atlas-northstar"]; st.Flows != 0 || st.Packets != 0 || st.Bytes != 0 {
		t.Fatalf("WAN charged at authorize: %+v", st)
	}
	comp := engine.Completion{
		Response:  "preview: looks good",
		BytesResp: 4096,
		Summary:   "reviewed 3 files",
		Synthetic: false,
	}
	tr, err := e.Complete(auth, comp)
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if tr.BytesResp != 4096 || tr.Response != comp.Response {
		t.Fatalf("trace resp bytes=%d response=%q", tr.BytesResp, tr.Response)
	}
	if len(e.State.Runtime.Flows) != 1 || e.State.Runtime.Flows[0].BytesResp != 4096 {
		t.Fatalf("flows = %+v", e.State.Runtime.Flows)
	}
	svc := findStep(tr, "svc", nil)
	if svc == nil {
		t.Fatal("missing svc step")
	}
	if strings.Contains(svc.Title, "(synthetic)") || !strings.Contains(svc.Title, "reviewer inbox accepted the message") {
		t.Fatalf("svc title = %q", svc.Title)
	}
	if svc.Detail != "reviewed 3 files" {
		t.Fatalf("svc detail = %q", svc.Detail)
	}
	st := e.State.Runtime.LinkStats["atlas-northstar"]
	if st.Flows != 1 || st.Packets != 8 || st.Bytes <= 4096 {
		t.Fatalf("WAN stats after complete = %+v", st)
	}
}
