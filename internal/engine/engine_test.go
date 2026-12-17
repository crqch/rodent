package engine_test

import (
	"strings"
	"testing"
	"time"

	"github.com/crqch/rodent/internal/engine"
	"github.com/crqch/rodent/internal/manifest"
	"github.com/crqch/rodent/lab"
)

func newTestEngine(t *testing.T) (*engine.Engine, *time.Time) {
	t.Helper()
	topo, err := manifest.Parse(lab.DefaultManifest)
	if err != nil {
		t.Fatalf("parse lab: %v", err)
	}
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	st := engine.NewState(*topo, "agentnet.net", lab.DefaultManifest, now)
	e := engine.New(st)
	e.Now = func() time.Time { return now }
	return e, &now
}

func layers(tr *engine.Trace) []string {
	out := make([]string, 0, len(tr.Steps))
	for _, s := range tr.Steps {
		out = append(out, s.Layer)
	}
	return out
}

func findStep(tr *engine.Trace, layer string, fn func(engine.Step) bool) *engine.Step {
	for i := range tr.Steps {
		if tr.Steps[i].Layer == layer && (fn == nil || fn(tr.Steps[i])) {
			return &tr.Steps[i]
		}
	}
	return nil
}

func mustTrace(t *testing.T, e *engine.Engine, src, dst string, opts engine.TraceOptions) *engine.Trace {
	t.Helper()
	tr, err := e.Trace(src, dst, opts)
	if err != nil {
		t.Fatalf("trace %s -> %s: %v", src, dst, err)
	}
	return tr
}

func TestLocalAllowedFlow(t *testing.T) {
	e, _ := newTestEngine(t)
	tr := mustTrace(t, e, "scout", "web.search", engine.TraceOptions{Payload: "rust async runtimes"})
	if tr.Verdict != "delivered" || tr.Code != "DELIVERED" {
		t.Fatalf("verdict = %s/%s: %s", tr.Verdict, tr.Code, tr.Summary)
	}
	wantLayers := "dns,fw,arp,l2,tcp,svc,ct"
	if got := strings.Join(layers(tr), ","); got != wantLayers {
		t.Fatalf("layers = %s, want %s", got, wantLayers)
	}
	if tr.TTLStart != 64 || tr.TTLEnd != 64 {
		t.Fatalf("ttl = %d/%d, want 64/64 (intra-VLAN does not route)", tr.TTLStart, tr.TTLEnd)
	}
	if tr.EgressRuleID != "research-eg-01" || tr.IngressRuleID != "" {
		t.Fatalf("rules = egress:%q ingress:%q", tr.EgressRuleID, tr.IngressRuleID)
	}
	if tr.Packets != 8 || tr.BytesReq != len("rust async runtimes") || tr.DstPort != 443 || tr.Protocol != "tcp" {
		t.Fatalf("unexpected counters: %+v", tr)
	}
	if !strings.Contains(tr.Response, "5 synthetic results") || !strings.Contains(tr.Response, "rust async runtimes") {
		t.Fatalf("response = %q", tr.Response)
	}
	if tr.DNS == nil || tr.DNS.FQDN != "web.search.atlas.rodent" || tr.DNS.IP != "10.10.10.101" || tr.DNS.Cached {
		t.Fatalf("dns = %+v", tr.DNS)
	}
	if tr.Path != "research vlan 10 (L2)" {
		t.Fatalf("path = %q", tr.Path)
	}
	if len(e.State.Runtime.Flows) != 1 || e.State.Runtime.Flows[0].State != "ESTABLISHED" {
		t.Fatalf("flows = %+v", e.State.Runtime.Flows)
	}
	if e.State.Runtime.Flows[0].LinkID != "" || e.State.Runtime.Flows[0].IngressRule != "" {
		t.Fatalf("unexpected local flow fields: %+v", e.State.Runtime.Flows[0])
	}
	if len(e.State.Runtime.Events) != 1 || e.State.Runtime.Events[0].Verdict != "delivered" || e.State.Runtime.Events[0].Target != "web.search.atlas.rodent" {
		t.Fatalf("events = %+v", e.State.Runtime.Events)
	}
	// FDB learned both endpoints on the access VLAN.
	for _, mac := range []string{"02:42:0a:0a:0a:15", "02:42:0a:0a:0a:65"} {
		f := e.FDBEntry("atlas", 10, mac)
		if f == nil || f.Port == "trunk" {
			t.Fatalf("fdb missing %s: %+v", mac, f)
		}
	}
	_, _, _, rule := e.State.Topology.FindRule("research-eg-01")
	if rule == nil || rule.Hits != 1 {
		t.Fatalf("rule hits = %+v", rule)
	}

	// A second flow should hit DNS cache, ARP cache, and the FDB.
	tr2 := mustTrace(t, e, "scout", "web.search", engine.TraceOptions{Payload: "second query"})
	if tr2.Verdict != "delivered" || !tr2.DNS.Cached {
		t.Fatalf("second trace: %+v", tr2)
	}
	if got := strings.Join(layers(tr2), ","); got != "dns,fw,l2,tcp,svc,ct" {
		t.Fatalf("second trace layers = %s", got)
	}
	l2 := findStep(tr2, "l2", nil)
	if l2 == nil || !strings.Contains(l2.Detail, "FDB hit") {
		t.Fatalf("second l2 step = %+v", l2)
	}
	_, _, _, rule = e.State.Topology.FindRule("research-eg-01")
	if rule.Hits != 2 || len(e.State.Runtime.Flows) != 2 {
		t.Fatalf("hits=%d flows=%d", rule.Hits, len(e.State.Runtime.Flows))
	}
}

