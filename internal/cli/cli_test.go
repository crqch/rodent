package cli_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crqch/rodent/internal/cli"
	"github.com/crqch/rodent/lab"
)

func fixedNow() time.Time {
	return time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
}

// runCLI invokes the CLI with an isolated state file and color disabled.
func runCLI(t *testing.T, state string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	full := append([]string{"--state", state, "--no-color"}, args...)
	code := cli.Run(full, &out, &errOut, fixedNow)
	return code, out.String(), errOut.String()
}

func mustRun(t *testing.T, state string, args ...string) string {
	t.Helper()
	code, out, errOut := runCLI(t, state, args...)
	if code != 0 {
		t.Fatalf("rodent %s: exit %d\nstdout:\n%s\nstderr:\n%s", strings.Join(args, " "), code, out, errOut)
	}
	return out
}

func TestCLITraceFlowDryRunAndJSON(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state.json")

	out := mustRun(t, state, "trace", "scout", "web.search", "--data", "rust async runtimes")
	for _, want := range []string{"TRACE fl-000001", "DELIVERED", "research-eg-01", "sw-atlas vlan 10", "5 synthetic results", "rust async runtimes"} {
		if !strings.Contains(out, want) {
			t.Errorf("trace output missing %q:\n%s", want, out)
		}
	}
	if _, err := os.Stat(state); err != nil {
		t.Fatalf("state file was not created by auto-init: %v", err)
	}

	out = mustRun(t, state, "trace", "scout", "shell.exec")
	if !strings.Contains(out, "BLOCKED") || !strings.Contains(out, "EGRESS_DENY") || !strings.Contains(out, "research-eg-07") {
		t.Fatalf("explicit deny output unexpected:\n%s", out)
	}

	// Dry run must not alter the state file byte-for-byte.
	before, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	out = mustRun(t, state, "trace", "scout", "sandbox.run", "--data", "x", "--dry-run")
	if !strings.Contains(out, "(dry run, state unchanged)") || !strings.Contains(out, "DELIVERED") {
		t.Fatalf("dry run output:\n%s", out)
	}
	after, _ := os.ReadFile(state)
	if !bytes.Equal(before, after) {
		t.Fatal("dry run modified the state file")
	}

	// JSON mode is machine-readable and includes the trace structure.
	out = mustRun(t, state, "--json", "trace", "scout", "sandbox.run", "--data", "x")
	var tr struct {
		FlowID   string `json:"flow_id"`
		Verdict  string `json:"verdict"`
		Code     string `json:"code"`
		TTLStart int    `json:"ttl_start"`
		TTLEnd   int    `json:"ttl_end"`
		Packets  int    `json:"packets"`
		Steps    []struct {
			Layer  string `json:"layer"`
			Status string `json:"status"`
		} `json:"steps"`
		StepsRaw []json.RawMessage `json:"-"`
	}
	if err := json.Unmarshal([]byte(out), &tr); err != nil {
		t.Fatalf("json trace did not parse: %v\n%s", err, out)
	}
	if tr.Verdict != "delivered" || tr.Code != "DELIVERED" || tr.TTLStart != 64 || tr.TTLEnd != 63 || tr.Packets != 8 {
		t.Fatalf("json trace = %+v", tr)
	}
	if len(tr.Steps) < 8 || tr.Steps[0].Layer != "dns" {
		t.Fatalf("json steps = %+v", tr.Steps)
	}

	// A flag-like value after --data must be treated as payload, not a global flag.
	out = mustRun(t, state, "trace", "scout", "web.search", "--data", "--json")
	if strings.HasPrefix(strings.TrimSpace(out), "{") {
		t.Fatalf("--data value was stolen by global --json:\n%s", out)
	}
	if !strings.Contains(out, `for "--json"`) || !strings.Contains(out, "DELIVERED") {
		t.Fatalf("flag-like payload output:\n%s", out)
	}

	// Unknown agents are runtime errors (exit 1), not usage errors.
	code, _, errOut := runCLI(t, state, "trace", "ghost", "web.search")
	if code != 1 || !strings.Contains(errOut, `unknown agent "ghost"`) {
		t.Fatalf("unknown agent: exit=%d stderr=%q", code, errOut)
	}
}

