package manifest_test

import (
	"strings"
	"testing"

	"github.com/crqch/rodent/internal/manifest"
	"github.com/crqch/rodent/lab"
)

func TestParseDefaultLab(t *testing.T) {
	topo, err := manifest.Parse(lab.DefaultManifest)
	if err != nil {
		t.Fatalf("default manifest failed to parse: %v", err)
	}
	if len(topo.Sites) != 3 || len(topo.Lans) != 4 || len(topo.Agents) != 7 || len(topo.Tools) != 12 || len(topo.WanLinks) != 3 {
		t.Fatalf("unexpected counts: sites=%d lans=%d agents=%d tools=%d wan=%d",
			len(topo.Sites), len(topo.Lans), len(topo.Agents), len(topo.Tools), len(topo.WanLinks))
	}
	// Defaults and derived fields.
	tool := topo.Tool("web.search")
	if tool == nil || tool.FQDN != "web.search.atlas.rodent" || tool.MAC != "02:42:0a:0a:0a:65" || tool.Protocol != "tcp" {
		t.Fatalf("tool derivation wrong: %+v", tool)
	}
	agent := topo.Agent("scout")
	if agent == nil || agent.FQDN != "scout.atlas.rodent" || agent.Port != 7000 {
		t.Fatalf("agent derivation wrong: %+v", agent)
	}
	lan := topo.Lan("sandbox")
	if lan == nil || lan.Gateway != "10.10.20.1" || lan.VLAN != 20 || len(lan.Egress) != 3 || len(lan.Ingress) != 1 {
		t.Fatalf("lan derivation wrong: %+v", lan)
	}
	if got := lan.Egress[0].ID; got != "sandbox-eg-01" {
		t.Fatalf("rule id = %q", got)
	}
	if got := lan.Ingress[0].ID; got != "sandbox-in-01" {
		t.Fatalf("ingress rule id = %q", got)
	}
	// WAN overlay endpoint derivation.
	link := topo.WanLink("atlas-meridian")
	if link == nil || link.AIP != "100.64.0.9" || link.BIP != "100.64.0.10" || link.Status != "down" {
		t.Fatalf("wan derivation wrong: %+v", link)
	}
	// Rule order and notes.
	research := topo.Lan("research")
	if research == nil || research.Egress[0].Action != "allow" || research.Egress[0].From != "agent:scout" ||
		research.Egress[0].To != "tool:web.search" || research.Egress[0].Port != 443 ||
		research.Egress[0].Protocol != "tcp" || !research.Egress[0].Enabled {
		t.Fatalf("first research egress rule wrong: %+v", research.Egress[0])
	}
	if research.Egress[6].Action != "deny" || research.Egress[6].ID != "research-eg-07" {
		t.Fatalf("explicit deny rule wrong: %+v", research.Egress[6])
	}
}

func TestParseMinimalDefaults(t *testing.T) {
	src := `
site solo "Solo" {
  asn 65001
}
lan main {
  site solo
  vlan 5
  cidr 10.0.0.7/24
}
agent a {
  lan main
  ip 10.0.0.10
}
tool t.echo {
  lan main
  ip 10.0.0.20
  port 9000
}
wan nowhere "unused" {
  a solo
  b solo
}
`
	if _, err := manifest.Parse(src); err == nil || !strings.Contains(err.Error(), "a and b must be different sites") {
		t.Fatalf("expected same-site wan error, got %v", err)
	}
	src = strings.Split(src, "wan nowhere")[0]
	topo, err := manifest.Parse(src)
	if err != nil {
		t.Fatalf("minimal manifest: %v", err)
	}
	if topo.Sites[0].Domain != "solo.rodent" {
		t.Fatalf("default domain = %q", topo.Sites[0].Domain)
	}
	if topo.Lans[0].CIDR != "10.0.0.0/24" || topo.Lans[0].Gateway != "10.0.0.1" {
		t.Fatalf("lan normalization = %+v", topo.Lans[0])
	}
	if topo.Tools[0].Risk != "low" || topo.Tools[0].Reply == "" || topo.Agents[0].Port != 7000 {
		t.Fatalf("expected defaults were not applied: %+v / %+v", topo.Tools[0], topo.Agents[0])
	}
}

