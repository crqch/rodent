package playground

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/crqch/rodent/internal/engine"
)

// SiteView, LanView, AgentView, ToolView, WanLinkView, FlowView and EventView
// form the read-only observatory network snapshot.
type SiteView struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	ASN    int    `json:"asn"`
	Domain string `json:"domain"`
}

type LanView struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Site    string `json:"site"`
	VLAN    int    `json:"vlan"`
	CIDR    string `json:"cidr"`
	Gateway string `json:"gateway"`
	Note    string `json:"note,omitempty"`
}

type AgentView struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role string `json:"role,omitempty"`
	Lan  string `json:"lan"`
	Site string `json:"site"`
	IP   string `json:"ip"`
	FQDN string `json:"fqdn"`
}

type ToolView struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Lan         string `json:"lan"`
	Site        string `json:"site"`
	IP          string `json:"ip"`
	Port        int    `json:"port"`
	Protocol    string `json:"protocol"`
	Risk        string `json:"risk"`
	Description string `json:"description,omitempty"`
	FQDN        string `json:"fqdn"`
}

type WanLinkView struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	ASite       string `json:"a_site"`
	BSite       string `json:"b_site"`
	Status      string `json:"status"`
	AIP         string `json:"a_ip"`
	BIP         string `json:"b_ip"`
	OverlayCIDR string `json:"overlay_cidr"`
	Cost        int    `json:"cost"`
	Note        string `json:"note,omitempty"`
}

type FlowView struct {
	ID          string `json:"id"`
	State       string `json:"state"`
	Protocol    string `json:"protocol"`
	SrcAgent    string `json:"src_agent"`
	SrcIP       string `json:"src_ip"`
	SrcPort     int    `json:"src_port"`
	SrcLan      string `json:"src_lan"`
	DstID       string `json:"dst_id"`
	DstKind     string `json:"dst_kind"`
	DstIP       string `json:"dst_ip"`
	DstPort     int    `json:"dst_port"`
	DstLan      string `json:"dst_lan"`
	LinkID      string `json:"link_id,omitempty"`
	Path        string `json:"path"`
	EgressRule  string `json:"egress_rule,omitempty"`
	IngressRule string `json:"ingress_rule,omitempty"`
	Packets     int    `json:"packets"`
	BytesReq    int    `json:"bytes_req"`
	BytesResp   int    `json:"bytes_resp"`
	ExpiresAt   string `json:"expires_at,omitempty"`
}

type EventView struct {
	ID      uint64 `json:"id"`
	Time    string `json:"time"`
	Kind    string `json:"kind"`
	Verdict string `json:"verdict"`
	Code    string `json:"code"`
	Summary string `json:"summary"`
	FlowID  string `json:"flow_id,omitempty"`
	AgentID string `json:"agent_id,omitempty"`
	Target  string `json:"target,omitempty"`
	RuleID  string `json:"rule_id,omitempty"`
	LinkID  string `json:"link_id,omitempty"`
}

type CountsView struct {
	Sites    int `json:"sites"`
	Lans     int `json:"lans"`
	Agents   int `json:"agents"`
	Tools    int `json:"tools"`
	WanLinks int `json:"wan_links"`
	WanUp    int `json:"wan_up"`
	Flows    int `json:"flows"`
	Events   int `json:"events"`
}

// StateView is the browser-safe read-only network observatory snapshot.
type StateView struct {
	Initialized  bool          `json:"initialized"`
	AppliedAt    string        `json:"applied_at,omitempty"`
	ManifestName string        `json:"manifest_name,omitempty"`
	Sites        []SiteView    `json:"sites"`
	Lans         []LanView     `json:"lans"`
	Agents       []AgentView   `json:"agents"`
	Tools        []ToolView    `json:"tools"`
	WanLinks     []WanLinkView `json:"wan_links"`
	Flows        []FlowView    `json:"flows"`
	Events       []EventView   `json:"events"`
	Counts       CountsView    `json:"counts"`
	Error        string        `json:"error,omitempty"`
}

// ReachTarget is one dry-run probe result.
type ReachTarget struct {
	Target      string `json:"target"`
	Kind        string `json:"kind"`
	Lan         string `json:"lan"`
	Site        string `json:"site"`
	FQDN        string `json:"fqdn"`
	Verdict     string `json:"verdict"`
	Code        string `json:"code"`
	EgressRule  string `json:"egress_rule,omitempty"`
	IngressRule string `json:"ingress_rule,omitempty"`
	LinkID      string `json:"link_id,omitempty"`
}

// ReachAgent is the matrix of one agent's reachable targets.
type ReachAgent struct {
	Agent     string        `json:"agent"`
	Name      string        `json:"name"`
	Site      string        `json:"site"`
	Lan       string        `json:"lan"`
	Reachable int           `json:"reachable"`
	Total     int           `json:"total"`
	Targets   []ReachTarget `json:"targets"`
}

