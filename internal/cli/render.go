package cli

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/crqch/rodent/internal/engine"
	"github.com/crqch/rodent/internal/model"
)

// renderMap prints the topology as a tree followed by WAN peerings.
func (a *App) renderMap(t *model.Topology) {
	pal := a.Pal
	for si := range t.Sites {
		site := &t.Sites[si]
		if si > 0 {
			fmt.Fprintln(a.Out)
		}
		fmt.Fprintf(a.Out, "%s  %s  %s  %s\n", pal.bold(strings.ToUpper(site.ID)),
			pal.cyan(fmt.Sprintf("AS%d", site.ASN)), site.Domain, pal.dim("edge-"+site.ID))

		var lans []*model.Lan
		for i := range t.Lans {
			if t.Lans[i].SiteID == site.ID {
				lans = append(lans, &t.Lans[i])
			}
		}
		// Per-site widths keep host columns aligned inside the tree.
		lanIDW, cidrW, gwW := 0, 0, 0
		for _, lan := range lans {
			lanIDW = maxInt(lanIDW, visibleWidth(lan.ID))
			cidrW = maxInt(cidrW, visibleWidth(lan.CIDR))
			gwW = maxInt(gwW, visibleWidth(lan.Gateway))
		}
		hostsByLan := map[string][]*model.Host{}
		idW, ipW, portW, fqdnW := 0, 0, 0, 0
		for _, h := range t.Hosts() {
			lan := t.Lan(h.LanID)
			if lan == nil || lan.SiteID != site.ID {
				continue
			}
			hostsByLan[h.LanID] = append(hostsByLan[h.LanID], h)
			idW = maxInt(idW, visibleWidth(h.ID))
			ipW = maxInt(ipW, visibleWidth(h.IP))
			portW = maxInt(portW, len(fmt.Sprintf(":%d", h.Port)))
			fqdnW = maxInt(fqdnW, visibleWidth(h.FQDN))
		}
		if len(lans) == 0 {
			fmt.Fprintf(a.Out, "└─ %s\n", pal.dim("(no VLANs)"))
		}
		for li, lan := range lans {
			lastLan := li == len(lans)-1
			branch, cont := "├─", "│  "
			if lastLan {
				branch, cont = "└─", "   "
			}
			fmt.Fprintf(a.Out, "%s vlan %d  %s  %s  gw %s  %s\n",
				branch, lan.VLAN, pal.bold(padRight(lan.ID, lanIDW)), pal.cyan(padRight(lan.CIDR, cidrW)),
				padRight(lan.Gateway, gwW), pal.dim(lan.Name))
			hosts := hostsByLan[lan.ID]
			if len(hosts) == 0 {
				fmt.Fprintf(a.Out, "%s└─ %s\n", cont, pal.dim("(empty)"))
				continue
			}
			for hi, h := range hosts {
				hb := "├─"
				if hi == len(hosts)-1 {
					hb = "└─"
				}
				kindText := "agent"
				extra := ""
				if h.Kind == "agent" {
					extra = h.Role
				} else {
					kindText = "tool"
					extra = h.Risk + " risk"
					if tool := t.Tool(h.ID); tool != nil && tool.Description != "" {
						extra += " · " + truncate(tool.Description, 64)
					}
				}
				kindColored := pal.magenta(padRight(kindText, 5))
				if h.Kind == "tool" {
					kindColored = pal.blue(padRight(kindText, 5))
				}
				port := padRight(fmt.Sprintf(":%d", h.Port), portW)
				fmt.Fprintf(a.Out, "%s%s %s %s %s %s %s  %s\n", cont, hb,
					pal.bold(padRight(h.ID, idW)), kindColored, pal.cyan(padRight(h.IP, ipW)), port,
					pal.dim(padRight(h.FQDN, fqdnW)), pal.dim(extra))
			}
		}
		if len(site.Aliases) > 0 {
			var parts []string
			for _, al := range site.Aliases {
				parts = append(parts, fmt.Sprintf("%s.%s → %s.%s", al.Name, site.Domain, al.Target, site.Domain))
			}
			fmt.Fprintf(a.Out, "   %s %s\n", pal.dim("dns aliases"), pal.dim(strings.Join(parts, " · ")))
		}
	}

	if len(t.WanLinks) > 0 {
		fmt.Fprintln(a.Out)
		fmt.Fprintf(a.Out, "%s\n", pal.dimBold("WAN PEERINGS"))
		idW, siteW, ipW, ovW := 0, 0, 0, 0
		for _, l := range t.WanLinks {
			idW = maxInt(idW, visibleWidth(l.ID))
			siteW = maxInt(siteW, visibleWidth(l.ASiteID), visibleWidth(l.BSiteID))
			ipW = maxInt(ipW, visibleWidth(l.AIP), visibleWidth(l.BIP))
			ovW = maxInt(ovW, visibleWidth(l.OverlayCIDR))
		}
		for _, l := range t.WanLinks {
			status := pal.greenBold("UP  ")
			if l.Status != "up" {
				status = pal.redBold("DOWN")
			}
			name := ""
			if l.Name != "" && l.Name != l.ID {
				name = "  " + pal.dim("\""+l.Name+"\"")
			}
			fmt.Fprintf(a.Out, "  %s  %s%s\n", pal.bold(padRight(l.ID, idW)), status, name)
			fmt.Fprintf(a.Out, "      %s %s ↔ %s %s  %s\n",
				padRight(l.ASiteID, siteW), pal.cyan(padRight(l.AIP, ipW)),
				padRight(l.BSiteID, siteW), pal.cyan(padRight(l.BIP, ipW)),
				pal.dim(fmt.Sprintf("overlay %s · cost %d", padRight(l.OverlayCIDR, ovW), l.Cost)))
			if l.Note != "" {
				fmt.Fprintf(a.Out, "      %s\n", pal.dim(l.Note))
			}
		}
	}
}

