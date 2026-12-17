package engine

import (
	"fmt"
	"net/netip"
	"sort"
	"strings"

	"github.com/crqch/rodent/internal/model"
)

// Route is one RIB entry. Connected routes are the site's own VLANs; peer
// routes are learned from active WAN links (one route per peer LAN).
type Route struct {
	Prefix   string `json:"prefix"`
	Kind     string `json:"kind"` // connected | peer
	Dev      string `json:"dev"`  // vlan<N> | wan:<link-id>
	LanID    string `json:"lan,omitempty"`
	NextHop  string `json:"next_hop,omitempty"`
	LinkID   string `json:"link_id,omitempty"`
	PeerSite string `json:"peer_site,omitempty"`
	PeerASN  int    `json:"peer_asn,omitempty"`
	ASPath   []int  `json:"as_path,omitempty"`
	Metric   int    `json:"metric"`
	bits     int
}

// BuildRIB computes a site edge router's routing table from the topology.
// Connected VLAN prefixes are always present; a peer site's prefixes appear
// only while the WAN link to that site is up.
func BuildRIB(t *model.Topology, siteID string) []Route {
	var routes []Route
	for i := range t.Lans {
		lan := &t.Lans[i]
		if lan.SiteID != siteID {
			continue
		}
		p, err := model.ParsePrefix(lan.CIDR)
		if err != nil {
			continue
		}
		routes = append(routes, Route{
			Prefix: p.String(), Kind: "connected", Dev: fmt.Sprintf("vlan%d", lan.VLAN),
			LanID: lan.ID, Metric: 0, bits: p.Bits(),
		})
	}
	for i := range t.WanLinks {
		l := &t.WanLinks[i]
		if l.ASiteID != siteID && l.BSiteID != siteID {
			continue
		}
		if l.Status != "up" {
			continue
		}
		peerID := l.PeerSite(siteID)
		peer := t.Site(peerID)
		if peer == nil {
			continue
		}
		_, peerIP := l.PeerIP(siteID)
		for j := range t.Lans {
			lan := &t.Lans[j]
			if lan.SiteID != peerID {
				continue
			}
			p, err := model.ParsePrefix(lan.CIDR)
			if err != nil {
				continue
			}
			routes = append(routes, Route{
				Prefix: p.String(), Kind: "peer", Dev: "wan:" + l.ID, LanID: lan.ID,
				NextHop: peerIP, LinkID: l.ID, PeerSite: peerID, PeerASN: peer.ASN,
				ASPath: []int{peer.ASN}, Metric: l.Cost, bits: p.Bits(),
			})
		}
	}
	sort.SliceStable(routes, func(i, j int) bool {
		a, b := routes[i], routes[j]
		ai, _ := model.ParsePrefix(a.Prefix)
		bi, _ := model.ParsePrefix(b.Prefix)
		av, bv := model.AddrUint32(ai.Addr()), model.AddrUint32(bi.Addr())
		if av != bv {
			return av < bv
		}
		if a.bits != b.bits {
			return a.bits > b.bits
		}
		if a.Kind != b.Kind {
			return a.Kind == "connected"
		}
		return a.Dev < b.Dev
	})
	return routes
}

// LookupRoute performs longest-prefix match. Ties prefer connected routes,
// then lower metric, then lexicographic device name.
func LookupRoute(routes []Route, dst netip.Addr) *Route {
	var best *Route
	var bestBits int
	for i := range routes {
		r := &routes[i]
		p, err := model.ParsePrefix(r.Prefix)
		if err != nil || !p.Contains(dst) {
			continue
		}
		bits := p.Bits()
		better := false
		if best == nil || bits > bestBits {
			better = true
		} else if bits == bestBits {
			if r.Kind == "connected" && best.Kind != "connected" {
				better = true
			} else if r.Kind == best.Kind {
				if r.Metric < best.Metric {
					better = true
				} else if r.Metric == best.Metric && r.Dev < best.Dev {
					better = true
				}
			}
		}
		if better {
			cp := *r
			best = &cp
			bestBits = bits
		}
	}
	return best
}

// WanChange reports the effects of toggling a WAN link.
type WanChange struct {
	Link           model.WanLink `json:"link"`
	Changed        bool          `json:"changed"`
	Status         string        `json:"status"`
	RoutesAffected int           `json:"routes_affected"`
	FlowsPurged    int           `json:"flows_purged"`
}

// SetWanStatus brings a link up or down. A transition installs or withdraws
// the peer site's routes; going down also purges conntrack flows that used the
// link, mirroring sessions breaking across a dead WAN circuit.
func (e *Engine) SetWanStatus(linkID, status string) (*WanChange, error) {
	status = strings.ToLower(strings.TrimSpace(status))
	if status != "up" && status != "down" {
		return nil, fmt.Errorf("wan status must be up or down")
	}
	link := e.State.Topology.ResolveWanLink(linkID)
	if link == nil {
		return nil, fmt.Errorf("unknown wan link %q (try: rodent wan show)", linkID)
	}
	ch := &WanChange{Link: *link, Status: status}
	if link.Status == status {
		return ch, nil
	}
	link.Status = status
	ch.Changed = true

	// Toggling the link installs/withdraws each endpoint's prefixes in the
	// other endpoint's RIB: count both directions.
	for i := range e.State.Topology.Lans {
		siteID := e.State.Topology.Lans[i].SiteID
		if siteID == link.ASiteID || siteID == link.BSiteID {
			ch.RoutesAffected++
		}
	}
	if status == "down" {
		kept := e.State.Runtime.Flows[:0]
		for _, f := range e.State.Runtime.Flows {
			if f.LinkID == link.ID {
				ch.FlowsPurged++
				continue
			}
			kept = append(kept, f)
		}
		e.State.Runtime.Flows = kept
	}
	ch.Link = *link

	code := "LINK_UP"
	verb := "installed"
	if status == "down" {
		code = "LINK_DOWN"
		verb = "withdrawn"
	}
	summary := fmt.Sprintf("wan %s (%s) is %s: %d routes %s", link.ID, link.Name, strings.ToUpper(status), ch.RoutesAffected, verb)
	if ch.FlowsPurged > 0 {
		summary += fmt.Sprintf(", %d flows purged", ch.FlowsPurged)
	}
	e.appendEvent(Event{Kind: "wan", Verdict: "info", Code: code, LinkID: link.ID, Summary: summary})
	return ch, nil
}