// ReachView is the dry-run reachability response.
type ReachView struct {
	GeneratedAt string       `json:"generated_at"`
	Agents      []ReachAgent `json:"agents"`
}

type stateReadError struct {
	message string
}

func (e *stateReadError) Error() string { return e.message }

// readStateView loads the state file without taking the state lock. State
// writes are atomic renames, so readers see either the old or new full file.
func (s *Server) readState() (*engine.State, error) {
	data, err := os.ReadFile(s.statePathAbs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, &stateReadError{message: fmt.Sprintf("state is not initialized: %s was not found; run: rodent reset", s.statePath)}
		}
		return nil, &stateReadError{message: fmt.Sprintf("read state file %s: %v", s.statePath, err)}
	}
	var st engine.State
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, &stateReadError{message: fmt.Sprintf("state file %s is not valid JSON (%v); run: rodent reset", s.statePath, err)}
	}
	if st.Version != engine.StateVersion {
		return nil, &stateReadError{message: fmt.Sprintf("state file %s has unsupported version %d (expected %d); run: rodent reset", s.statePath, st.Version, engine.StateVersion)}
	}
	return &st, nil
}

func (s *Server) writeStateError(w http.ResponseWriter, err error) {
	var sre *stateReadError
	if errors.As(err, &sre) {
		writeAPIError(w, http.StatusServiceUnavailable, "state_unavailable", sre.message)
		return
	}
	writeAPIError(w, http.StatusInternalServerError, "internal_error", "could not load state: "+err.Error())
}

func (s *Server) handleState(w http.ResponseWriter, _ *http.Request) {
	st, err := s.readState()
	if err != nil {
		s.writeStateError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, buildStateView(st, s.now().UTC()))
}

func buildStateView(st *engine.State, now time.Time) StateView {
	topo := &st.Topology
	view := StateView{
		Initialized:  true,
		ManifestName: st.ManifestName,
		Sites:        make([]SiteView, 0, len(topo.Sites)),
		Lans:         make([]LanView, 0, len(topo.Lans)),
		Agents:       make([]AgentView, 0, len(topo.Agents)),
		Tools:        make([]ToolView, 0, len(topo.Tools)),
		WanLinks:     make([]WanLinkView, 0, len(topo.WanLinks)),
		Flows:        make([]FlowView, 0, len(st.Runtime.Flows)),
		Events:       make([]EventView, 0, len(st.Runtime.Events)),
	}
	if !st.AppliedAt.IsZero() {
		view.AppliedAt = st.AppliedAt.UTC().Format(time.RFC3339Nano)
	}
	for i := range topo.Sites {
		site := &topo.Sites[i]
		view.Sites = append(view.Sites, SiteView{ID: site.ID, Name: site.Name, ASN: site.ASN, Domain: site.Domain})
	}
	for i := range topo.Lans {
		lan := &topo.Lans[i]
		view.Lans = append(view.Lans, LanView{
			ID: lan.ID, Name: lan.Name, Site: lan.SiteID, VLAN: lan.VLAN,
			CIDR: lan.CIDR, Gateway: lan.Gateway, Note: lan.Note,
		})
	}
	for i := range topo.Agents {
		ag := &topo.Agents[i]
		lan := topo.Lan(ag.LanID)
		lanID, siteID := ag.LanID, ""
		if lan != nil {
			lanID, siteID = lan.ID, lan.SiteID
		}
		view.Agents = append(view.Agents, AgentView{
			ID: ag.ID, Name: ag.Name, Role: ag.Role, Lan: lanID, Site: siteID, IP: ag.IP, FQDN: ag.FQDN,
		})
	}
	for i := range topo.Tools {
		tool := &topo.Tools[i]
		lan := topo.Lan(tool.LanID)
		lanID, siteID := tool.LanID, ""
		if lan != nil {
			lanID, siteID = lan.ID, lan.SiteID
		}
		view.Tools = append(view.Tools, ToolView{
			ID: tool.ID, Name: tool.Name, Lan: lanID, Site: siteID, IP: tool.IP,
			Port: tool.Port, Protocol: tool.Protocol, Risk: tool.Risk,
			Description: tool.Description, FQDN: tool.FQDN,
		})
	}
	for i := range topo.WanLinks {
		link := &topo.WanLinks[i]
		view.WanLinks = append(view.WanLinks, WanLinkView{
			ID: link.ID, Name: link.Name, ASite: link.ASiteID, BSite: link.BSiteID,
			Status: link.Status, AIP: link.AIP, BIP: link.BIP,
			OverlayCIDR: link.OverlayCIDR, Cost: link.Cost, Note: link.Note,
		})
		if link.Status == "up" {
			view.Counts.WanUp++
		}
	}
	for i := range st.Runtime.Flows {
		flow := &st.Runtime.Flows[i]
		if !flow.ExpiresAt.IsZero() && !flow.ExpiresAt.After(now) {
			continue
		}
		fv := FlowView{
			ID: flow.ID, State: flow.State, Protocol: flow.Protocol,
			SrcAgent: flow.SrcAgentID, SrcIP: flow.SrcIP, SrcPort: flow.SrcPort, SrcLan: flow.SrcLanID,
			DstID: flow.DstID, DstKind: flow.DstKind, DstIP: flow.DstIP, DstPort: flow.DstPort, DstLan: flow.DstLanID,
			LinkID: flow.LinkID, Path: flow.Path, EgressRule: flow.EgressRule, IngressRule: flow.IngressRule,
			Packets: flow.Packets, BytesReq: flow.BytesReq, BytesResp: flow.BytesResp,
		}
		if !flow.ExpiresAt.IsZero() {
			fv.ExpiresAt = flow.ExpiresAt.UTC().Format(time.RFC3339Nano)
		}
		view.Flows = append(view.Flows, fv)
	}
	for i := range st.Runtime.Events {
		ev := &st.Runtime.Events[i]
		evView := EventView{
			ID: ev.ID, Kind: ev.Kind, Verdict: ev.Verdict, Code: ev.Code, Summary: ev.Summary,
			FlowID: ev.FlowID, AgentID: ev.AgentID, Target: ev.Target, RuleID: ev.RuleID, LinkID: ev.LinkID,
		}
		if !ev.Time.IsZero() {
			evView.Time = ev.Time.UTC().Format(time.RFC3339Nano)
		}
		view.Events = append(view.Events, evView)
	}
	view.Counts.Sites = len(view.Sites)
	view.Counts.Lans = len(view.Lans)
	view.Counts.Agents = len(view.Agents)
	view.Counts.Tools = len(view.Tools)
	view.Counts.WanLinks = len(view.WanLinks)
	view.Counts.Flows = len(view.Flows)
	view.Counts.Events = len(view.Events)
	return view
}

