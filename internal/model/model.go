// Package model contains the topology types shared by the manifest compiler,
// the emulator core, and the CLI.
package model

import (
	"fmt"
	"net/netip"
	"strings"
)

// Topology is the declarative network configuration loaded from a manifest.
type Topology struct {
	Sites    []Site    `json:"sites"`
	Lans     []Lan     `json:"lans"`
	Agents   []Agent   `json:"agents"`
	Tools    []Tool    `json:"tools"`
	WanLinks []WanLink `json:"wan_links"`
}

// Site is an autonomous system: one edge router, one virtual switch, one DNS zone.
type Site struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	ASN     int     `json:"asn"`
	Domain  string  `json:"domain"`
	Aliases []Alias `json:"aliases,omitempty"`
}

// Alias is a zone-local CNAME, e.g. "search" -> "web.search".
type Alias struct {
	Name   string `json:"name"`
	Target string `json:"target"`
}

// Lan is a VLAN-backed broadcast domain and its firewall policy.
type Lan struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	SiteID  string `json:"site"`
	VLAN    int    `json:"vlan"`
	CIDR    string `json:"cidr"`
	Gateway string `json:"gateway"`
	Note    string `json:"note,omitempty"`
	Egress  []Rule `json:"egress"`
	Ingress []Rule `json:"ingress"`
}

// Rule is one ordered, first-match firewall rule. Port 0 and Protocol "any"
// mean "any". The implicit final rule of every chain is default deny.
type Rule struct {
	ID       string `json:"id"`
	Action   string `json:"action"`   // allow | deny
	From     string `json:"from"`     // selector
	To       string `json:"to"`       // selector
	Protocol string `json:"protocol"` // any | tcp | udp | icmp
	Port     int    `json:"port"`     // 0 = any
	Note     string `json:"note,omitempty"`
	Enabled  bool   `json:"enabled"`
	Hits     int    `json:"hits"`
}

// Agent is an autonomous host that can originate and receive flows.
type Agent struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Role  string `json:"role,omitempty"`
	LanID string `json:"lan"`
	IP    string `json:"ip"`
	MAC   string `json:"mac"`
	FQDN  string `json:"fqdn"`
	Port  int    `json:"port"` // inbox / agent-to-agent port
}

// Tool is a network service that implements a capability.
type Tool struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	LanID       string `json:"lan"`
	IP          string `json:"ip"`
	MAC         string `json:"mac"`
	FQDN        string `json:"fqdn"`
	Port        int    `json:"port"`
	Protocol    string `json:"protocol"`
	Risk        string `json:"risk"`
	Description string `json:"description,omitempty"`
	Reply       string `json:"reply"`
}

// WanLink is a bilateral point-to-point peering between two sites.
type WanLink struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	ASiteID     string `json:"a_site"`
	BSiteID     string `json:"b_site"`
	OverlayCIDR string `json:"overlay_cidr"`
	AIP         string `json:"a_ip"`
	BIP         string `json:"b_ip"`
	Status      string `json:"status"` // up | down
	Cost        int    `json:"cost"`
	Note        string `json:"note,omitempty"`
}

func (t *Topology) Site(id string) *Site {
	for i := range t.Sites {
		if t.Sites[i].ID == id {
			return &t.Sites[i]
		}
	}
	return nil
}

func (t *Topology) Lan(id string) *Lan {
	for i := range t.Lans {
		if t.Lans[i].ID == id {
			return &t.Lans[i]
		}
	}
	return nil
}

func (t *Topology) Agent(id string) *Agent {
	for i := range t.Agents {
		if t.Agents[i].ID == id {
			return &t.Agents[i]
		}
	}
	return nil
}

func (t *Topology) Tool(id string) *Tool {
	for i := range t.Tools {
		if t.Tools[i].ID == id {
			return &t.Tools[i]
		}
	}
	return nil
}

func (t *Topology) WanLink(id string) *WanLink {
	for i := range t.WanLinks {
		if t.WanLinks[i].ID == id {
			return &t.WanLinks[i]
		}
	}
	return nil
}

// ResolveWanLink finds a link by ID or by its display name.
func (t *Topology) ResolveWanLink(ref string) *WanLink {
	ref = strings.ToLower(strings.TrimSpace(ref))
	for i := range t.WanLinks {
		l := &t.WanLinks[i]
		if l.ID == ref || strings.ToLower(l.Name) == ref {
			return l
		}
	}
	return nil
}

// ResolveAgent finds an agent by ID, FQDN, or display name (case-insensitive).
func (t *Topology) ResolveAgent(ref string) *Agent {
	ref = strings.ToLower(strings.TrimSpace(ref))
	for i := range t.Agents {
		a := &t.Agents[i]
		if a.ID == ref || a.FQDN == ref || strings.ToLower(a.Name) == ref {
			return a
		}
	}
	return nil
}