func TestEgressExplicitAndDefaultDeny(t *testing.T) {
	e, _ := newTestEngine(t)
	tr := mustTrace(t, e, "scout", "shell.exec", engine.TraceOptions{Payload: "rm -rf /"})
	if tr.Verdict != "blocked" || tr.Code != "EGRESS_DENY" {
		t.Fatalf("verdict = %s/%s", tr.Verdict, tr.Code)
	}
	if tr.EgressRuleID != "research-eg-07" || len(e.State.Runtime.Flows) != 0 || tr.Response != "" {
		t.Fatalf("unexpected blocked result: rule=%q flows=%d resp=%q", tr.EgressRuleID, len(e.State.Runtime.Flows), tr.Response)
	}
	if got := strings.Join(layers(tr), ","); got != "dns,fw" {
		t.Fatalf("layers = %s", got)
	}
	fw := findStep(tr, "fw", nil)
	if fw == nil || fw.Status != "deny" || fw.RuleID != "research-eg-07" || fw.DefaultDeny {
		t.Fatalf("fw step = %+v", fw)
	}
	_, _, _, rule := e.State.Topology.FindRule("research-eg-07")
	if rule.Hits != 1 {
		t.Fatalf("deny rule hit counter = %d, want 1", rule.Hits)
	}

	// Tinkerer has no rule allowing notes.store (cross-VLAN): implicit deny.
	tr2 := mustTrace(t, e, "tinkerer", "notes.store", engine.TraceOptions{Payload: "sneak"})
	if tr2.Code != "EGRESS_DENY" || tr2.EgressRuleID != "" {
		t.Fatalf("verdict = %s rule=%q", tr2.Code, tr2.EgressRuleID)
	}
	fw = findStep(tr2, "fw", nil)
	if fw == nil || !fw.DefaultDeny || fw.Status != "deny" || len(fw.Eval) == 0 {
		t.Fatalf("default deny fw step = %+v", fw)
	}

	// Explicit cross-VLAN isolation rule.
	tr3 := mustTrace(t, e, "tinkerer", "scout", engine.TraceOptions{})
	if tr3.Code != "EGRESS_DENY" || tr3.EgressRuleID != "sandbox-eg-03" {
		t.Fatalf("tinkerer -> scout: %s rule=%q", tr3.Code, tr3.EgressRuleID)
	}
	// Reviewer cannot write.
	tr4 := mustTrace(t, e, "reviewer", "repo.write", engine.TraceOptions{})
	if tr4.Code != "EGRESS_DENY" || tr4.EgressRuleID != "build-eg-10" {
		t.Fatalf("reviewer -> repo.write: %s rule=%q", tr4.Code, tr4.EgressRuleID)
	}
	// On-call cannot deploy.
	tr5 := mustTrace(t, e, "oncall", "deploy.prod", engine.TraceOptions{})
	if tr5.Code != "EGRESS_DENY" || tr5.EgressRuleID != "ops-eg-07" {
		t.Fatalf("oncall -> deploy.prod: %s rule=%q", tr5.Code, tr5.EgressRuleID)
	}
}