type reachTargetRef struct {
	kind, id, fqdn, lan, site string
}

func (s *Server) handleReach(w http.ResponseWriter, _ *http.Request) {
	st, err := s.readState()
	if err != nil {
		s.writeStateError(w, err)
		return
	}
	view, err := buildReachView(st, s.now())
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "internal_error", "could not compute reachability: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// buildReachView dry-runs every agent against every tool and other agent on a
// private state clone with the same payload the CLI's `rodent reach` uses.
func buildReachView(st *engine.State, now time.Time) (ReachView, error) {
	topo := &st.Topology
	cloneState, err := st.Clone()
	if err != nil {
		return ReachView{}, fmt.Errorf("clone state: %w", err)
	}
	work := engine.New(cloneState)
	work.Now = func() time.Time { return now }

	var targets []reachTargetRef
	for i := range topo.Tools {
		tool := &topo.Tools[i]
		lan := topo.Lan(tool.LanID)
		if lan == nil {
			continue
		}
		targets = append(targets, reachTargetRef{kind: "tool", id: tool.ID, fqdn: tool.FQDN, lan: lan.ID, site: lan.SiteID})
	}
	for i := range topo.Agents {
		ag := &topo.Agents[i]
		lan := topo.Lan(ag.LanID)
		if lan == nil {
			continue
		}
		targets = append(targets, reachTargetRef{kind: "agent", id: ag.ID, fqdn: ag.FQDN, lan: lan.ID, site: lan.SiteID})
	}

	view := ReachView{
		GeneratedAt: now.UTC().Format(time.RFC3339Nano),
		Agents:      make([]ReachAgent, 0, len(topo.Agents)),
	}
	for i := range topo.Agents {
		ag := &topo.Agents[i]
		lan := topo.Lan(ag.LanID)
		if lan == nil {
			continue
		}
		ra := ReachAgent{
			Agent: ag.ID, Name: ag.Name, Site: lan.SiteID, Lan: lan.ID,
			Targets: make([]ReachTarget, 0, len(targets)),
		}
		for _, tg := range targets {
			if tg.kind == "agent" && tg.id == ag.ID {
				continue
			}
			tr, terr := work.Trace(ag.ID, tg.fqdn, engine.TraceOptions{Payload: "reachability probe"})
			if terr != nil {
				return ReachView{}, fmt.Errorf("probe %s → %s: %w", ag.ID, tg.fqdn, terr)
			}
			rt := ReachTarget{
				Target: tg.id, Kind: tg.kind, Lan: tg.lan, Site: tg.site, FQDN: tg.fqdn,
				Verdict: tr.Verdict, Code: tr.Code,
				EgressRule: tr.EgressRuleID, IngressRule: tr.IngressRuleID, LinkID: tr.LinkID,
			}
			ra.Targets = append(ra.Targets, rt)
			ra.Total++
			if tr.Verdict == "delivered" {
				ra.Reachable++
			}
		}
		view.Agents = append(view.Agents, ra)
	}
	return view, nil
}
