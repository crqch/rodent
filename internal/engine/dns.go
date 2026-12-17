package engine

import (
	"fmt"
	"strings"

	"github.com/crqch/rodent/internal/model"
)

// DNSAnswer is the structured result of an emulated resolver lookup.
type DNSAnswer struct {
	Query      string   `json:"query"`
	FQDN       string   `json:"fqdn"`
	Canonical  string   `json:"canonical,omitempty"`
	Type       string   `json:"type"`
	IP         string   `json:"ip,omitempty"`
	Zone       string   `json:"zone,omitempty"`
	SiteID     string   `json:"site,omitempty"`
	RCode      string   `json:"rcode"` // NOERROR | NXDOMAIN | SERVFAIL
	Literal    bool     `json:"literal,omitempty"`
	CNAMEs     []string `json:"cnames,omitempty"`
	Attempts   []string `json:"attempts,omitempty"`
	Cached     bool     `json:"cached,omitempty"`
	TTL        int      `json:"ttl,omitempty"`
	Remote     bool     `json:"remote,omitempty"`
	ViaLink    string   `json:"via_link,omitempty"`
	ViaStatus  string   `json:"via_status,omitempty"`
	Resolver   string   `json:"resolver,omitempty"`
	SourceSite string   `json:"source_site,omitempty"`
	Detail     string   `json:"detail,omitempty"`
}

const dnsSearchDots = 2 // ndots=2: names with fewer than two dots try the search domain first

func (e *Engine) resolverAddr(srcLan *model.Lan) string {
	return srcLan.Gateway + ":53"
}

// resolveName implements the split-horizon resolver: search-domain
// qualification (ndots=2), authoritative zone data for every site, zone-local
// CNAME aliases, a 60 second positive cache, and NXDOMAIN errors.
//
// The resolver knows about remote zones even when a WAN link is down; the
// forward path still has to find an active route, so WAN failures surface as
// routing errors rather than DNS errors.
func (e *Engine) resolveName(src *model.Agent, name string) (*DNSAnswer, error) {
	topo := &e.State.Topology
	srcLan := topo.Lan(src.LanID)
	srcSite := topo.Site(srcLan.SiteID)
	resolver := e.resolverAddr(srcLan)

	raw := strings.TrimSpace(name)
	if raw == "" {
		return nil, fmt.Errorf("empty DNS name")
	}
	lower := strings.ToLower(raw)
	if ip, err := model.ParseIPv4(lower); err == nil {
		return &DNSAnswer{
			Query: raw, FQDN: ip.String(), Canonical: ip.String(), Type: "A", IP: ip.String(),
			RCode: "NOERROR", Literal: true, Resolver: resolver, SourceSite: srcSite.ID,
			Detail: "IPv4 address, no DNS query",
		}, nil
	}
	trailingDot := strings.HasSuffix(lower, ".")
	base := strings.TrimSuffix(lower, ".")

	if trailingDot || strings.Count(base, ".") >= dnsSearchDots {
		ans := e.resolveAbsolute(base, srcSite, srcLan, resolver)
		ans.Query = raw
		ans.Attempts = []string{base}
		return ans, nil
	}

	qualified := base + "." + srcSite.Domain
	ans := e.resolveAbsolute(qualified, srcSite, srcLan, resolver)
	ans.Query = raw
	ans.Attempts = []string{qualified}
	if ans.RCode == "NOERROR" {
		return ans, nil
	}
	// A relative multi-label name that misses its local zone may be absolute.
	if strings.Contains(base, ".") {
		abs := e.resolveAbsolute(base, srcSite, srcLan, resolver)
		abs.Query = raw
		abs.Attempts = []string{qualified, base}
		// Report the absolute attempt as the final result, preserving both
		// attempts for the trace.
		return abs, nil
	}
	return ans, nil
}