func TestInterVLANFlowAndIngressDeny(t *testing.T) {
	e, _ := newTestEngine(t)
	tr := mustTrace(t, e, "scout", "sandbox.run", engine.TraceOptions{Payload: "pytest -q"})
	if tr.Verdict != "delivered" || tr.TTLEnd != 63 || tr.LinkID != "" {
		t.Fatalf("scout -> sandbox.run: %s ttl=%d link=%q (%s)", tr.Verdict, tr.TTLEnd, tr.LinkID, tr.Summary)
	}
	want := "dns,fw,arp,l2,fw,l3,l2,tcp,svc,ct"
	if got := strings.Join(layers(tr), ","); got != want {
		t.Fatalf("layers = %s, want %s", got, want)
	}
	if tr.EgressRuleID != "research-eg-05" || tr.IngressRuleID != "sandbox-in-01" {
		t.Fatalf("rules = %s / %s", tr.EgressRuleID, tr.IngressRuleID)
	}
	l3 := findStep(tr, "l3", nil)
	if l3 == nil || !strings.Contains(l3.Title, "edge-atlas: 10.10.20.101 via vlan20") || !strings.Contains(l3.Detail, "ttl 64→63") {
		t.Fatalf("l3 step = %+v", l3)
	}
	if tr.Path != "research → edge-atlas → sandbox" {
		t.Fatalf("path = %q", tr.Path)
	}
	// Gateway MAC must be learned on the trunk in VLAN 20, and the destination
	// host must be learned on its access port after the reply.
	if f := e.FDBEntry("atlas", 20, "02:42:0a:0a:14:01"); f == nil || f.Port != "trunk" {
		t.Fatalf("gateway fdb entry in vlan 20 = %+v", f)
	}
	if f := e.FDBEntry("atlas", 20, "02:42:0a:0a:14:65"); f == nil || f.Port != "sandbox.run" {
		t.Fatalf("sandbox fdb entry in vlan 20 = %+v", f)
	}

	// Same flow again should be a FDB hit on both switches.
	tr2 := mustTrace(t, e, "scout", "sandbox.run", engine.TraceOptions{Payload: "pytest -q"})
	if tr2.Verdict != "delivered" {
		t.Fatalf("second sandbox flow = %s", tr2.Summary)
	}
	for _, s := range tr2.Steps {
		if s.Layer == "l2" && !strings.Contains(s.Detail, "FDB hit") {
			t.Fatalf("second flow l2 step not a FDB hit: %+v", s)
		}
	}

	// Synthesizer can egress toward artifact.store, WAN is up, but build has
	// no ingress rule for synth: destination default deny.
	tr3 := mustTrace(t, e, "synth", "artifact.store.northstar.rodent", engine.TraceOptions{Payload: "weekly brief"})
	if tr3.Code != "INGRESS_DENY" || tr3.Verdict != "blocked" {
		t.Fatalf("synth -> artifact.store = %s/%s", tr3.Verdict, tr3.Code)
	}
	if tr3.EgressRuleID != "research-eg-04" || tr3.IngressRuleID != "" {
		t.Fatalf("rules: %q / %q", tr3.EgressRuleID, tr3.IngressRuleID)
	}
	last := tr3.Steps[len(tr3.Steps)-1]
	if last.Layer != "fw" || !last.DefaultDeny || last.Status != "deny" || last.Chain != "ingress" || last.LanID != "build" {
		t.Fatalf("last step = %+v", last)
	}
	if len(e.State.Runtime.Flows) != 2 {
		t.Fatalf("blocked flow created a conntrack entry: %d", len(e.State.Runtime.Flows))
	}
	// The SYN crossed the WAN before being dropped at ingress.
	if st := e.State.Runtime.LinkStats["atlas-northstar"]; st.Packets != 1 || st.Flows != 0 || st.Bytes != 58 {
		t.Fatalf("blocked wan stats = %+v", st)
	}

	// Open ingress for synth and retry.
	rule, err := e.AddRule("build", "ingress", engine.NewRule{
		Action: "allow", From: "agent:synth", To: "tool:artifact.store", Protocol: "tcp", Port: 9000, Note: "Publish research briefs",
	})
	if err != nil {
		t.Fatalf("add rule: %v", err)
	}
	if rule.ID != "build-in-03" {
		t.Fatalf("new rule id = %q, want build-in-03", rule.ID)
	}
	tr4 := mustTrace(t, e, "synth", "artifact.store.northstar.rodent", engine.TraceOptions{Payload: "weekly brief"})
	if tr4.Verdict != "delivered" || tr4.IngressRuleID != "build-in-03" || tr4.TTLEnd != 62 {
		t.Fatalf("after allow: %s rule=%s ttl=%d", tr4.Summary, tr4.IngressRuleID, tr4.TTLEnd)
	}
	if st := e.State.Runtime.LinkStats["atlas-northstar"]; st.Flows != 1 || st.Packets != 9 {
		t.Fatalf("wan stats after delivered flow = %+v", st)
	}
}

