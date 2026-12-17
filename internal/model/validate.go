package model

import (
	"fmt"
	"net/netip"
	"strings"
)

// NormalizeAndValidate fills defaults, derives MAC/FQDN/overlay fields, and
// validates every cross-reference in a topology. It returns all problems it
// finds, one per line, so manifest authors can fix them in one pass.
func NormalizeAndValidate(t *Topology) error {
	var errs []string
	add := func(format string, args ...any) {
		errs = append(errs, fmt.Sprintf(format, args...))
	}

	if len(t.Sites) == 0 {
		add("topology has no sites")
	}

	// ---- Sites ----
	siteByID := map[string]*Site{}
	domainOwner := map[string]string{}
	for i := range t.Sites {
		s := &t.Sites[i]
		if s.Name == "" {
			s.Name = s.ID
		}
		if !IsSlug(s.ID) {
			add("site %q: invalid id (use lowercase letters, digits, hyphens)", s.ID)
		}
		if _, dup := siteByID[s.ID]; dup {
			add("site %q: duplicate id", s.ID)
			continue
		}
		if s.ASN < 1 || s.ASN > 4294967295 {
			add("site %s: asn must be between 1 and 4294967295", s.ID)
		}
		if s.Domain == "" {
			s.Domain = s.ID + ".rodent"
		}
		s.Domain = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s.Domain), "."))
		if !IsValidDomain(s.Domain) {
			add("site %s: invalid domain %q", s.ID, s.Domain)
		}
		if prev, dup := domainOwner[s.Domain]; dup {
			add("site %s: domain %q already used by site %s", s.ID, s.Domain, prev)
		} else {
			domainOwner[s.Domain] = s.ID
		}
		siteByID[s.ID] = s
	}
	if len(errs) > 0 && len(siteByID) == 0 {
		return joinErrs(errs)
	}

	// ---- LANs ----
	lanByID := map[string]*Lan{}
	type vlanKey struct {
		site string
		vlan int
	}
	vlanOwner := map[vlanKey]string{}
	type sitePrefix struct {
		lanID string
		p     netip.Prefix
	}
	prefixesBySite := map[string][]sitePrefix{}
	gatewayBySite := map[string]map[netip.Addr]string{}
	for i := range t.Lans {
		lan := &t.Lans[i]
		if lan.Name == "" {
			lan.Name = lan.ID
		}
		if !IsSlug(lan.ID) {
			add("lan %q: invalid id (use lowercase letters, digits, hyphens)", lan.ID)
		}
		if _, dup := lanByID[lan.ID]; dup {
			add("lan %q: duplicate id", lan.ID)
			continue
		}
		lanByID[lan.ID] = lan
		if siteByID[lan.SiteID] == nil {
			add("lan %s: unknown site %q", lan.ID, lan.SiteID)
		}
		if lan.VLAN < 1 || lan.VLAN > 4094 {
			add("lan %s: vlan must be between 1 and 4094", lan.ID)
		} else if siteByID[lan.SiteID] != nil {
			k := vlanKey{lan.SiteID, lan.VLAN}
			if prev, dup := vlanOwner[k]; dup {
				add("lan %s: site %s already uses vlan %d (lan %s)", lan.ID, lan.SiteID, lan.VLAN, prev)
			} else {
				vlanOwner[k] = lan.ID
			}
		}
		p, err := ParsePrefix(lan.CIDR)
		if err != nil {
			add("lan %s: invalid cidr %q", lan.ID, lan.CIDR)
			continue
		}
		if p.Bits() < 8 || p.Bits() > 30 {
			add("lan %s: cidr %s must be between /8 and /30", lan.ID, p)
			continue
		}
		lan.CIDR = p.String()
		if siteByID[lan.SiteID] != nil {
			for _, prev := range prefixesBySite[lan.SiteID] {
				if PrefixOverlap(p, prev.p) {
					add("lan %s: cidr %s overlaps lan %s (%s) in site %s", lan.ID, p, prev.lanID, prev.p, lan.SiteID)
				}
			}
			prefixesBySite[lan.SiteID] = append(prefixesBySite[lan.SiteID], sitePrefix{lan.ID, p})
		}
		if lan.Gateway == "" {
			first, ok := FirstHost(p)
			if ok {
				lan.Gateway = first.String()
			}
		}
		gw, err := ParseIPv4(lan.Gateway)
		if err != nil {
			add("lan %s: invalid gateway %q", lan.ID, lan.Gateway)
		} else if !IsUsableHost(p, gw) {
			add("lan %s: gateway %s is not a usable host address in %s", lan.ID, gw, p)
		} else {
			lan.Gateway = gw.String()
			if siteByID[lan.SiteID] != nil {
				m := gatewayBySite[lan.SiteID]
				if m == nil {
					m = map[netip.Addr]string{}
					gatewayBySite[lan.SiteID] = m
				}
				if prev, dup := m[gw]; dup {
					add("lan %s: gateway %s already used by lan %s in site %s", lan.ID, gw, prev, lan.SiteID)
				} else {
					m[gw] = lan.ID
				}
			}
		}
	}

	// ---- Hosts: agents and tools ----
	hostIPs := map[string]map[netip.Addr]string{} // site -> ip -> host label
	usedFQDNs := map[string]string{}
	claimIP := func(siteID, lanID, label, ipStr string) {
		lan := lanByID[lanID]
		if lan == nil {
			return
		}
		ip, err := ParseIPv4(ipStr)
		if err != nil {
			add("%s: invalid ip %q", label, ipStr)
			return
		}
		p, err := ParsePrefix(lan.CIDR)
		if err != nil {
			return
		}
		if !IsUsableHost(p, ip) {
			add("%s: ip %s is not a usable host address in %s (%s)", label, ip, lan.ID, p)
			return
		}
		if siteGws := gatewayBySite[lan.SiteID]; siteGws != nil {
			if owner, isGW := siteGws[ip]; isGW {
				add("%s: ip %s is already the gateway of lan %s", label, ip, owner)
				return
			}
		}
		m := hostIPs[lan.SiteID]
		if m == nil {
			m = map[netip.Addr]string{}
			hostIPs[lan.SiteID] = m
		}
		if prev, dup := m[ip]; dup {
			add("%s: ip %s already used by %s in site %s", label, ip, prev, lan.SiteID)
			return
		}
		m[ip] = label
	}
	siteHostIDs := map[string]map[string]bool{} // site -> id -> exists (agents+tools)
	noteHost := func(siteID, id string) {
		m := siteHostIDs[siteID]
		if m == nil {
			m = map[string]bool{}
			siteHostIDs[siteID] = m
		}
		m[id] = true
	}

	agentIDs := map[string]bool{}
	for i := range t.Agents {
		a := &t.Agents[i]
		label := "agent " + a.ID
		if a.Name == "" {
			a.Name = a.ID
		}
		if !IsHostID(a.ID) {
			add("agent %q: invalid id (use a single lowercase DNS label)", a.ID)
		}
		if agentIDs[a.ID] {
			add("agent %q: duplicate id", a.ID)
			continue
		}
		agentIDs[a.ID] = true
		lan := lanByID[a.LanID]
		if lan == nil {
			add("agent %s: unknown lan %q", a.ID, a.LanID)
		} else if a.ID != "" {
			noteHost(lan.SiteID, a.ID)
		}
		if a.Port == 0 {
			a.Port = 7000
		}
		if a.Port < 1 || a.Port > 65535 {
			add("agent %s: port must be between 1 and 65535", a.ID)
		}
		claimIP(func() string {
			if lan == nil {
				return ""
			}
			return lan.SiteID
		}(), a.LanID, label, a.IP)
		if ip, err := ParseIPv4(a.IP); err == nil {
			a.IP = ip.String()
			a.MAC = MACForIP(a.IP)
		}
		if lan != nil {
			if site := siteByID[lan.SiteID]; site != nil {
				a.FQDN = a.ID + "." + site.Domain
				if !IsValidFQDN(a.FQDN) {
					add("agent %s: derived fqdn %q is not a valid DNS name", a.ID, a.FQDN)
				}
				if prev, dup := usedFQDNs[a.FQDN]; dup {
					add("agent %s: fqdn %s already used by %s", a.ID, a.FQDN, prev)
				} else {
					usedFQDNs[a.FQDN] = label
				}
			}
		}
	}

	toolIDs := map[string]bool{}
	for i := range t.Tools {
		tool := &t.Tools[i]
		label := "tool " + tool.ID
		if tool.Name == "" {
			tool.Name = tool.ID
		}
		validID := tool.ID != "" && len(tool.ID) <= 253
		if validID {
			for _, l := range strings.Split(tool.ID, ".") {
				if !IsLabel(l) {
					validID = false
					break
				}
			}
		}
		if !validID {
			add("tool %q: invalid id (use lowercase DNS labels, e.g. web.search)", tool.ID)
		}
		if toolIDs[tool.ID] {
			add("tool %q: duplicate id", tool.ID)
			continue
		}
		toolIDs[tool.ID] = true
		lan := lanByID[tool.LanID]
		if lan == nil {
			add("tool %s: unknown lan %q", tool.ID, tool.LanID)
		} else if tool.ID != "" {
			noteHost(lan.SiteID, tool.ID)
		}
		if tool.Port < 1 || tool.Port > 65535 {
			add("tool %s: port must be between 1 and 65535", tool.ID)
		}
		if tool.Protocol == "" {
			tool.Protocol = "tcp"
		}
		tool.Protocol = strings.ToLower(tool.Protocol)
		if tool.Protocol != "tcp" && tool.Protocol != "udp" {
			add("tool %s: protocol must be tcp or udp", tool.ID)
		}
		if tool.Risk == "" {
			tool.Risk = "low"
		}
		tool.Risk = strings.ToLower(tool.Risk)
		if tool.Risk != "low" && tool.Risk != "medium" && tool.Risk != "high" {
			add("tool %s: risk must be low, medium, or high", tool.ID)
		}
		if tool.Reply == "" {
			tool.Reply = "{dst} processed {bytes} bytes (synthetic)."
		}
		claimIP(func() string {
			if lan == nil {
				return ""
			}
			return lan.SiteID
		}(), tool.LanID, label, tool.IP)
		if ip, err := ParseIPv4(tool.IP); err == nil {
			tool.IP = ip.String()
			tool.MAC = MACForIP(tool.IP)
		}
		if lan != nil {
			if site := siteByID[lan.SiteID]; site != nil {
				tool.FQDN = tool.ID + "." + site.Domain
				if !IsValidFQDN(tool.FQDN) {
					add("tool %s: derived fqdn %q is not a valid DNS name", tool.ID, tool.FQDN)
				}
				if prev, dup := usedFQDNs[tool.FQDN]; dup {
					add("tool %s: fqdn %s already used by %s", tool.ID, tool.FQDN, prev)
				} else {
					usedFQDNs[tool.FQDN] = label
				}
			}
		}
	}

	// ---- DNS aliases (zone-local CNAMEs) ----
	for i := range t.Sites {
		s := &t.Sites[i]
		seenAlias := map[string]bool{}
		for j := range s.Aliases {
			al := &s.Aliases[j]
			al.Name = strings.ToLower(strings.TrimSpace(al.Name))
			al.Target = strings.ToLower(strings.TrimSpace(al.Target))
			if !IsLabel(al.Name) {
				add("site %s: alias %q is not a valid DNS label", s.ID, al.Name)
				continue
			}
			if seenAlias[al.Name] {
				add("site %s: duplicate alias %q", s.ID, al.Name)
				continue
			}
			seenAlias[al.Name] = true
			if !siteHostIDs[s.ID][al.Target] {
				add("site %s: alias %s targets unknown local agent or tool %q", s.ID, al.Name, al.Target)
			}
			fqdn := al.Name + "." + s.Domain
			if prev, dup := usedFQDNs[fqdn]; dup {
				add("site %s: alias %s collides with %s (%s)", s.ID, al.Name, prev, fqdn)
			} else {
				usedFQDNs[fqdn] = "alias " + s.ID + "/" + al.Name
			}
		}
	}

	// ---- WAN links ----
	linkIDs := map[string]bool{}
	pairOwner := map[string]string{}
	var overlayPrefixes []struct {
		id string
		p  netip.Prefix
	}
	for i := range t.WanLinks {
		l := &t.WanLinks[i]
		if !IsSlug(l.ID) {
			add("wan %q: invalid id (use lowercase letters, digits, hyphens)", l.ID)
		}
		if linkIDs[l.ID] {
			add("wan %q: duplicate id", l.ID)
			continue
		}
		linkIDs[l.ID] = true
		if siteByID[l.ASiteID] == nil {
			add("wan %s: unknown a-site %q", l.ID, l.ASiteID)
		}
		if siteByID[l.BSiteID] == nil {
			add("wan %s: unknown b-site %q", l.ID, l.BSiteID)
		}
		if l.ASiteID == l.BSiteID && l.ASiteID != "" {
			add("wan %s: a and b must be different sites", l.ID)
		} else if siteByID[l.ASiteID] != nil && siteByID[l.BSiteID] != nil {
			pair := l.ASiteID + "|" + l.BSiteID
			if l.ASiteID > l.BSiteID {
				pair = l.BSiteID + "|" + l.ASiteID
			}
			if prev, dup := pairOwner[pair]; dup {
				add("wan %s: sites %s and %s are already peered by %s (one link per site pair)", l.ID, l.ASiteID, l.BSiteID, prev)
			} else {
				pairOwner[pair] = l.ID
			}
		}
		if l.Status == "" {
			l.Status = "up"
		}
		if l.Status != "up" && l.Status != "down" {
			add("wan %s: status must be up or down", l.ID)
		}
		if l.Cost < 0 {
			add("wan %s: cost must be >= 0", l.ID)
		}
		if l.Name == "" {
			l.Name = l.ASiteID + "-" + l.BSiteID
		}
		p, err := ParsePrefix(l.OverlayCIDR)
		if err != nil {
			add("wan %s: invalid overlay cidr %q", l.ID, l.OverlayCIDR)
			continue
		}
		if p.Bits() != 30 {
			add("wan %s: overlay %s must be a /30 (two endpoint addresses)", l.ID, p)
			continue
		}
		l.OverlayCIDR = p.String()
		for _, prev := range overlayPrefixes {
			if PrefixOverlap(p, prev.p) {
				add("wan %s: overlay %s overlaps wan %s (%s)", l.ID, p, prev.id, prev.p)
			}
		}
		overlayPrefixes = append(overlayPrefixes, struct {
			id string
			p  netip.Prefix
		}{l.ID, p})
		l.AIP = PrefixRangeAddr(p, 1).String()
		l.BIP = PrefixRangeAddr(p, 2).String()
	}

	// ---- Firewall rules ----
	ruleIDs := map[string]string{}
	for i := range t.Lans {
		lan := &t.Lans[i]
		for _, chain := range []struct {
			name  string
			rules []Rule
		}{{"egress", lan.Egress}, {"ingress", lan.Ingress}} {
			for j := range chain.rules {
				r := &chain.rules[j]
				r.Protocol = strings.ToLower(strings.TrimSpace(r.Protocol))
				if r.Protocol == "" {
					r.Protocol = "any"
				}
				where := fmt.Sprintf("lan %s %s rule %s", lan.ID, chain.name, r.ID)
				if r.ID == "" {
					add("lan %s %s rule #%d: missing id", lan.ID, chain.name, j+1)
				} else if prev, dup := ruleIDs[r.ID]; dup {
					add("rule %s: duplicate id (also used by %s)", r.ID, prev)
				} else {
					ruleIDs[r.ID] = where
				}
				if r.Action != "allow" && r.Action != "deny" {
					add("%s: action must be allow or deny", where)
				}
				if r.Protocol != "any" && r.Protocol != "tcp" && r.Protocol != "udp" && r.Protocol != "icmp" {
					add("%s: protocol must be any, tcp, udp, or icmp", where)
				}
				if r.Port < 0 || r.Port > 65535 {
					add("%s: port must be between 1 and 65535 (or 0 for any)", where)
				}
				r.From = NormalizeSelector(r.From)
				r.To = NormalizeSelector(r.To)
				if err := ValidateSelector(t, r.From); err != nil {
					add("%s: from: %v", where, err)
				}
				if err := ValidateSelector(t, r.To); err != nil {
					add("%s: to: %v", where, err)
				}
			}
		}
	}

	if len(errs) > 0 {
		return joinErrs(errs)
	}
	return nil
}

func joinErrs(errs []string) error {
	return fmt.Errorf("%s", strings.Join(errs, "\n"))
}