func (e *Engine) resolveAbsolute(fqdn string, srcSite *model.Site, srcLan *model.Lan, resolver string) *DNSAnswer {
	topo := &e.State.Topology
	now := e.now()
	ans := &DNSAnswer{
		FQDN: fqdn, Type: "A", Resolver: resolver, SourceSite: srcSite.ID,
		RCode: "NXDOMAIN",
	}
	zoneSite := zoneForFQDN(topo, fqdn)
	if !model.IsValidFQDN(fqdn) {
		ans.Detail = fmt.Sprintf("%q is not a valid DNS name", fqdn)
		return ans
	}
	if zoneSite == nil {
		ans.Detail = fmt.Sprintf("no zone serves %s (resolver search domain is %s)", fqdn, srcSite.Domain)
		return ans
	}
	ans.Zone = zoneSite.Domain
	ans.SiteID = zoneSite.ID
	if zoneSite.ID != srcSite.ID {
		ans.Remote = true
		if link := topo.LinkBetween(srcSite.ID, zoneSite.ID); link != nil {
			ans.ViaLink = link.ID
			ans.ViaStatus = link.Status
		}
	}

	// Positive cache lookup, scoped to the authoritative zone.
	key := zoneSite.ID + "|" + fqdn
	if entry, ok := e.State.Runtime.DNSCache[key]; ok && entry.ExpiresAt.After(now) {
		ttl := int(entry.ExpiresAt.Sub(now).Seconds() + 0.999)
		if ttl < 1 {
			ttl = 1
		}
		ans.RCode = "NOERROR"
		ans.FQDN = fqdn
		ans.Canonical = entry.Canonical
		ans.IP = entry.IP
		ans.CNAMEs = append([]string(nil), entry.CNAMEs...)
		ans.TTL = ttl
		ans.Cached = true
		return ans
	}

	// Authoritative data: A records for agents/tools in this zone, plus the
	// zone's CNAME aliases.
	aRecords := map[string]string{}
	for i := range topo.Agents {
		a := &topo.Agents[i]
		if topo.Lan(a.LanID) != nil && topo.Lan(a.LanID).SiteID == zoneSite.ID {
			aRecords[a.FQDN] = a.IP
		}
	}
	for i := range topo.Tools {
		t := &topo.Tools[i]
		if topo.Lan(t.LanID) != nil && topo.Lan(t.LanID).SiteID == zoneSite.ID {
			aRecords[t.FQDN] = t.IP
		}
	}
	cnames := map[string]string{}
	for _, al := range zoneSite.Aliases {
		cnames[al.Name+"."+zoneSite.Domain] = al.Target + "." + zoneSite.Domain
	}

	cur := fqdn
	var chain []string
	var ip, canonical, missing string
	for depth := 0; depth < 8; depth++ {
		if v, ok := aRecords[cur]; ok {
			ip, canonical = v, cur
			break
		}
		if target, ok := cnames[cur]; ok {
			chain = append(chain, fmt.Sprintf("%s → %s", cur, target))
			cur = target
			continue
		}
		missing = cur
		break
	}
	ans.CNAMEs = chain
	if ip == "" {
		if missing == "" {
			ans.RCode = "SERVFAIL"
			ans.Detail = "CNAME chain exceeded 8 hops"
			return ans
		}
		ans.Detail = fmt.Sprintf("no A record for %s in zone %s", missing, zoneSite.Domain)
		return ans
	}
	ans.RCode = "NOERROR"
	ans.Canonical = canonical
	ans.IP = ip
	ans.TTL = int(DNSTTL.Seconds())
	e.State.Runtime.DNSCache[key] = DNSCacheEntry{
		FQDN: fqdn, Canonical: canonical, IP: ip, Zone: zoneSite.Domain,
		CNAMEs: chain, TTL: int(DNSTTL.Seconds()), ExpiresAt: now.Add(DNSTTL),
	}
	return ans
}

func zoneForFQDN(topo *model.Topology, fqdn string) *model.Site {
	var best *model.Site
	for i := range topo.Sites {
		s := &topo.Sites[i]
		if fqdn == s.Domain || strings.HasSuffix(fqdn, "."+s.Domain) {
			if best == nil || len(s.Domain) > len(best.Domain) {
				best = s
			}
		}
	}
	return best
}

// DNSQueryLine summarizes an answer in one line for events and monitors.
func DNSQueryLine(src *model.Agent, ans *DNSAnswer) string {
	if ans.Literal {
		return fmt.Sprintf("%s: %s is a literal address", src.ID, ans.IP)
	}
	if ans.RCode == "NOERROR" {
		cache := "cache miss"
		if ans.Cached {
			cache = fmt.Sprintf("cache hit, %ds left", ans.TTL)
		}
		alias := ""
		if len(ans.CNAMEs) > 0 {
			alias = fmt.Sprintf(" via %s", ans.CNAMEs[len(ans.CNAMEs)-1])
		}
		return fmt.Sprintf("%s resolves %s → %s%s (%s)", src.ID, ans.Query, ans.IP, alias, cache)
	}
	return fmt.Sprintf("%s lookup %s failed: %s", src.ID, ans.Query, ans.RCode)
}

// LookupDNS resolves a name on behalf of an agent, updates the resolver cache,
// and records a dns event. It is the engine entry point for `rodent dns`.
func (e *Engine) LookupDNS(srcRef, name string) (*DNSAnswer, error) {
	e.Prune()
	src, err := e.ResolveAgent(srcRef)
	if err != nil {
		return nil, err
	}
	ans, err := e.resolveName(src, name)
	if err != nil {
		return nil, err
	}
	verdict := "resolved"
	if ans.RCode != "NOERROR" {
		verdict = "failed"
	}
	e.appendEvent(Event{
		Kind: "dns", Verdict: verdict, Code: ans.RCode,
		Summary: DNSQueryLine(src, ans), AgentID: src.ID, Target: ans.Query,
	})
	return ans, nil
}