func maxInt(vals ...int) int {
	m := 0
	for _, v := range vals {
		if v > m {
			m = v
		}
	}
	return m
}

// renderLanPolicy prints both firewall chains of one VLAN.
func (a *App) renderLanPolicy(lan *model.Lan, site *model.Site) {
	pal := a.Pal
	siteText := ""
	if site != nil {
		siteText = fmt.Sprintf("site %s (AS%d)", site.ID, site.ASN)
	}
	fmt.Fprintf(a.Out, "%s  %s  %s\n", pal.bold(lan.ID), lan.Name,
		pal.dim(fmt.Sprintf("vlan %d · %s · gw %s · %s", lan.VLAN, lan.CIDR, lan.Gateway, siteText)))
	if lan.Note != "" {
		fmt.Fprintf(a.Out, "  %s\n", pal.dim(lan.Note))
	}
	chains := []struct {
		name  string
		rules []model.Rule
	}{{"egress", lan.Egress}, {"ingress", lan.Ingress}}
	cols := []column{
		{"#", true}, {"RULE ID", false}, {"ACTION", false}, {"MATCH", false},
		{"HITS", true}, {"STATE", false}, {"NOTE", false},
	}
	for _, ch := range chains {
		enabled := 0
		for _, r := range ch.rules {
			if r.Enabled {
				enabled++
			}
		}
		fmt.Fprintf(a.Out, "\n  %s  %s\n", pal.bold(ch.name),
			pal.dim(fmt.Sprintf("%d rules · %d enabled · implicit default deny", len(ch.rules), enabled)))
		var rows [][]string
		for i, r := range ch.rules {
			state := pal.green("enabled")
			if !r.Enabled {
				state = pal.yellow("disabled")
			}
			note := r.Note
			if !r.Enabled {
				note = pal.dim(note)
			}
			rows = append(rows, []string{
				strconv.Itoa(i + 1), pal.bold(r.ID), a.actionLabel(r.Action), model.RuleSummary(r),
				strconv.Itoa(r.Hits), state, note,
			})
		}
		rows = append(rows, []string{
			strconv.Itoa(len(ch.rules) + 1), pal.dim("default"), pal.redBold("DENY "),
			pal.dim("any → any any"), "-", pal.dim("always"), pal.dim("implicit default deny"),
		})
		printTableIndented(a.Out, pal, cols, rows, "    ")
	}
}