func TestCLIFirewallWanAndReset(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state.json")
	mustRun(t, state, "trace", "scout", "web.search") // initialize state

	out := mustRun(t, state, "fw", "allow", "build", "ingress",
		"--from", "agent:synth", "--to", "tool:artifact.store", "--proto", "tcp", "--port", "9000",
		"--note", "Publish briefs", "--top")
	if !strings.Contains(out, "added build-in-03") || !strings.Contains(out, "position 1 of 3") {
		t.Fatalf("fw allow output:\n%s", out)
	}

	out = mustRun(t, state, "trace", "synth", "artifact.store.northstar.rodent", "--data", "brief")
	if !strings.Contains(out, "DELIVERED") || !strings.Contains(out, "build-in-03") || !strings.Contains(out, "ttl 62") {
		t.Fatalf("trace after ingress allow:\n%s", out)
	}

	out = mustRun(t, state, "wan", "down", "research-to-build") // resolve by display name
	if !strings.Contains(out, "DOWN") || !strings.Contains(out, "route entries withdrawn") || !strings.Contains(out, "1 flows purged") {
		t.Fatalf("wan down output:\n%s", out)
	}

	// The RIB of atlas must no longer contain Northstar's prefix; the
	// northstar-meridian peering remains intact in northstar's RIB.
	out = mustRun(t, state, "--json", "routes", "--site", "atlas")
	var ribs []struct {
		Site   string `json:"site"`
		Routes []struct {
			Prefix string `json:"prefix"`
			Kind   string `json:"kind"`
		} `json:"routes"`
	}
	if err := json.Unmarshal([]byte(out), &ribs); err != nil || len(ribs) != 1 {
		t.Fatalf("routes json: err=%v out=%s", err, out)
	}
	for _, r := range ribs[0].Routes {
		if r.Prefix == "10.20.30.0/24" {
			t.Fatalf("withdrawn route still present: %+v", r)
		}
	}

	out = mustRun(t, state, "trace", "scout", "reviewer.northstar.rodent")
	if !strings.Contains(out, "BLOCKED") || !strings.Contains(out, "LINK_DOWN") || !strings.Contains(out, "research-to-build (atlas-northstar) is DOWN") {
		t.Fatalf("trace with link down:\n%s", out)
	}

	out = mustRun(t, state, "wan", "up", "incident-bridge")
	if !strings.Contains(out, "UP") || !strings.Contains(out, "route entries installed") {
		t.Fatalf("wan up output:\n%s", out)
	}
	out = mustRun(t, state, "trace", "oncall", "synth.atlas.rodent", "--data", "status?")
	if !strings.Contains(out, "DELIVERED") || !strings.Contains(out, "research-in-02") || !strings.Contains(out, "atlas-meridian") {
		t.Fatalf("trace after incident bridge up:\n%s", out)
	}

	// Restore research-to-build, then disable the new ingress rule: the flow
	// reaches build and is denied there by the implicit default deny.
	mustRun(t, state, "wan", "up", "research-to-build")
	out = mustRun(t, state, "fw", "disable", "build-in-03")
	if !strings.Contains(out, "disabled") {
		t.Fatalf("fw disable output:\n%s", out)
	}
	out = mustRun(t, state, "trace", "synth", "artifact.store.northstar.rodent")
	if !strings.Contains(out, "INGRESS_DENY") || !strings.Contains(out, "DENY default · ingress@build") {
		t.Fatalf("trace after disabling ingress rule:\n%s", out)
	}

	// Flow listing and events are persisted.
	out = mustRun(t, state, "--json", "flows")
	var flows []map[string]any
	if err := json.Unmarshal([]byte(out), &flows); err != nil || len(flows) != 2 {
		t.Fatalf("flows json: err=%v out=%s", err, out)
	}
	if flows[0]["dst_id"] != "synth" || flows[0]["link_id"] != "atlas-meridian" {
		t.Fatalf("flow json = %+v", flows[0])
	}
	out = mustRun(t, state, "--json", "fdb")
	var fdb []map[string]any
	if err := json.Unmarshal([]byte(out), &fdb); err != nil || len(fdb) == 0 {
		t.Fatalf("fdb json: err=%v out=%s", err, out)
	}
	out = mustRun(t, state, "--json", "arp")
	var arp []map[string]any
	if err := json.Unmarshal([]byte(out), &arp); err != nil || len(arp) == 0 {
		t.Fatalf("arp json: err=%v out=%s", err, out)
	}
	out = mustRun(t, state, "log", "-n", "5", "--kind", "wan")
	if !strings.Contains(out, "LINK_DOWN") && !strings.Contains(out, "wan") {
		t.Fatalf("log output:\n%s", out)
	}

	// Reset restores the manifest snapshot and clears runtime state.
	out = mustRun(t, state, "reset")
	if !strings.Contains(out, "reset") {
		t.Fatalf("reset output:\n%s", out)
	}
	out = mustRun(t, state, "--json", "status")
	var st map[string]any
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatalf("status json: %v", err)
	}
	if st["flows"].(float64) != 0 || st["rules_total"].(float64) != 33 || st["wan_up"].(float64) != 2 || st["rule_hits"].(float64) != 0 {
		t.Fatalf("status after reset = %+v", st)
	}
	out = mustRun(t, state, "trace", "synth", "artifact.store.northstar.rodent")
	if !strings.Contains(out, "INGRESS_DENY") {
		t.Fatalf("reset did not clear the added rule:\n%s", out)
	}
}