// ResolveTool finds a tool by ID or FQDN.
func (t *Topology) ResolveTool(ref string) *Tool {
	ref = strings.ToLower(strings.TrimSpace(ref))
	for i := range t.Tools {
		tool := &t.Tools[i]
		if tool.ID == ref || tool.FQDN == ref {
			return tool
		}
	}
	return nil
}

// ResolveAgentHost maps an agent to its router-facing endpoint description.
func (t *Topology) LanOfAgent(a *Agent) *Lan  { return t.Lan(a.LanID) }
func (t *Topology) LanOfTool(tool *Tool) *Lan { return t.Lan(tool.LanID) }

// SiteOfLan returns the site that owns a LAN.
func (t *Topology) SiteOfLan(lan *Lan) *Site { return t.Site(lan.SiteID) }

// SiteOfHost returns the site of the LAN a host lives on.
func (t *Topology) SiteOfHost(lanID string) *Site {
	lan := t.Lan(lanID)
	if lan == nil {
		return nil
	}
	return t.Site(lan.SiteID)
}

// LinkBetween returns the WAN link between two sites, regardless of status.
func (t *Topology) LinkBetween(a, b string) *WanLink {
	for i := range t.WanLinks {
		l := &t.WanLinks[i]
		if (l.ASiteID == a && l.BSiteID == b) || (l.ASiteID == b && l.BSiteID == a) {
			return l
		}
	}
	return nil
}

// PeerIP returns the overlay IP of the far end of a link from the perspective
// of siteID, plus the local overlay IP.
func (l *WanLink) PeerIP(siteID string) (local, peer string) {
	if l.ASiteID == siteID {
		return l.AIP, l.BIP
	}
	return l.BIP, l.AIP
}

// PeerSite returns the other site on a link.
func (l *WanLink) PeerSite(siteID string) string {
	if l.ASiteID == siteID {
		return l.BSiteID
	}
	return l.ASiteID
}

// FindRule locates a rule by ID across all LANs and both chains.
func (t *Topology) FindRule(id string) (*Lan, string, int, *Rule) {
	for i := range t.Lans {
		lan := &t.Lans[i]
		for j := range lan.Egress {
			if lan.Egress[j].ID == id {
				return lan, "egress", j, &lan.Egress[j]
			}
		}
		for j := range lan.Ingress {
			if lan.Ingress[j].ID == id {
				return lan, "ingress", j, &lan.Ingress[j]
			}
		}
	}
	return nil, "", -1, nil
}

// Chain returns a pointer to the rule slice for a LAN chain ("egress" or "ingress").
func (lan *Lan) Chain(chain string) *[]Rule {
	if chain == "ingress" {
		return &lan.Ingress
	}
	return &lan.Egress
}

// RuleSummary renders the compact match clause of a rule.
func RuleSummary(r Rule) string {
	proto := r.Protocol
	if proto == "" {
		proto = "any"
	}
	term := proto
	if r.Port != 0 {
		term = fmt.Sprintf("%s/%d", proto, r.Port)
	}
	return fmt.Sprintf("%s → %s %s", r.From, r.To, term)
}

// Host is the uniform view of an agent or tool used by firewall matching and
// address resolution.
type Host struct {
	Kind     string // agent | tool
	ID       string
	Name     string
	FQDN     string
	IP       string
	MAC      string
	Port     int
	Protocol string
	LanID    string
	SiteID   string
	LanVLAN  int
	Gateway  string
	Role     string
	Risk     string
}

// Addr returns the host IP as a netip.Addr.
func (h *Host) Addr() netip.Addr {
	a, _ := netip.ParseAddr(h.IP)
	return a
}

// AgentHost builds a Host view for an agent.
func (t *Topology) AgentHost(a *Agent) *Host {
	lan := t.Lan(a.LanID)
	site := t.Site(lan.SiteID)
	return &Host{
		Kind: "agent", ID: a.ID, Name: a.Name, FQDN: a.FQDN, IP: a.IP, MAC: a.MAC,
		Port: a.Port, Protocol: "tcp", LanID: lan.ID, SiteID: site.ID,
		LanVLAN: lan.VLAN, Gateway: lan.Gateway, Role: a.Role,
	}
}

// ToolHost builds a Host view for a tool.
func (t *Topology) ToolHost(tool *Tool) *Host {
	lan := t.Lan(tool.LanID)
	site := t.Site(lan.SiteID)
	return &Host{
		Kind: "tool", ID: tool.ID, Name: tool.Name, FQDN: tool.FQDN, IP: tool.IP, MAC: tool.MAC,
		Port: tool.Port, Protocol: tool.Protocol, LanID: lan.ID, SiteID: site.ID,
		LanVLAN: lan.VLAN, Gateway: lan.Gateway, Risk: tool.Risk,
	}
}

// Hosts returns every agent and tool as a uniform Host list.
func (t *Topology) Hosts() []*Host {
	out := make([]*Host, 0, len(t.Agents)+len(t.Tools))
	for i := range t.Agents {
		out = append(out, t.AgentHost(&t.Agents[i]))
	}
	for i := range t.Tools {
		out = append(out, t.ToolHost(&t.Tools[i]))
	}
	return out
}