func TestCrossSiteFlowStatesAndTTL(t *testing.T) {
	e, _ := newTestEngine(t)
	tr := mustTrace(t, e, "scout", "reviewer.northstar.rodent", engine.TraceOptions{Payload: "CVE-2026-0001 looks relevant"})
	if tr.Verdict != "delivered" || tr.TTLEnd != 62 || tr.LinkID != "atlas-northstar" {
		t.Fatalf("verdict=%s code=%s ttl=%d link=%q summary=%s", tr.Verdict, tr.Code, tr.TTLEnd, tr.LinkID, tr.Summary)
	}
	want := "dns,fw,arp,l2,l3,wan,fw,l3,l2,tcp,svc,ct"
	if got := strings.Join(layers(tr), ","); got != want {
		t.Fatalf("layers = %s, want %s", got, want)
	}
	if tr.EgressRuleID != "research-eg-06" || tr.IngressRuleID != "build-in-01" {
		t.Fatalf("rules = %q / %q", tr.EgressRuleID, tr.IngressRuleID)
	}
	if tr.Dst.Kind != "agent" || tr.Dst.Port != 7000 || !strings.Contains(tr.Response, "inbox accepted") {
		t.Fatalf("agent delivery = %+v resp=%q", tr.Dst, tr.Response)
	}
	if tr.Path != "research → edge-atlas → atlas-northstar → edge-northstar → build" {
		t.Fatalf("path = %q", tr.Path)
	}
	wan := findStep(tr, "wan", nil)
	if wan == nil || !strings.Contains(wan.Title, "atlas-northstar") || !strings.Contains(wan.Detail, "100.64.0.1 → edge-northstar 100.64.0.2") {
		t.Fatalf("wan step = %+v", wan)
	}
	if st := e.State.Runtime.LinkStats["atlas-northstar"]; st.Flows != 1 || st.Packets != 8 {
		t.Fatalf("wan stats = %+v", st)
	}
	// The flow is visible in conntrack with a path and link.
	if len(e.State.Runtime.Flows) != 1 || e.State.Runtime.Flows[0].LinkID != "atlas-northstar" || e.State.Runtime.Flows[0].DstPort != 7000 {
		t.Fatalf("flows = %+v", e.State.Runtime.Flows)
	}

	// TTL 1 dies at the source edge before touching the WAN.
	before := e.State.Runtime.LinkStats["atlas-northstar"]
	tr1 := mustTrace(t, e, "scout", "reviewer.northstar.rodent", engine.TraceOptions{TTL: 1})
	if tr1.Code != "TTL_EXCEEDED" || tr1.TTLEnd != 0 || tr1.LinkID != "" {
		t.Fatalf("ttl=1: %s/%s ttl=%d link=%q", tr1.Verdict, tr1.Code, tr1.TTLEnd, tr1.LinkID)
	}
	last := tr1.Steps[len(tr1.Steps)-1]
	if last.Layer != "l3" || last.Status != "deny" || !strings.Contains(last.Title, "edge-atlas") {
		t.Fatalf("ttl=1 last step = %+v", last)
	}
	if after := e.State.Runtime.LinkStats["atlas-northstar"]; after.Packets != before.Packets {
		t.Fatalf("ttl=1 flow reached WAN: before=%+v after=%+v", before, after)
	}
	// TTL 2 crosses the WAN and expires at the destination edge.
	tr2 := mustTrace(t, e, "scout", "reviewer.northstar.rodent", engine.TraceOptions{TTL: 2})
	if tr2.Code != "TTL_EXCEEDED" || tr2.TTLEnd != 0 {
		t.Fatalf("ttl=2: %s/%s ttl=%d", tr2.Verdict, tr2.Code, tr2.TTLEnd)
	}
	last = tr2.Steps[len(tr2.Steps)-1]
	if last.Layer != "l3" || !strings.Contains(last.Title, "edge-northstar") {
		t.Fatalf("ttl=2 last step = %+v", last)
	}
	if after := e.State.Runtime.LinkStats["atlas-northstar"]; after.Packets != before.Packets+1 {
		t.Fatalf("ttl=2 link stats = %+v, want packets %d", after, before.Packets+1)
	}
	// TTL 3 is just enough to cross two routers.
	tr3 := mustTrace(t, e, "scout", "reviewer.northstar.rodent", engine.TraceOptions{TTL: 3})
	if tr3.Verdict != "delivered" || tr3.TTLEnd != 1 {
		t.Fatalf("ttl=3: %s code=%s ttle=%d", tr3.Verdict, tr3.Code, tr3.TTLEnd)
	}
}

