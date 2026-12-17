// Package engine is rodent's userspace network emulator: stateful firewall
// evaluation, VLAN switching with FDB learning, ARP learning, longest-prefix
// routing over WAN peerings, a TTL-decrementing forwarding path, stateful
// conntrack, and a split-horizon DNS resolver with search domains and CNAMEs.
package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/crqch/rodent/internal/model"
)

const (
	StateVersion   = 1
	MaxEvents      = 500
	MaxFlows       = 200
	FlowTimeout    = 5 * time.Minute
	DNSTTL         = 60 * time.Second
	PendingTimeout = 10 * time.Minute
	MaxPending     = 128
)

type State struct {
	Version      int            `json:"version"`
	ManifestName string         `json:"manifest_name"`
	ManifestText string         `json:"manifest_text"`
	AppliedAt    time.Time      `json:"applied_at"`
	Topology     model.Topology `json:"topology"`
	Runtime      Runtime        `json:"runtime"`
}

type Runtime struct {
	NextFlowID  uint64                   `json:"next_flow_id"`
	NextEventID uint64                   `json:"next_event_id"`
	FDB         []FDBEntry               `json:"fdb"`
	ARP         []ARPEntry               `json:"arp"`
	Flows       []Flow                   `json:"flows"`
	Events      []Event                  `json:"events"`
	DNSCache    map[string]DNSCacheEntry `json:"dns_cache"`
	LinkStats   map[string]LinkStats     `json:"link_stats"`
	Pending     []PendingFlow            `json:"pending,omitempty"`
}

type FDBEntry struct {
	SiteID    string    `json:"site"`
	VLAN      int       `json:"vlan"`
	MAC       string    `json:"mac"`
	Port      string    `json:"port"`   // host id or "trunk"
	Device    string    `json:"device"` // host id, or "edge-<site>"
	Frames    int       `json:"frames"`
	UpdatedAt time.Time `json:"updated_at"`
}

type ARPEntry struct {
	Device    string    `json:"device"` // host id, or "edge-<site>"
	LanID     string    `json:"lan"`
	IP        string    `json:"ip"`
	MAC       string    `json:"mac"`
	LearnedAt time.Time `json:"learned_at"`
}