// renderTrace prints a human-readable hop-by-hop trace.
func (a *App) renderTrace(tr *engine.Trace, explain, dryRun bool) {
	pal := a.Pal
	srcLabel := fmt.Sprintf("%s@%s", tr.Src.ID, tr.Src.SiteID)
	if tr.Src.IP != "" {
		srcLabel += fmt.Sprintf(" %s:%d", tr.Src.IP, tr.Src.Port)
	}
	dstName := tr.Dst.ID
	if dstName == "" {
		dstName = tr.Dst.FQDN
		if dstName == "" {
			dstName = tr.Dst.Name
		}
	}
	dstLabel := dstName
	if tr.Dst.SiteID != "" {
		dstLabel += "@" + tr.Dst.SiteID
	}
	if tr.Dst.IP != "" {
		dstLabel += fmt.Sprintf(" %s:%d/%s", tr.Dst.IP, tr.Dst.Port, tr.Protocol)
	}
	header := fmt.Sprintf("%s %s  %s → %s", pal.bold("TRACE"), pal.dim(tr.FlowID), srcLabel, dstLabel)
	if dryRun {
		header += "  " + pal.yellow("(dry run, state unchanged)")
	}
	fmt.Fprintln(a.Out, header)

	for _, st := range tr.Steps {
		layer := a.traceLayer(st.Layer, st.Status)
		title := st.Title
		if st.Layer == "fw" {
			if st.Status == "deny" {
				title = pal.redBold(title)
			} else {
				title = pal.greenBold(title)
			}
		} else if st.Status == "deny" {
			title = pal.redBold(title)
		} else {
			title = pal.bold(title)
		}
		fmt.Fprintf(a.Out, "  %s  %s", padRight(layer, 4), title)
		if st.Detail != "" {
			fmt.Fprintf(a.Out, "  %s", pal.dim(st.Detail))
		}
		fmt.Fprintln(a.Out)
		if explain && st.Layer == "fw" {
			a.renderEval(st.Eval)
		}
	}

	fmt.Fprintln(a.Out)
	if tr.Verdict == "delivered" {
		stats := fmt.Sprintf("ttl %d · %d packets · %s → %s", tr.TTLEnd, tr.Packets, humanBytes(tr.BytesReq), humanBytes(tr.BytesResp))
		fmt.Fprintf(a.Out, "%s  %s  %s\n", pal.greenBold("DELIVERED"), pal.dim(tr.FlowID), stats)
		if tr.Response != "" {
			fmt.Fprintf(a.Out, "  %s  %s\n", pal.dim("reply"), oneLineText(tr.Response))
		}
		var rules []string
		if tr.EgressRuleID != "" {
			rules = append(rules, tr.EgressRuleID+" (egress)")
		}
		if tr.IngressRuleID != "" {
			rules = append(rules, tr.IngressRuleID+" (ingress)")
		}
		var meta []string
		meta = append(meta, "path "+tr.Path)
		if len(rules) > 0 {
			meta = append(meta, "rules "+strings.Join(rules, " / "))
		}
		if tr.LinkID != "" {
			meta = append(meta, "link "+tr.LinkID)
		}
		fmt.Fprintf(a.Out, "  %s\n", pal.dim(strings.Join(meta, " · ")))
		return
	}
	fmt.Fprintf(a.Out, "%s  %s  %s\n", pal.redBold("BLOCKED"), pal.redBold(tr.Code), pal.dim(tr.FlowID))
	fmt.Fprintf(a.Out, "  %s\n", tr.Summary)
}

func oneLineText(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}

func (a *App) traceLayer(layer, status string) string {
	pal := a.Pal
	switch layer {
	case "fw":
		if status == "deny" {
			return pal.redBold("FW")
		}
		return pal.greenBold("FW")
	case "dns":
		return pal.cyanBold("DNS")
	case "arp":
		return pal.gray("ARP")
	case "l2":
		return pal.cyan("L2")
	case "l3":
		return pal.blue("L3")
	case "wan":
		return pal.magenta("WAN")
	case "tcp":
		return pal.yellow("TCP")
	case "udp":
		return pal.yellow("UDP")
	case "svc":
		return pal.green("SVC")
	case "ct":
		return pal.gray("CT")
	case "l4":
		return pal.redBold("L4")
	default:
		return strings.ToUpper(layer)
	}
}

func (a *App) renderEval(evals []engine.RuleEval) {
	pal := a.Pal
	idW, actW, matchW := 0, 5, 0
	for _, ev := range evals {
		idW = maxInt(idW, visibleWidth(ev.RuleID))
		matchW = maxInt(matchW, visibleWidth(ev.Match))
	}
	for _, ev := range evals {
		mark := pal.gray("·")
		res := pal.gray(fmt.Sprintf("no match (%s)", ev.Reason))
		plainID := padRight(ev.RuleID, idW)
		plainAct := padRight(strings.ToUpper(ev.Action), actW)
		plainMatch := padRight(ev.Match, matchW)
		var idCell, actCell, matchCell string
		switch ev.Result {
		case "match":
			mark = pal.green("✓")
			res = pal.greenBold("match")
			idCell, actCell, matchCell = pal.bold(plainID), a.actionLabel(ev.Action), pal.bold(plainMatch)
		case "disabled":
			mark = pal.yellow("-")
			res = pal.yellow("disabled")
			idCell, actCell, matchCell = pal.dim(plainID), pal.dim(plainAct), pal.dim(plainMatch)
		default:
			idCell, actCell, matchCell = pal.dim(plainID), pal.dim(plainAct), pal.dim(plainMatch)
		}
		fmt.Fprintf(a.Out, "       %s %s  %s  %s  %s", mark, idCell, actCell, matchCell, res)
		if ev.Note != "" {
			fmt.Fprintf(a.Out, "  %s", pal.dim("— "+ev.Note))
		}
		fmt.Fprintln(a.Out)
	}
}