func TestWanDownWithdrawsRoutesPurgesFlows(t *testing.T) {
	e, _ := newTestEngine(t)

	// incident-bridge starts down: on-call cannot reach the Atlas synthesizer.
	tr := mustTrace(t, e, "oncall", "synth.atlas.rodent", engine.TraceOptions{Payload: "status?"})
	if tr.Verdict != "blocked" || tr.Code != "LINK_DOWN" || tr.LinkID != "atlas-meridian" {
		t.Fatalf("oncall -> synth = %s/%s link=%q", tr.Verdict, tr.Code, tr.LinkID)
	}
	if tr.DNS == nil || tr.DNS.RCode != "NOERROR" || tr.DNS.IP != "10.10.10.22" {
		t.Fatalf("DNS should resolve remote names even when the data path is down: %+v", tr.DNS)
	}
	if tr.DNS.ViaStatus != "down" || !tr.DNS.Remote {
		t.Fatalf("dns remote metadata = %+v", tr.DNS)
	}
	last := tr.Steps[len(tr.Steps)-1]
	if last.Layer != "l3" || !strings.Contains(last.Title, "edge-meridian: no route to 10.10.10.22") || !strings.Contains(last.Detail, "incident-bridge") || !strings.Contains(last.Detail, "is DOWN") {
		t.Fatalf("last step = %+v", last)
	}
	if len(e.State.Runtime.Flows) != 0 {
		t.Fatalf("blocked flow added to conntrack")
	}

	// Bring the standby link up: routes appear and the flow succeeds.
	ch, err := e.SetWanStatus("incident-bridge", "up")
	if err != nil {
		t.Fatal(err)
	}
	if !ch.Changed || ch.RoutesAffected != 3 || ch.FlowsPurged != 0 {
		t.Fatalf("up change = %+v", ch)
	}
	tr2 := mustTrace(t, e, "oncall", "synth.atlas.rodent", engine.TraceOptions{Payload: "status?"})
	if tr2.Verdict != "delivered" || tr2.LinkID != "atlas-meridian" || tr2.IngressRuleID != "research-in-02" || tr2.TTLEnd != 62 {
		t.Fatalf("after up: %s link=%q ingress=%q ttl=%d", tr2.Summary, tr2.LinkID, tr2.IngressRuleID, tr2.TTLEnd)
	}

	// Establish a flow over research-to-build, then cut the link.
	tr3 := mustTrace(t, e, "scout", "reviewer.northstar.rodent", engine.TraceOptions{})
	if tr3.Verdict != "delivered" {
		t.Fatalf("expected delivered flow: %s", tr3.Summary)
	}
	if len(e.State.Runtime.Flows) != 2 {
		t.Fatalf("flows before cut = %d, want 2", len(e.State.Runtime.Flows))
	}
	ch2, err := e.SetWanStatus("atlas-northstar", "down")
	if err != nil {
		t.Fatal(err)
	}
	if !ch2.Changed || ch2.FlowsPurged != 1 || ch2.RoutesAffected != 3 {
		t.Fatalf("down change = %+v", ch2)
	}
	if len(e.State.Runtime.Flows) != 1 || e.State.Runtime.Flows[0].LinkID != "atlas-meridian" {
		t.Fatalf("purge kept wrong flows: %+v", e.State.Runtime.Flows)
	}
	for _, r := range engine.BuildRIB(&e.State.Topology, "atlas") {
		if r.Prefix == "10.20.30.0/24" {
			t.Fatalf("route to northstar still in RIB after down: %+v", r)
		}
	}
	for _, r := range engine.BuildRIB(&e.State.Topology, "northstar") {
		if r.Prefix == "10.10.10.0/24" || r.Prefix == "10.10.20.0/24" {
			t.Fatalf("atlas route still in northstar RIB after cut: %+v", r)
		}
	}
	// The other peering (northstar-meridian) must remain in northstar's RIB.
	foundMeridian := false
	for _, r := range engine.BuildRIB(&e.State.Topology, "northstar") {
		if r.Prefix == "10.30.40.0/24" && r.LinkID == "northstar-meridian" {
			foundMeridian = true
		}
	}
	if !foundMeridian {
		t.Fatalf("independent peering route was withdrawn by cutting atlas-northstar")
	}
	tr4 := mustTrace(t, e, "scout", "reviewer.northstar.rodent", engine.TraceOptions{})
	if tr4.Code != "LINK_DOWN" || tr4.LinkID != "atlas-northstar" {
		t.Fatalf("after cut: %s/%s link=%q", tr4.Verdict, tr4.Code, tr4.LinkID)
	}
	// Toggling to the same status is a no-op and does not log an event.
	eventsBefore := len(e.State.Runtime.Events)
	ch3, err := e.SetWanStatus("atlas-northstar", "down")
	if err != nil || ch3.Changed || len(e.State.Runtime.Events) != eventsBefore {
		t.Fatalf("idempotent down: ch=%+v err=%v events=%d->%d", ch3, err, eventsBefore, len(e.State.Runtime.Events))
	}
}