func TestCLIReachabilityIsDryRun(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state.json")
	mustRun(t, state, "dns", "scout", "web.search") // initialize state
	before, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	type target struct {
		Target      string `json:"target"`
		Kind        string `json:"kind"`
		Verdict     string `json:"verdict"`
		Code        string `json:"code"`
		EgressRule  string `json:"egress_rule"`
		IngressRule string `json:"ingress_rule"`
		LinkID      string `json:"link_id"`
	}
	type agentReach struct {
		Agent     string   `json:"agent"`
		Reachable int      `json:"reachable"`
		Total     int      `json:"total"`
		Targets   []target `json:"targets"`
	}
	find := func(ar agentReach, id string) target {
		for _, tg := range ar.Targets {
			if tg.Target == id {
				return tg
			}
		}
		t.Fatalf("target %q not found in %+v", id, ar)
		return target{}
	}

	out := mustRun(t, state, "--json", "reach", "--agent", "scout")
	var one []agentReach
	if err := json.Unmarshal([]byte(out), &one); err != nil || len(one) != 1 {
		t.Fatalf("reach json: err=%v out=%s", err, out)
	}
	scout := one[0]
	if scout.Reachable != 4 || scout.Total != 18 {
		t.Fatalf("scout reach = %d/%d, want 4/18", scout.Reachable, scout.Total)
	}
	if tg := find(scout, "web.search"); tg.Verdict != "delivered" || tg.EgressRule != "research-eg-01" {
		t.Fatalf("scout -> web.search = %+v", tg)
	}
	if tg := find(scout, "reviewer"); tg.Verdict != "delivered" || tg.IngressRule != "build-in-01" || tg.LinkID != "atlas-northstar" {
		t.Fatalf("scout -> reviewer = %+v", tg)
	}
	if tg := find(scout, "shell.exec"); tg.Verdict != "blocked" || tg.Code != "EGRESS_DENY" || tg.EgressRule != "research-eg-07" {
		t.Fatalf("scout -> shell.exec = %+v", tg)
	}
	if tg := find(scout, "deploy.prod"); tg.Verdict != "blocked" || tg.Code != "EGRESS_DENY" || tg.EgressRule != "" {
		t.Fatalf("scout -> deploy.prod = %+v", tg)
	}

	// Full matrix has one record per agent; reach does not alter state at all.
	out = mustRun(t, state, "--json", "reach")
	var all []agentReach
	if err := json.Unmarshal([]byte(out), &all); err != nil || len(all) != 7 {
		t.Fatalf("full reach: err=%v len=%d", err, len(all))
	}
	for _, ar := range all {
		if ar.Total != 18 {
			t.Fatalf("agent %s total=%d, want 18", ar.Agent, ar.Total)
		}
		if ar.Agent == "oncall" {
			if tg := find(ar, "synth"); tg.Code != "LINK_DOWN" || tg.LinkID != "atlas-meridian" {
				t.Fatalf("oncall -> synth = %+v", tg)
			}
			if ar.Reachable != 2 {
				t.Fatalf("oncall reach = %d, want 2", ar.Reachable)
			}
		}
	}
	after, _ := os.ReadFile(state)
	if !bytes.Equal(before, after) {
		t.Fatal("reach modified the state file")
	}

	// Blocked rows explain ingress default deny when --all is passed.
	out = mustRun(t, state, "reach", "--agent", "synth", "--all")
	if !strings.Contains(out, "INGRESS_DENY (ingress default deny)") || !strings.Contains(out, "ALLOW research-eg-03") || !strings.Contains(out, "artifact.store") {
		t.Fatalf("reach --all output:\n%s", out)
	}

	// Opening the incident bridge makes synth reachable from on-call.
	mustRun(t, state, "wan", "up", "incident-bridge")
	out = mustRun(t, state, "--json", "reach", "--agent", "oncall")
	one = nil
	if err := json.Unmarshal([]byte(out), &one); err != nil || len(one) != 1 {
		t.Fatalf("oncall reach after wan up: %v", err)
	}
	if one[0].Reachable != 3 {
		t.Fatalf("oncall reach after wan up = %d, want 3", one[0].Reachable)
	}
	if tg := find(one[0], "synth"); tg.Verdict != "delivered" || tg.IngressRule != "research-in-02" || tg.LinkID != "atlas-meridian" {
		t.Fatalf("oncall -> synth after wan up = %+v", tg)
	}
}

