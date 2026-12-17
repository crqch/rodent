package cli

import (
	"fmt"
	"strings"

	"github.com/crqch/rodent/internal/engine"
)

type reachTarget struct {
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

type reachAgent struct {
	Agent     string        `json:"agent"`
	Name      string        `json:"name"`
	Site      string        `json:"site"`
	Lan       string        `json:"lan"`
	Reachable int           `json:"reachable"`
	Total     int           `json:"total"`
	Targets   []reachTarget `json:"targets"`
}

// cmdReach dry-runs every agent -> host pair against a private clone of the
// current state. It answers the least-privilege question "what can each agent
// actually reach right now?" without changing counters, caches, or logs.
func (a *App) cmdReach(args []string) error {
	agentFilter := ""
	showAll := false
	for i := 0; i < len(args); i++ {
		name, inline, hasInline := splitFlagArg(args[i])
		switch name {
		case "--agent":
			if !hasInline {
				if i+1 >= len(args) {
					return usageError("--agent requires an agent name")
				}
				i++
				inline = args[i]
			}
			agentFilter = inline
		case "--all":
			showAll = true
		default:
			return usageError("unexpected argument %q\nusage: rodent reach [--agent NAME] [--all] [--json]", args[i])
		}
	}
	e, release, err := a.loadState()
	if err != nil {
		return err
	}
	defer release()
	topo := &e.State.Topology

	var agents []string
	if agentFilter != "" {
		ag, err := e.ResolveAgent(agentFilter)
		if err != nil {
			return err
		}
		agents = []string{ag.ID}
	} else {
		for i := range topo.Agents {
			agents = append(agents, topo.Agents[i].ID)
		}
	}

	type targetRef struct {
		kind, id, fqdn, lan, site string
	}
	var targets []targetRef
	for i := range topo.Tools {
		t := &topo.Tools[i]
		lan := topo.Lan(t.LanID)
		targets = append(targets, targetRef{"tool", t.ID, t.FQDN, lan.ID, lan.SiteID})
	}
	for i := range topo.Agents {
		ag := &topo.Agents[i]
		lan := topo.Lan(ag.LanID)
		targets = append(targets, targetRef{"agent", ag.ID, ag.FQDN, lan.ID, lan.SiteID})
	}

	work, err := cloneEngine(e)
	if err != nil {
		return err
	}
	results := make([]reachAgent, 0, len(agents))
	for _, aid := range agents {
		ag := topo.Agent(aid)
		lan := topo.Lan(ag.LanID)
		ra := reachAgent{Agent: ag.ID, Name: ag.Name, Site: lan.SiteID, Lan: lan.ID}
		for _, tg := range targets {
			if tg.kind == "agent" && tg.id == ag.ID {
				continue // probing your own inbox is not a useful permission
			}
			tr, err := work.Trace(ag.ID, tg.fqdn, engine.TraceOptions{Payload: "reachability probe"})
			if err != nil {
				return fmt.Errorf("probe %s → %s: %w", ag.ID, tg.fqdn, err)
			}
			rt := reachTarget{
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
		results = append(results, ra)
	}
	if a.JSON {
		return a.emitJSON(results)
	}

	totalTargets := len(targets)
	if len(topo.Agents) > 0 {
		totalTargets-- // each agent skips its own inbox
	}
	fmt.Fprintf(a.Out, "%s  %s\n", a.Pal.bold("REACHABILITY"),
		a.Pal.dim(fmt.Sprintf("dry run · current firewall, VLAN, and WAN state · %s × %s (self excluded)", plural(len(results), "agent"), plural(totalTargets, "target"))))
	cols := []column{{"AGENT", false}, {"REACH", true}, {"TARGET", false}, {"KIND", false}, {"WHERE", false}, {"RESULT", false}}
	var rows [][]string
	for _, ra := range results {
		reach := fmt.Sprintf("%d/%d", ra.Reachable, ra.Total)
		for _, rt := range ra.Targets {
			if rt.Verdict != "delivered" && !showAll {
				continue
			}
			where := rt.Lan + "@" + rt.Site
			var result string
			if rt.Verdict == "delivered" {
				var rules []string
				if rt.EgressRule != "" {
					rules = append(rules, rt.EgressRule)
				}
				if rt.IngressRule != "" {
					rules = append(rules, rt.IngressRule)
				}
				result = a.Pal.greenBold("ALLOW") + " " + strings.Join(rules, " → ")
				if rt.LinkID != "" {
					result += a.Pal.dim(" · via " + rt.LinkID)
				}
			} else {
				result = a.Pal.redBold("DENY ") + " " + a.reachReason(rt)
			}
			rows = append(rows, []string{a.Pal.bold(ra.Agent), reach, rt.Target, a.Pal.dim(rt.Kind), where, result})
		}
	}
	if len(rows) == 0 {
		fmt.Fprintf(a.Out, "  %s\n", a.Pal.dim("no reachable targets under the current policy (pass --all to list blocked targets)"))
		return nil
	}
	fmt.Fprintln(a.Out)
	printTable(a.Out, a.Pal, cols, rows)
	if !showAll {
		fmt.Fprintf(a.Out, "\n%s\n", a.Pal.dim("only ALLOW rows are shown; pass --all to list blocked targets and the rule or stage that stopped them"))
	}
	return nil
}

func (a *App) reachReason(rt reachTarget) string {
	switch rt.Code {
	case "EGRESS_DENY":
		if rt.EgressRule != "" {
			return rt.EgressRule + " (egress)"
		}
		return rt.Code + " (egress default deny)"
	case "INGRESS_DENY":
		if rt.IngressRule != "" {
			return rt.IngressRule + " (ingress)"
		}
		return rt.Code + " (ingress default deny)"
	case "LINK_DOWN":
		return rt.Code + " (" + rt.LinkID + " down)"
	case "NO_ROUTE":
		return rt.Code + " (no peering)"
	case "PORT_UNREACHABLE":
		return rt.Code
	default:
		return rt.Code
	}
}