func TestPortUnreachableAfterFirewallAllows(t *testing.T) {
	e, _ := newTestEngine(t)
	// Add an any-protocol/any-port allow for notes.store, then aim at a closed port.
	if _, err := e.AddRule("research", "egress", engine.NewRule{
		Action: "allow", From: "agent:scout", To: "tool:notes.store", Protocol: "any", Port: 0, Note: "test",
	}); err != nil {
		t.Fatal(err)
	}
	tr := mustTrace(t, e, "scout", "notes.store", engine.TraceOptions{Port: 9999})
	if tr.Code != "PORT_UNREACHABLE" {
		t.Fatalf("code = %s (%s)", tr.Code, tr.Summary)
	}
	last := tr.Steps[len(tr.Steps)-1]
	if last.Layer != "l4" || last.Status != "deny" {
		t.Fatalf("last step = %+v", last)
	}
	if len(e.State.Runtime.Flows) != 0 {
		t.Fatalf("unreachable port created flow")
	}

	// Existing tcp/8080 rule does not match a UDP datagram, so it default-denies.
	tr2 := mustTrace(t, e, "scout", "web.search", engine.TraceOptions{Protocol: "udp"})
	if tr2.Code != "EGRESS_DENY" || tr2.EgressRuleID != "" {
		t.Fatalf("udp to web.search = %s rule=%q", tr2.Code, tr2.EgressRuleID)
	}
}