func TestCLIInitApplyAndValidation(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state.json")
	manifestPath := filepath.Join(dir, "custom.net")

	out := mustRun(t, state, "init", "--out", manifestPath)
	if !strings.Contains(out, "wrote") || !strings.Contains(out, "applied") {
		t.Fatalf("init output:\n%s", out)
	}
	data, err := os.ReadFile(manifestPath)
	if err != nil || string(data) != lab.DefaultManifest {
		t.Fatalf("init manifest mismatch: err=%v len=%d", err, len(data))
	}
	stateBefore, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}

	// Invalid manifest: nonzero exit, line or topology error, state untouched.
	badPath := filepath.Join(dir, "bad.net")
	bad := "site s {\n  asn 65001\n}\nlan l {\n  site s\n  vlan 10\n  cidr 10.0.0.0/24\n}\nagent a {\n  lan l\n  ip 10.0.0.1\n}\n"
	if err := os.WriteFile(badPath, []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := runCLI(t, state, "apply", badPath)
	if code != 1 || !strings.Contains(errOut, "gateway") {
		t.Fatalf("bad apply: exit=%d stderr=%q", code, errOut)
	}
	stateAfter, _ := os.ReadFile(state)
	if !bytes.Equal(stateBefore, stateAfter) {
		t.Fatal("failed apply modified the state file")
	}

	// Syntax errors carry a line number.
	syntaxPath := filepath.Join(dir, "syntax.net")
	if err := os.WriteFile(syntaxPath, []byte("site s {\n  asn nope\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errOut = runCLI(t, state, "apply", syntaxPath)
	if code != 1 || !strings.Contains(errOut, "line 2") {
		t.Fatalf("syntax apply: exit=%d stderr=%q", code, errOut)
	}

	// A small custom manifest exercises defaults and a fresh topology.
	custom := `site lab "Lab" {
  asn 65010
}
lan core "Core" {
  site lab
  vlan 7
  cidr 10.9.0.0/24
}
agent alpha "Alpha" {
  lan core
  ip 10.9.0.10
}
tool echo "Echo" {
  lan core
  ip 10.9.0.20
  port 9000
}
firewall core {
  egress {
    allow agent:alpha -> tool:echo tcp/9000
  }
}
`
	customPath := filepath.Join(dir, "small.net")
	if err := os.WriteFile(customPath, []byte(custom), 0o644); err != nil {
		t.Fatal(err)
	}
	out = mustRun(t, state, "apply", customPath)
	if !strings.Contains(out, "applied") || !strings.Contains(out, "1 sites · 1 VLANs · 1 agents · 1 tools") {
		t.Fatalf("custom apply output:\n%s", out)
	}
	out = mustRun(t, state, "trace", "alpha", "echo", "--data", "hi")
	if !strings.Contains(out, "DELIVERED") {
		t.Fatalf("custom trace:\n%s", out)
	}
	if !strings.Contains(out, "sw-lab vlan 7") || !strings.Contains(out, "echo.lab.rodent = 10.9.0.20") {
		t.Fatalf("custom trace missing defaults:\n%s", out)
	}
	// Local flow only evaluates egress, so no ingress rule was needed.
	out = mustRun(t, state, "--json", "routes")
	var ribs []struct {
		Routes []struct {
			Prefix string `json:"prefix"`
			Dev    string `json:"dev"`
		} `json:"routes"`
	}
	if err := json.Unmarshal([]byte(out), &ribs); err != nil || len(ribs) != 1 || len(ribs[0].Routes) != 1 || ribs[0].Routes[0].Dev != "vlan7" {
		t.Fatalf("custom routes json = %s (err=%v)", out, err)
	}

	// reset re-applies the stored custom snapshot, not the built-in lab.
	mustRun(t, state, "fw", "disable", "core-eg-01")
	mustRun(t, state, "reset")
	out = mustRun(t, state, "trace", "alpha", "echo")
	if !strings.Contains(out, "DELIVERED") {
		t.Fatalf("reset did not re-apply custom manifest:\n%s", out)
	}
}

func TestCLIUsageHelpAndErrors(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state.json")

	var out, errOut bytes.Buffer
	if code := cli.Run([]string{"--help"}, &out, &errOut, fixedNow); code != 0 || !strings.Contains(out.String(), "USAGE") || !strings.Contains(out.String(), "trace <agent>") {
		t.Fatalf("help: code=%d out=%s err=%s", code, out.String(), errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if code := cli.Run([]string{"fw", "--help"}, &out, &errOut, fixedNow); code != 0 || !strings.Contains(out.String(), "fw allow|deny") {
		t.Fatalf("fw help: code=%d out=%s err=%s", code, out.String(), errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if code := cli.Run([]string{"version"}, &out, &errOut, fixedNow); code != 0 || strings.TrimSpace(out.String()) != "rodent "+cli.Version {
		t.Fatalf("version: code=%d out=%q", code, out.String())
	}

	code, outStr, errStr := runCLI(t, state, "trace", "scout")
	if code != 2 || !strings.Contains(errStr, "usage: rodent trace") {
		t.Fatalf("missing trace args: exit=%d err=%q out=%q", code, errStr, outStr)
	}
	code, _, errStr = runCLI(t, state, "bogus")
	if code != 2 || !strings.Contains(errStr, "unknown command") {
		t.Fatalf("unknown command: exit=%d err=%q", code, errStr)
	}
	code, _, errStr = runCLI(t, state, "fw", "allow", "research", "egress", "--from", "agent:nobody", "--to", "any")
	if code != 1 || !strings.Contains(errStr, "unknown agent") {
		t.Fatalf("invalid selector: exit=%d err=%q", code, errStr)
	}
	code, _, errStr = runCLI(t, state, "wan", "up", "no-such-link")
	if code != 1 || !strings.Contains(errStr, "unknown wan link") {
		t.Fatalf("unknown wan link: exit=%d err=%q", code, errStr)
	}

	// --dry-run trace on a fresh state must leave no events or flows behind.
	clean := filepath.Join(dir, "clean.json")
	mustRun(t, clean, "trace", "scout", "web.search", "--dry-run")
	outStr = mustRun(t, clean, "--json", "status")
	var st map[string]any
	if err := json.Unmarshal([]byte(outStr), &st); err != nil {
		t.Fatal(err)
	}
	if st["flows"].(float64) != 0 || st["events"].(float64) != 0 || st["rule_hits"].(float64) != 0 || st["fdb_entries"].(float64) != 0 {
		t.Fatalf("dry run mutated state: %+v", st)
	}
}