// renderDNS prints a resolver lookup.
func (a *App) renderDNS(src *model.Agent, ans *engine.DNSAnswer) {
	pal := a.Pal
	resolver := ans.Resolver
	if resolver == "" {
		resolver = "-"
	}
	site := ans.SourceSite
	if site == "" {
		site = src.LanID
	}
	fmt.Fprintf(a.Out, "%s  %s@%s · resolver %s · %s %s\n", pal.bold("QUERY"), src.ID, site, resolver, ans.Query, ans.Type)
	line := func(label, text string) {
		fmt.Fprintf(a.Out, "  %s  %s\n", pal.dim(padRight(label, 8)), text)
	}
	if ans.Literal {
		line("literal", ans.Detail)
		fmt.Fprintln(a.Out)
		fmt.Fprintf(a.Out, "%s  %s  %s\n", pal.cyanBold("LITERAL"), ans.IP, pal.dim("no DNS query"))
		return
	}
	if len(ans.Attempts) > 0 {
		line("lookup", strings.Join(ans.Attempts, "  →  "))
	}
	if ans.Zone != "" {
		zoneText := ans.Zone
		if ans.Remote {
			if ans.ViaLink != "" {
				zoneText += fmt.Sprintf("  %s", pal.dim(fmt.Sprintf("(remote from %s; WAN path %s %s)", site, ans.ViaLink, strings.ToUpper(ans.ViaStatus))))
			} else {
				zoneText += fmt.Sprintf("  %s", pal.dim(fmt.Sprintf("(remote from %s; no WAN peering)", site)))
			}
		} else {
			zoneText += fmt.Sprintf("  %s", pal.dim("(authoritative, local zone)"))
		}
		line("zone", zoneText)
	}
	for _, c := range ans.CNAMEs {
		line("cname", c)
	}
	if ans.RCode == "NOERROR" {
		line("answer", fmt.Sprintf("%s  %ds  A  %s", ans.Canonical, ans.TTL, ans.IP))
	} else {
		line("answer", pal.red(ans.RCode+" — "+ans.Detail))
	}
	fmt.Fprintln(a.Out)
	if ans.RCode == "NOERROR" {
		canon := ans.Canonical
		if canon == "" {
			canon = ans.FQDN
		}
		name := canon
		if ans.FQDN != "" && ans.FQDN != canon {
			name = ans.FQDN + " → " + canon
		}
		cache := "cache miss"
		if ans.Cached {
			cache = "cache hit"
		}
		meta := []string{fmt.Sprintf("zone %s", ans.Zone), fmt.Sprintf("ttl %ds", ans.TTL), cache}
		if ans.Remote {
			if ans.ViaLink != "" {
				meta = append(meta, fmt.Sprintf("remote via %s (%s)", ans.ViaLink, ans.ViaStatus))
			} else {
				meta = append(meta, "remote; no WAN peering")
			}
		}
		fmt.Fprintf(a.Out, "%s  %s = %s  %s\n", pal.greenBold("RESOLVED"), name, ans.IP, pal.dim(strings.Join(meta, " · ")))
		return
	}
	name := ans.FQDN
	if name == "" {
		name = ans.Query
	}
	fmt.Fprintf(a.Out, "%s  %s  %s\n", pal.redBold(ans.RCode), name, pal.dim(ans.Detail))
	if len(ans.Attempts) > 1 {
		fmt.Fprintf(a.Out, "  %s\n", pal.dim("tried: "+strings.Join(ans.Attempts, ", ")))
	}
}

// printEvent renders one event line for log and monitor.
func (a *App) printEvent(ev engine.Event) {
	pal := a.Pal
	verdictRaw := padRight(ev.Verdict, 9)
	var verdict string
	switch ev.Verdict {
	case "delivered", "resolved":
		verdict = pal.green(verdictRaw)
	case "blocked", "failed":
		verdict = pal.red(verdictRaw)
	default:
		verdict = pal.cyan(verdictRaw)
	}
	fmt.Fprintf(a.Out, "%s  %s  %s  %s  %s\n",
		pal.dim(fmt.Sprintf("#%04d", ev.ID)),
		ev.Time.Local().Format("2006-01-02 15:04:05"),
		verdict, pal.dim(padRight(ev.Kind, 6)), ev.Summary)
}