func TestUDPFlow(t *testing.T) {
	e, _ := newTestEngine(t)
	// Allow UDP to a UDP tool: change sandbox.run protocol via manifest is
	// impossible at runtime, so verify with notes.store using fresh rules.
	if _, err := e.AddRule("research", "egress", engine.NewRule{Action: "allow", From: "agent:scout", To: "tool:notes.store", Protocol: "udp", Port: 8080, Top: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.AddRule("research", "ingress", engine.NewRule{Action: "allow", From: "agent:scout", To: "tool:notes.store", Protocol: "udp", Port: 8080}); err != nil {
		t.Fatal(err)
	}
	// Local flow uses egress, then the listener check fails because notes.store is TCP.
	tr := mustTrace(t, e, "scout", "notes.store", engine.TraceOptions{Protocol: "udp", Payload: "datagram"})
	if tr.Code != "PORT_UNREACHABLE" {
		t.Fatalf("udp to tcp tool = %s (%s)", tr.Code, tr.Summary)
	}

	// Mutate a copy of the topology in a fresh state: make pkg.fetch UDP and
	// open the sandbox paths to exercise the full UDP delivery path.
	e2, _ := newTestEngine(t)
	tool := e2.State.Topology.Tool("pkg.fetch")
	tool.Protocol = "udp"
	if _, err := e2.AddRule("sandbox", "egress", engine.NewRule{Action: "allow", From: "agent:tinkerer", To: "tool:pkg.fetch", Protocol: "udp", Port: 443}); err != nil {
		t.Fatal(err)
	}
	if _, err := e2.AddRule("sandbox", "ingress", engine.NewRule{Action: "allow", From: "agent:tinkerer", To: "tool:pkg.fetch", Protocol: "udp", Port: 443, Top: true}); err != nil {
		t.Fatal(err)
	}
	tr2 := mustTrace(t, e2, "tinkerer", "pkg.fetch", engine.TraceOptions{Protocol: "udp", Payload: "fetch react"})
	if tr2.Verdict != "delivered" || tr2.Packets != 2 || tr2.Protocol != "udp" {
		t.Fatalf("udp flow = %s pkts=%d proto=%s", tr2.Summary, tr2.Packets, tr2.Protocol)
	}
	lastLayers := strings.Join(layers(tr2), ",")
	if !strings.Contains(lastLayers, "udp,svc,ct") {
		t.Fatalf("udp layers = %s", lastLayers)
	}
}

func TestDNSResolver(t *testing.T) {
	e, clock := newTestEngine(t)

	ans, err := e.LookupDNS("scout", "web.search")
	if err != nil {
		t.Fatal(err)
	}
	if ans.RCode != "NOERROR" || ans.FQDN != "web.search.atlas.rodent" || ans.IP != "10.10.10.101" ||
		ans.Cached || ans.TTL != 60 || ans.Zone != "atlas.rodent" || ans.Resolver != "10.10.10.1:53" || ans.Remote {
		t.Fatalf("answer = %+v", ans)
	}
	if len(ans.Attempts) != 1 || ans.Attempts[0] != "web.search.atlas.rodent" {
		t.Fatalf("attempts = %v", ans.Attempts)
	}
	ans2, _ := e.LookupDNS("scout", "web.search")
	if !ans2.Cached || ans2.IP != "10.10.10.101" {
		t.Fatalf("cached answer = %+v", ans2)
	}
	if len(e.State.Runtime.Events) != 2 || e.State.Runtime.Events[0].Kind != "dns" || e.State.Runtime.Events[0].Verdict != "resolved" {
		t.Fatalf("dns events = %+v", e.State.Runtime.Events)
	}

	// Alias search -> web.search via CNAME.
	alias, _ := e.LookupDNS("scout", "search")
	if alias.RCode != "NOERROR" || alias.FQDN != "search.atlas.rodent" || alias.Canonical != "web.search.atlas.rodent" ||
		alias.IP != "10.10.10.101" || len(alias.CNAMEs) != 1 || !strings.Contains(alias.CNAMEs[0], "search.atlas.rodent → web.search.atlas.rodent") {
		t.Fatalf("alias answer = %+v", alias)
	}

	// Remote FQDN: 2 dots, absolute, remote zone via active WAN link.
	remote, _ := e.LookupDNS("scout", "reviewer.northstar.rodent.")
	if remote.RCode != "NOERROR" || remote.FQDN != "reviewer.northstar.rodent" || remote.IP != "10.20.30.22" ||
		!remote.Remote || remote.ViaLink != "atlas-northstar" || remote.ViaStatus != "up" || remote.Zone != "northstar.rodent" {
		t.Fatalf("remote answer = %+v", remote)
	}

	// A single label never leaves the local search domain, even if a remote
	// host has that name.
	miss, _ := e.LookupDNS("scout", "reviewer")
	if miss.RCode != "NXDOMAIN" || miss.FQDN != "reviewer.atlas.rodent" || miss.SiteID != "atlas" {
		t.Fatalf("short remote name = %+v", miss)
	}
	aliasPage, _ := e.LookupDNS("oncall", "page")
	if aliasPage.RCode != "NOERROR" || aliasPage.Canonical != "pager.send.meridian.rodent" || aliasPage.IP != "10.30.40.123" {
		t.Fatalf("oncall alias page = %+v", aliasPage)
	}

	// Unknown dotted name: both the search-qualified and absolute attempts are
	// reported.
	miss2, _ := e.LookupDNS("scout", "does.notexist")
	if miss2.RCode != "NXDOMAIN" || len(miss2.Attempts) != 2 {
		t.Fatalf("double miss = %+v", miss2)
	}

	// Remote zones resolve for DNS even when the data-plane link is down.
	down, _ := e.LookupDNS("oncall", "synth.atlas.rodent")
	if down.RCode != "NOERROR" || down.IP != "10.10.10.22" || !down.Remote || down.ViaLink != "atlas-meridian" || down.ViaStatus != "down" {
		t.Fatalf("down-link remote answer = %+v", down)
	}

	// Literal address bypasses DNS.
	lit, _ := e.LookupDNS("scout", "10.10.10.102")
	if !lit.Literal || lit.IP != "10.10.10.102" || lit.RCode != "NOERROR" {
		t.Fatalf("literal answer = %+v", lit)
	}

	// Cache expires after 60s.
	*clock = clock.Add(61 * time.Second)
	ans3, _ := e.LookupDNS("scout", "web.search")
	if ans3.Cached {
		t.Fatalf("answer should have expired from cache: %+v", ans3)
	}
}

func TestFirewallMutationsAndOrdering(t *testing.T) {
	e, _ := newTestEngine(t)
	// Add a deny at the top: it shadows the existing allow.
	deny, err := e.AddRule("research", "egress", engine.NewRule{
		Action: "deny", From: "agent:scout", To: "tool:web.search", Protocol: "tcp", Port: 443, Note: "freeze", Top: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if deny.ID != "research-eg-08" || deny.Hits != 0 {
		t.Fatalf("new rule = %+v", deny)
	}
	tr := mustTrace(t, e, "scout", "web.search", engine.TraceOptions{})
	if tr.Code != "EGRESS_DENY" || tr.EgressRuleID != "research-eg-08" || !strings.Contains(tr.Summary, "by research-eg-08") {
		t.Fatalf("shadowed flow = %s rule=%q", tr.Code, tr.EgressRuleID)
	}
	fw := findStep(tr, "fw", nil)
	if fw == nil || len(fw.Eval) != 1 || fw.Eval[0].RuleID != "research-eg-08" || fw.Eval[0].Result != "match" {
		t.Fatalf("top-deny eval = %+v", fw)
	}

	// Disable it: the original allow takes over and the disabled rule is skipped.
	if _, err := e.SetRuleEnabled("research-eg-08", false); err != nil {
		t.Fatal(err)
	}
	tr = mustTrace(t, e, "scout", "web.search", engine.TraceOptions{})
	if tr.Verdict != "delivered" || tr.EgressRuleID != "research-eg-01" {
		t.Fatalf("after disable: %s rule=%q", tr.Summary, tr.EgressRuleID)
	}
	fw = findStep(tr, "fw", nil)
	if fw == nil || len(fw.Eval) < 2 || fw.Eval[0].Result != "disabled" || fw.Eval[0].Reason != "disabled" || fw.Eval[1].Result != "match" {
		t.Fatalf("disabled eval = %+v", fw)
	}

	// Move the disabled deny to the bottom, re-enable: allow comes first, so it
	// does not block.
	_, pos, err := e.MoveRule("research-eg-08", "bottom")
	if err != nil {
		t.Fatal(err)
	}
	if pos != 8 {
		t.Fatalf("position after bottom = %d, want 8", pos)
	}
	if _, err := e.SetRuleEnabled("research-eg-08", true); err != nil {
		t.Fatal(err)
	}
	tr = mustTrace(t, e, "scout", "web.search", engine.TraceOptions{})
	if tr.Verdict != "delivered" || tr.EgressRuleID != "research-eg-01" {
		t.Fatalf("after move bottom: %s rule=%q", tr.Summary, tr.EgressRuleID)
	}
	_, pos, err = e.MoveRule("research-eg-08", "up")
	if err != nil || pos != 7 {
		t.Fatalf("move up: pos=%d err=%v", pos, err)
	}
	// Remove the rule; deleting an unknown rule errors.
	if _, err := e.RemoveRule("research-eg-08"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, r := e.State.Topology.FindRule("research-eg-08"); r != nil {
		t.Fatalf("rule still present after removal")
	}
	if _, err := e.RemoveRule("research-eg-08"); err == nil {
		t.Fatal("expected error removing missing rule")
	}
	if _, err := e.AddRule("research", "egress", engine.NewRule{Action: "allow", From: "agent:nobody", To: "any"}); err == nil {
		t.Fatal("expected unknown agent selector error")
	}
	if _, err := e.AddRule("research", "egress", engine.NewRule{Action: "permit", From: "any", To: "any"}); err == nil {
		t.Fatal("expected invalid action error")
	}
	if _, err := e.AddRule("research", "sideways", engine.NewRule{Action: "allow", From: "any", To: "any"}); err == nil {
		t.Fatal("expected invalid chain error")
	}
	if _, err := e.SetWanStatus("nope", "up"); err == nil {
		t.Fatal("expected unknown WAN error")
	}
}

func TestPruneExpiredFlowsAndDryRunClone(t *testing.T) {
	e, clock := newTestEngine(t)
	mustTrace(t, e, "scout", "web.search", engine.TraceOptions{})
	if len(e.State.Runtime.Flows) != 1 {
		t.Fatal("expected one flow")
	}
	clone, err := e.State.Clone()
	if err != nil {
		t.Fatal(err)
	}
	if clone.ManifestText != e.State.ManifestText || len(clone.Runtime.Flows) != 1 {
		t.Fatalf("clone mismatch")
	}
	*clock = clock.Add(5*time.Minute + time.Second)
	e.Prune()
	if len(e.State.Runtime.Flows) != 0 {
		t.Fatalf("flow not expired: %+v", e.State.Runtime.Flows)
	}
	// Event log is capped.
	for i := 0; i < engine.MaxEvents+20; i++ {
		if _, err := e.LookupDNS("scout", "web.search"); err != nil {
			t.Fatal(err)
		}
	}
	if len(e.State.Runtime.Events) > engine.MaxEvents {
		t.Fatalf("events not capped: %d", len(e.State.Runtime.Events))
	}
}

func TestIPLiteralAndProtocolOverrideErrors(t *testing.T) {
	e, _ := newTestEngine(t)
	tr := mustTrace(t, e, "scout", "10.10.10.101", engine.TraceOptions{Payload: "literal target"})
	if tr.Verdict != "delivered" || tr.DNS == nil || !tr.DNS.Literal || tr.Dst.ID != "web.search" {
		t.Fatalf("literal trace = %s dns=%+v dst=%+v", tr.Summary, tr.DNS, tr.Dst)
	}
	if _, err := e.Trace("scout", "10.10.10.250", engine.TraceOptions{}); err == nil || !strings.Contains(err.Error(), "no agent or tool owns") {
		t.Fatalf("expected literal host error, got %v", err)
	}
	if _, err := e.Trace("scout", "web.search", engine.TraceOptions{TTL: 300}); err == nil {
		t.Fatal("expected ttl range error")
	}
	if _, err := e.Trace("scout", "web.search", engine.TraceOptions{Protocol: "icmp"}); err == nil {
		t.Fatal("expected protocol error")
	}
	if _, err := e.Trace("scout", "web.search", engine.TraceOptions{Payload: strings.Repeat("x", 1025)}); err == nil {
		t.Fatal("expected payload limit error")
	}
	if _, err := e.Trace("ghost", "web.search", engine.TraceOptions{}); err == nil {
		t.Fatal("expected unknown agent error")
	}
}