func TestParseErrorsHaveLineNumbers(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{"missing arrow", "agent a {\n  lan x -> y\n}\n", "line 2"},
		{"unknown property", "site s {\n  asn 1\n  bogus 3\n}\n", "line 3"},
		{"unterminated string", "site s {\n  domain \"oops\n}\n", "line 2"},
		{"unclosed block", "site s {\n  asn 1\n", "line 1"},
		{"bad rule action", "lane x {\n", "line 1"},
		{"rule note unquoted", "site s {\n asn 1\n}\nlan l {\n site s\n vlan 1\n cidr 10.0.0.0/24\n}\nagent a {\n lan l\n ip 10.0.0.5\n}\nfirewall l {\n egress {\n  allow any -> any tcp/80 hello\n }\n}\n", "line 15"},
		{"missing arrow in rule", "site s {\n asn 1\n}\nlan l {\n site s\n vlan 1\n cidr 10.0.0.0/24\n}\nfirewall l {\n egress {\n  allow any any tcp/80 \"note\"\n }\n}\n", "missing '->'"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := manifest.Parse(tc.src)
			if err == nil {
				t.Fatalf("expected error containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not contain %q", err, tc.want)
			}
		})
	}
}

func TestSemanticValidationErrors(t *testing.T) {
	base := `
site a "A" {
  asn 65001
}
site b "B" {
  asn 65002
}
lan l1 "L1" {
  site a
  vlan 10
  cidr 10.0.0.0/24
}
lan l2 "L2" {
  site a
  vlan 10
  cidr 10.0.0.0/24
}
`
	_, err := manifest.Parse(base)
	if err == nil {
		t.Fatal("expected vlan/cidr validation errors")
	}
	for _, want := range []string{"already uses vlan 10", "overlaps lan"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing %q", err, want)
		}
	}

	unknownSelector := `
site a "A" {
  asn 65001
}
lan l {
  site a
  vlan 10
  cidr 10.0.0.0/24
}
firewall l {
  egress {
    allow agent:ghost -> tool:nope tcp/80
  }
}
`
	_, err = manifest.Parse(unknownSelector)
	if err == nil || !strings.Contains(err.Error(), "unknown agent") || !strings.Contains(err.Error(), "unknown tool") {
		t.Fatalf("expected selector errors, got %v", err)
	}

	unknownFW := `
site a "A" {
  asn 65001
}
firewall ghost {
  egress {
    allow any -> any
  }
}
`
	_, err = manifest.Parse(unknownFW)
	if err == nil || !strings.Contains(err.Error(), "unknown lan") {
		t.Fatalf("expected unknown firewall lan error, got %v", err)
	}

	aliasErr := `
site a "A" {
  asn 65001
  alias search = nope
}
`
	_, err = manifest.Parse(aliasErr)
	if err == nil || !strings.Contains(err.Error(), "targets unknown") {
		t.Fatalf("expected alias target error, got %v", err)
	}

	hostIPConflict := `
site a "A" {
  asn 65001
}
lan l {
  site a
  vlan 10
  cidr 10.0.0.0/24
}
agent x {
  lan l
  ip 10.0.0.1
}
`
	_, err = manifest.Parse(hostIPConflict)
	if err == nil || !strings.Contains(err.Error(), "gateway") {
		t.Fatalf("expected gateway conflict error, got %v", err)
	}
}

func TestParseTerm(t *testing.T) {
	cases := []struct {
		in    string
		proto string
		port  int
		bad   bool
	}{
		{"tcp/443", "tcp", 443, false},
		{"TCP", "tcp", 0, false},
		{"udp/53", "udp", 53, false},
		{"tcp/any", "tcp", 0, false},
		{"any", "any", 0, false},
		{"*", "any", 0, false},
		{"icmp", "icmp", 0, false},
		{"sctp/1", "", 0, true},
		{"tcp/0", "", 0, true},
		{"tcp/70000", "", 0, true},
		{"tcp/ssh", "", 0, true},
	}
	for _, tc := range cases {
		p, port, err := manifest.ParseTerm(tc.in)
		if tc.bad {
			if err == nil {
				t.Errorf("ParseTerm(%q) expected error", tc.in)
			}
			continue
		}
		if err != nil || p != tc.proto || port != tc.port {
			t.Errorf("ParseTerm(%q) = (%q,%d,%v), want (%q,%d,nil)", tc.in, p, port, err, tc.proto, tc.port)
		}
	}
}