type Flow struct {
	ID          string    `json:"id"`
	State       string    `json:"state"` // ESTABLISHED
	Protocol    string    `json:"protocol"`
	SrcAgentID  string    `json:"src_agent"`
	SrcName     string    `json:"src_name"`
	SrcFQDN     string    `json:"src_fqdn"`
	SrcIP       string    `json:"src_ip"`
	SrcPort     int       `json:"src_port"`
	SrcLanID    string    `json:"src_lan"`
	SrcSiteID   string    `json:"src_site"`
	DstKind     string    `json:"dst_kind"`
	DstID       string    `json:"dst_id"`
	DstName     string    `json:"dst_name"`
	DstFQDN     string    `json:"dst_fqdn"`
	DstIP       string    `json:"dst_ip"`
	DstPort     int       `json:"dst_port"`
	DstLanID    string    `json:"dst_lan"`
	DstSiteID   string    `json:"dst_site"`
	DNSName     string    `json:"dns_name"`
	LinkID      string    `json:"link_id,omitempty"`
	Path        string    `json:"path"`
	EgressRule  string    `json:"egress_rule,omitempty"`
	IngressRule string    `json:"ingress_rule,omitempty"`
	Packets     int       `json:"packets"`
	BytesReq    int       `json:"bytes_req"`
	BytesResp   int       `json:"bytes_resp"`
	Seq         uint32    `json:"seq"`
	CreatedAt   time.Time `json:"created_at"`
	LastSeenAt  time.Time `json:"last_seen_at"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// PendingFlow is an authorized flow awaiting completion. It carries value
// copies of everything needed to finish delivery after a state reload.
type PendingFlow struct {
	FlowID     string     `json:"flow_id"`
	ExpiresAt  time.Time  `json:"expires_at"`
	Trace      *Trace     `json:"trace"`
	SrcHost    model.Host `json:"src_host"`
	SrcLan     model.Lan  `json:"src_lan"`
	SrcSite    model.Site `json:"src_site"`
	DstHost    model.Host `json:"dst_host"`
	DstLan     model.Lan  `json:"dst_lan"`
	DstSite    model.Site `json:"dst_site"`
	Protocol   string     `json:"protocol"`
	DstPort    int        `json:"dst_port"`
	Seq        uint32     `json:"seq"`
	SynWireLen int        `json:"syn_wire_len"`
	TTLCur     int        `json:"ttl_cur"`
	CrossedWAN bool       `json:"crossed_wan,omitempty"`
	Path       string     `json:"path,omitempty"`
	LinkID     string     `json:"link_id,omitempty"`
}

type Event struct {
	ID      uint64    `json:"id"`
	Time    time.Time `json:"time"`
	Kind    string    `json:"kind"`    // flow | dns | fw | wan | policy
	Verdict string    `json:"verdict"` // delivered | blocked | resolved | failed | info
	Code    string    `json:"code"`
	Summary string    `json:"summary"`
	FlowID  string    `json:"flow_id,omitempty"`
	AgentID string    `json:"agent_id,omitempty"`
	Target  string    `json:"target,omitempty"`
	RuleID  string    `json:"rule_id,omitempty"`
	LinkID  string    `json:"link_id,omitempty"`
}

type DNSCacheEntry struct {
	FQDN      string    `json:"fqdn"`
	Canonical string    `json:"canonical"`
	IP        string    `json:"ip"`
	Zone      string    `json:"zone"`
	CNAMEs    []string  `json:"cnames,omitempty"`
	TTL       int       `json:"ttl"`
	ExpiresAt time.Time `json:"expires_at"`
}

type LinkStats struct {
	Flows   int `json:"flows"`
	Packets int `json:"packets"`
	Bytes   int `json:"bytes"`
}

// NewState creates a runtime state from a validated topology and the manifest
// snapshot it came from.
func NewState(topo model.Topology, manifestName, manifestText string, now time.Time) *State {
	return &State{
		Version:      StateVersion,
		ManifestName: manifestName,
		ManifestText: manifestText,
		AppliedAt:    now.UTC(),
		Topology:     topo,
		Runtime: Runtime{
			NextFlowID:  1,
			NextEventID: 1,
			FDB:         []FDBEntry{},
			ARP:         []ARPEntry{},
			Flows:       []Flow{},
			Events:      []Event{},
			DNSCache:    map[string]DNSCacheEntry{},
			LinkStats:   map[string]LinkStats{},
			Pending:     []PendingFlow{},
		},
	}
}

// Clone deep-copies a state, typically for --dry-run simulations.
func (s *State) Clone() (*State, error) {
	b, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	var out State
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	out.ensureMaps()
	return &out, nil
}

func (s *State) ensureMaps() {
	if s.Runtime.DNSCache == nil {
		s.Runtime.DNSCache = map[string]DNSCacheEntry{}
	}
	if s.Runtime.LinkStats == nil {
		s.Runtime.LinkStats = map[string]LinkStats{}
	}
	if s.Runtime.FDB == nil {
		s.Runtime.FDB = []FDBEntry{}
	}
	if s.Runtime.ARP == nil {
		s.Runtime.ARP = []ARPEntry{}
	}
	if s.Runtime.Flows == nil {
		s.Runtime.Flows = []Flow{}
	}
	if s.Runtime.Events == nil {
		s.Runtime.Events = []Event{}
	}
	if s.Runtime.Pending == nil {
		s.Runtime.Pending = []PendingFlow{}
	}
	if s.Runtime.NextFlowID == 0 {
		s.Runtime.NextFlowID = 1
	}
	if s.Runtime.NextEventID == 0 {
		s.Runtime.NextEventID = 1
	}
}

// Engine binds a state to a clock.
type Engine struct {
	State *State
	Now   func() time.Time
}

func New(state *State) *Engine {
	state.ensureMaps()
	return &Engine{State: state, Now: time.Now}
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now().UTC()
	}
	return time.Now().UTC()
}

// Prune drops expired flows, DNS cache entries, and pending authorizations.
func (e *Engine) Prune() {
	now := e.now()
	flows := e.State.Runtime.Flows[:0]
	for _, f := range e.State.Runtime.Flows {
		if f.ExpiresAt.After(now) {
			flows = append(flows, f)
		}
	}
	e.State.Runtime.Flows = flows
	for k, v := range e.State.Runtime.DNSCache {
		if !v.ExpiresAt.After(now) {
			delete(e.State.Runtime.DNSCache, k)
		}
	}
	pending := e.State.Runtime.Pending[:0]
	for _, p := range e.State.Runtime.Pending {
		if p.ExpiresAt.After(now) {
			pending = append(pending, p)
		}
	}
	e.State.Runtime.Pending = pending
}

func (e *Engine) appendEvent(ev Event) Event {
	ev.ID = e.State.Runtime.NextEventID
	e.State.Runtime.NextEventID++
	if ev.Time.IsZero() {
		ev.Time = e.now()
	}
	ev.Time = ev.Time.UTC()
	e.State.Runtime.Events = append(e.State.Runtime.Events, ev)
	if len(e.State.Runtime.Events) > MaxEvents {
		e.State.Runtime.Events = append([]Event(nil), e.State.Runtime.Events[len(e.State.Runtime.Events)-MaxEvents:]...)
	}
	return ev
}

// LookupFlow returns a flow by ID.
func (e *Engine) LookupFlow(id string) *Flow {
	for i := range e.State.Runtime.Flows {
		if e.State.Runtime.Flows[i].ID == id {
			return &e.State.Runtime.Flows[i]
		}
	}
	return nil
}

// SiteEdgeName is the conventional name of a site's edge router.
func SiteEdgeName(site *model.Site) string { return "edge-" + site.ID }

// SiteSwitchName is the conventional name of a site's virtual switch.
func SiteSwitchName(site *model.Site) string { return "sw-" + site.ID }

func (e *Engine) siteByID(id string) *model.Site { return e.State.Topology.Site(id) }

func (e *Engine) siteForLan(lan *model.Lan) *model.Site { return e.State.Topology.Site(lan.SiteID) }

// ErrNoSuchAgent is returned when a trace source cannot be resolved.
var ErrNoSuchAgent = errors.New("unknown agent")

// ResolveAgent resolves a CLI-style agent reference and wraps the error.
func (e *Engine) ResolveAgent(ref string) (*model.Agent, error) {
	a := e.State.Topology.ResolveAgent(ref)
	if a == nil {
		return nil, fmt.Errorf("%w %q (try: rodent map)", ErrNoSuchAgent, ref)
	}
	return a, nil
}
