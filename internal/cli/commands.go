package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/crqch/rodent/internal/engine"
	"github.com/crqch/rodent/internal/manifest"
	"github.com/crqch/rodent/internal/model"
	"github.com/crqch/rodent/lab"
)

func (a *App) emitJSON(v any) error {
	enc := json.NewEncoder(a.Out)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

func splitFlagArg(arg string) (name, val string, hasVal bool) {
	if strings.HasPrefix(arg, "--") {
		if n, v, ok := strings.Cut(arg, "="); ok {
			return n, v, true
		}
	}
	return arg, "", false
}

func (a *App) fmtTime(t time.Time) string {
	return t.Local().Format("2006-01-02 15:04:05 MST")
}

func (a *App) warn(msg string) {
	fmt.Fprintf(a.Err, "%s %s\n", a.Pal.yellow("note:"), msg)
}

// ---------------------------------------------------------------- lifecycle

func (a *App) cmdInit(args []string) error {
	force := false
	outFile := "rodent.net"
	for i := 0; i < len(args); i++ {
		name, inline, hasInline := splitFlagArg(args[i])
		switch name {
		case "--force":
			force = true
		case "--out":
			if !hasInline {
				if i+1 >= len(args) {
					return usageError("--out requires a file\nusage: rodent init [--force] [--out FILE]")
				}
				i++
				inline = args[i]
			}
			outFile = inline
		default:
			return usageError("unexpected argument %q\nusage: rodent init [--force] [--out FILE]", args[i])
		}
	}
	if _, err := os.Stat(outFile); err == nil && !force {
		return fmt.Errorf("%s already exists (use --force to overwrite it)", outFile)
	}
	lock, err := acquireLock(a.statePath(), true)
	if err != nil {
		return err
	}
	defer releaseLock(lock)
	e, err := a.newEngineFromManifest(filepath.Base(outFile), lab.DefaultManifest)
	if err != nil {
		return err
	}
	if err := os.WriteFile(outFile, []byte(lab.DefaultManifest), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", outFile, err)
	}
	if err := a.saveState(e); err != nil {
		return err
	}
	if a.JSON {
		return a.emitJSON(map[string]any{"manifest": outFile, "digest": topologyDigest(&e.State.Topology, e.State.ManifestName)})
	}
	fmt.Fprintf(a.Out, "wrote    %s\n", outFile)
	fmt.Fprintf(a.Out, "applied  %s\n", a.Pal.bold(outFile))
	fmt.Fprintf(a.Out, "         %d sites · %d VLANs · %d agents · %d tools · %d WAN links\n",
		len(e.State.Topology.Sites), len(e.State.Topology.Lans), len(e.State.Topology.Agents),
		len(e.State.Topology.Tools), len(e.State.Topology.WanLinks))
	fmt.Fprintf(a.Out, "\nnext:\n  %s\n  %s\n  %s\n",
		a.Pal.cyan("rodent map"),
		a.Pal.cyan(`rodent trace scout web.search --data "rust async runtimes"`),
		a.Pal.cyan("rodent monitor"))
	return nil
}

func (a *App) cmdApply(args []string) error {
	if len(args) != 1 {
		return usageError("usage: rodent apply <manifest>")
	}
	file := args[0]
	data, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("read manifest: %w", err)
	}
	lock, err := acquireLock(a.statePath(), true)
	if err != nil {
		return err
	}
	defer releaseLock(lock)
	e, err := a.newEngineFromManifest(filepath.Base(file), string(data))
	if err != nil {
		return err
	}
	if err := a.saveState(e); err != nil {
		return err
	}
	total, enabled := countRules(&e.State.Topology)
	if a.JSON {
		return a.emitJSON(map[string]any{"applied": file, "sites": len(e.State.Topology.Sites), "lans": len(e.State.Topology.Lans),
			"agents": len(e.State.Topology.Agents), "tools": len(e.State.Topology.Tools), "wan_links": len(e.State.Topology.WanLinks),
			"rules": total, "rules_enabled": enabled, "runtime_reset": true})
	}
	fmt.Fprintf(a.Out, "%s %s\n", a.Pal.greenBold("applied"), file)
	fmt.Fprintf(a.Out, "  %d sites · %d VLANs · %d agents · %d tools · %d WAN links · %d firewall rules (%d enabled)\n",
		len(e.State.Topology.Sites), len(e.State.Topology.Lans), len(e.State.Topology.Agents),
		len(e.State.Topology.Tools), len(e.State.Topology.WanLinks), total, enabled)
	fmt.Fprintf(a.Out, "  %s\n", a.Pal.dim("runtime tables reset: flows, FDB, ARP, DNS cache, link counters, events"))
	return nil
}

func (a *App) cmdReset(args []string) error {
	if err := ensureNoExtra(args, "usage: rodent reset"); err != nil {
		return err
	}
	e, release, err := a.loadState()
	if err != nil {
		return err
	}
	defer release()
	topo, err := manifest.Parse(e.State.ManifestText)
	if err != nil {
		return fmt.Errorf("stored manifest snapshot is invalid: %w", err)
	}
	fresh := engine.NewState(*topo, e.State.ManifestName, e.State.ManifestText, a.clock().UTC())
	if err := a.saveState(engine.New(fresh)); err != nil {
		return err
	}
	if a.JSON {
		return a.emitJSON(map[string]any{"reset": true, "manifest": fresh.ManifestName, "applied_at": fresh.AppliedAt})
	}
	fmt.Fprintf(a.Out, "%s %s\n", a.Pal.greenBold("reset"), fresh.ManifestName)
	fmt.Fprintf(a.Out, "  topology restored from manifest snapshot; all runtime tables cleared\n")
	return nil
}

// ---------------------------------------------------------------- read-only

func (a *App) cmdStatus(args []string) error {
	if err := ensureNoExtra(args, "usage: rodent status [--json]"); err != nil {
		return err
	}
	e, release, err := a.loadState()
	if err != nil {
		return err
	}
	defer release()
	e.Prune()
	st := e.State
	total, enabled := countRules(&st.Topology)
	hits := 0
	for i := range st.Topology.Lans {
		for _, r := range append(append([]model.Rule{}, st.Topology.Lans[i].Egress...), st.Topology.Lans[i].Ingress...) {
			hits += r.Hits
		}
	}
	up := 0
	for _, l := range st.Topology.WanLinks {
		if l.Status == "up" {
			up++
		}
	}
	info := map[string]any{
		"state_file": a.statePath(), "manifest": st.ManifestName, "applied_at": st.AppliedAt,
		"sites": len(st.Topology.Sites), "lans": len(st.Topology.Lans), "agents": len(st.Topology.Agents),
		"tools": len(st.Topology.Tools), "wan_links": len(st.Topology.WanLinks), "wan_up": up,
		"rules_total": total, "rules_enabled": enabled, "rule_hits": hits,
		"flows": len(st.Runtime.Flows), "events": len(st.Runtime.Events), "fdb_entries": len(st.Runtime.FDB),
		"arp_entries": len(st.Runtime.ARP), "dns_cache_entries": len(st.Runtime.DNSCache),
	}
	if a.JSON {
		return a.emitJSON(info)
	}
	rows := [][2]string{
		{"state", a.statePath()},
		{"manifest", fmt.Sprintf("%s  (%s)", st.ManifestName, a.fmtTime(st.AppliedAt))},
		{"topology", fmt.Sprintf("%d sites · %d VLANs · %d agents · %d tools · %d WAN links (%d up)",
			len(st.Topology.Sites), len(st.Topology.Lans), len(st.Topology.Agents), len(st.Topology.Tools), len(st.Topology.WanLinks), up)},
		{"firewall", fmt.Sprintf("%d rules (%d enabled) · %d hits", total, enabled, hits)},
		{"runtime", fmt.Sprintf("%d ESTABLISHED flows · %d events · %d FDB entries · %d ARP entries · %d DNS cache entries",
			len(st.Runtime.Flows), len(st.Runtime.Events), len(st.Runtime.FDB), len(st.Runtime.ARP), len(st.Runtime.DNSCache))},
	}
	for _, row := range rows {
		fmt.Fprintf(a.Out, "%s  %s\n", a.Pal.dimBold(padRight(row[0], 9)), row[1])
	}
	return nil
}

func (a *App) cmdMap(args []string) error {
	if err := ensureNoExtra(args, "usage: rodent map [--json]"); err != nil {
		return err
	}
	e, release, err := a.loadState()
	if err != nil {
		return err
	}
	defer release()
	if a.JSON {
		return a.emitJSON(e.State.Topology)
	}
	a.renderMap(&e.State.Topology)
	return nil
}

func (a *App) cmdRoutes(args []string) error {
	siteFilter := ""
	for i := 0; i < len(args); i++ {
		name, inline, hasInline := splitFlagArg(args[i])
		switch name {
		case "--site":
			if !hasInline {
				if i+1 >= len(args) {
					return usageError("--site requires a site id")
				}
				i++
				inline = args[i]
			}
			siteFilter = inline
		default:
			return usageError("unexpected argument %q\nusage: rodent routes [--site ID] [--json]", args[i])
		}
	}
	e, release, err := a.loadState()
	if err != nil {
		return err
	}
	defer release()
	topo := &e.State.Topology
	if siteFilter != "" && topo.Site(siteFilter) == nil {
		return fmt.Errorf("unknown site %q (sites: %s)", siteFilter, siteIDList(topo))
	}
	type siteRIB struct {
		Site   string         `json:"site"`
		Edge   string         `json:"edge"`
		ASN    int            `json:"asn"`
		Domain string         `json:"domain"`
		Routes []engine.Route `json:"routes"`
	}
	var out []siteRIB
	for i := range topo.Sites {
		s := &topo.Sites[i]
		if siteFilter != "" && s.ID != siteFilter {
			continue
		}
		out = append(out, siteRIB{Site: s.ID, Edge: "edge-" + s.ID, ASN: s.ASN, Domain: s.Domain, Routes: engine.BuildRIB(topo, s.ID)})
	}
	if a.JSON {
		return a.emitJSON(out)
	}
	for n, sr := range out {
		if n > 0 {
			fmt.Fprintln(a.Out)
		}
		fmt.Fprintf(a.Out, "%s  AS%d  %s\n", a.Pal.bold(sr.Edge), sr.ASN, a.Pal.dim(sr.Domain))
		cols := []column{{"CODE", false}, {"PREFIX", false}, {"DEV", false}, {"NEXT HOP", false}, {"AS PATH", false}, {"METRIC", true}, {"LAN", false}}
		var rows [][]string
		for _, r := range sr.Routes {
			code := a.Pal.green("C")
			nh, asPath := "-", "-"
			if r.Kind == "peer" {
				code = a.Pal.cyan("B")
				nh = r.NextHop
				var parts []string
				for _, as := range r.ASPath {
					parts = append(parts, strconv.Itoa(as))
				}
				asPath = strings.Join(parts, " ")
			}
			rows = append(rows, []string{code, r.Prefix, r.Dev, nh, asPath, strconv.Itoa(r.Metric), r.LanID})
		}
		printTable(a.Out, a.Pal, cols, rows)
		if len(out) == 1 {
			fmt.Fprintln(a.Out)
			fmt.Fprintf(a.Out, "%s connected VLAN route   %s peer route learned over WAN\n", a.Pal.green("C"), a.Pal.cyan("B"))
		}
	}
	return nil
}

func siteIDList(t *model.Topology) string {
	var ids []string
	for _, s := range t.Sites {
		ids = append(ids, s.ID)
	}
	return strings.Join(ids, ", ")
}

func (a *App) cmdFDB(args []string) error {
	siteFilter := ""
	for i := 0; i < len(args); i++ {
		name, inline, hasInline := splitFlagArg(args[i])
		switch name {
		case "--site":
			if !hasInline {
				if i+1 >= len(args) {
					return usageError("--site requires a site id")
				}
				i++
				inline = args[i]
			}
			siteFilter = inline
		default:
			return usageError("unexpected argument %q\nusage: rodent fdb [--site ID] [--json]", args[i])
		}
	}
	e, release, err := a.loadState()
	if err != nil {
		return err
	}
	defer release()
	if siteFilter != "" && e.State.Topology.Site(siteFilter) == nil {
		return fmt.Errorf("unknown site %q (sites: %s)", siteFilter, siteIDList(&e.State.Topology))
	}
	now := e.Now()
	siteOrder := map[string]int{}
	for i, s := range e.State.Topology.Sites {
		siteOrder[s.ID] = i
	}
	entries := make([]engine.FDBEntry, 0, len(e.State.Runtime.FDB))
	for _, f := range e.State.Runtime.FDB {
		if siteFilter == "" || f.SiteID == siteFilter {
			entries = append(entries, f)
		}
	}
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if siteOrder[a.SiteID] != siteOrder[b.SiteID] {
			return siteOrder[a.SiteID] < siteOrder[b.SiteID]
		}
		if a.VLAN != b.VLAN {
			return a.VLAN < b.VLAN
		}
		if a.Port != b.Port {
			return a.Port < b.Port
		}
		return a.MAC < b.MAC
	})
	if a.JSON {
		return a.emitJSON(entries)
	}
	if len(entries) == 0 {
		fmt.Fprintf(a.Out, "no FDB entries yet — send a flow first: %s\n", a.Pal.cyan("rodent trace scout web.search"))
		return nil
	}
	cols := []column{{"SITE", false}, {"VLAN", true}, {"MAC", false}, {"PORT", false}, {"DEVICE", false}, {"FRAMES", true}, {"SEEN", false}}
	var rows [][]string
	for _, f := range entries {
		rows = append(rows, []string{
			f.SiteID, strconv.Itoa(f.VLAN), f.MAC, f.Port,
			a.Pal.dim(f.Device), strconv.Itoa(f.Frames), shortAge(now.Sub(f.UpdatedAt)) + " ago",
		})
	}
	printTable(a.Out, a.Pal, cols, rows)
	return nil
}

func (a *App) cmdARP(args []string) error {
	if err := ensureNoExtra(args, "usage: rodent arp [--json]"); err != nil {
		return err
	}
	e, release, err := a.loadState()
	if err != nil {
		return err
	}
	defer release()
	now := e.Now()
	entries := append([]engine.ARPEntry(nil), e.State.Runtime.ARP...)
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.Device != b.Device {
			return a.Device < b.Device
		}
		if a.LanID != b.LanID {
			return a.LanID < b.LanID
		}
		return a.IP < b.IP
	})
	if a.JSON {
		return a.emitJSON(entries)
	}
	if len(entries) == 0 {
		fmt.Fprintf(a.Out, "no ARP entries yet — send a flow first: %s\n", a.Pal.cyan("rodent trace scout web.search"))
		return nil
	}
	cols := []column{{"DEVICE", false}, {"LAN", false}, {"IP", false}, {"MAC", false}, {"LEARNED", false}}
	var rows [][]string
	for _, ar := range entries {
		rows = append(rows, []string{ar.Device, ar.LanID, ar.IP, ar.MAC, shortAge(now.Sub(ar.LearnedAt)) + " ago"})
	}
	printTable(a.Out, a.Pal, cols, rows)
	return nil
}

func (a *App) cmdFlows(args []string) error {
	agentFilter := ""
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
		default:
			return usageError("unexpected argument %q\nusage: rodent flows [--agent NAME] [--json]", args[i])
		}
	}
	e, release, err := a.loadState()
	if err != nil {
		return err
	}
	defer release()
	agentID := ""
	if agentFilter != "" {
		ag, err := e.ResolveAgent(agentFilter)
		if err != nil {
			return err
		}
		agentID = ag.ID
	}
	e.Prune()
	now := e.Now()
	flows := make([]engine.Flow, 0, len(e.State.Runtime.Flows))
	for _, f := range e.State.Runtime.Flows {
		if agentID != "" && f.SrcAgentID != agentID && !(f.DstKind == "agent" && f.DstID == agentID) {
			continue
		}
		flows = append(flows, f)
	}
	if a.JSON {
		return a.emitJSON(flows)
	}
	if len(flows) == 0 {
		fmt.Fprintf(a.Out, "no established flows — send one with: %s\n", a.Pal.cyan("rodent trace scout web.search"))
		return nil
	}
	for i, f := range flows {
		if i > 0 {
			fmt.Fprintln(a.Out)
		}
		left := fmt.Sprintf("%s@%s %s:%d", f.SrcAgentID, f.SrcLanID, f.SrcIP, f.SrcPort)
		right := fmt.Sprintf("%s@%s %s:%d", f.DstID, f.DstLanID, f.DstIP, f.DstPort)
		fmt.Fprintf(a.Out, "%s  %s  %s  %s → %s\n", a.Pal.bold(f.ID), a.Pal.green("ESTABLISHED"), f.Protocol, left, right)
		var rules []string
		if f.EgressRule != "" {
			rules = append(rules, f.EgressRule)
		}
		if f.IngressRule != "" {
			rules = append(rules, f.IngressRule)
		}
		ruleText := "-"
		if len(rules) > 0 {
			ruleText = strings.Join(rules, " / ")
		}
		meta := []string{
			fmt.Sprintf("packets %d", f.Packets),
			fmt.Sprintf("bytes %s → %s", humanBytes(f.BytesReq), humanBytes(f.BytesResp)),
			"rules " + ruleText,
		}
		if f.LinkID != "" {
			meta = append(meta, "link "+f.LinkID)
		}
		meta = append(meta, "expires in "+shortAge(f.ExpiresAt.Sub(now)))
		fmt.Fprintf(a.Out, "      %s\n", a.Pal.dim(strings.Join(meta, " · ")))
		fmt.Fprintf(a.Out, "      %s\n", a.Pal.dim("path  "+f.Path))
	}
	return nil
}

func (a *App) cmdLog(args []string) error {
	limit := 20
	kindFilter := ""
	for i := 0; i < len(args); i++ {
		name, inline, hasInline := splitFlagArg(args[i])
		needVal := func() (string, error) {
			if hasInline {
				return inline, nil
			}
			if i+1 >= len(args) {
				return "", usageError("%s requires a value", name)
			}
			i++
			return args[i], nil
		}
		switch name {
		case "-n", "--last":
			v, err := needVal()
			if err != nil {
				return err
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 {
				return usageError("%s expects a positive integer", name)
			}
			limit = n
		case "--kind":
			v, err := needVal()
			if err != nil {
				return err
			}
			kindFilter = strings.ToLower(v)
		default:
			return usageError("unexpected argument %q\nusage: rodent log [-n N] [--kind KIND] [--json]", args[i])
		}
	}
	switch kindFilter {
	case "", "flow", "dns", "policy", "wan":
	default:
		return usageError("--kind must be one of flow, dns, policy, wan")
	}
	e, release, err := a.loadState()
	if err != nil {
		return err
	}
	defer release()
	var events []engine.Event
	for _, ev := range e.State.Runtime.Events {
		if kindFilter == "" || ev.Kind == kindFilter {
			events = append(events, ev)
		}
	}
	if len(events) > limit {
		events = events[len(events)-limit:]
	}
	if a.JSON {
		if events == nil {
			events = []engine.Event{}
		}
		return a.emitJSON(events)
	}
	if len(events) == 0 {
		fmt.Fprintf(a.Out, "no matching events yet — send traffic with: %s\n", a.Pal.cyan("rodent trace scout web.search"))
		return nil
	}
	for _, ev := range events {
		a.printEvent(ev)
	}
	return nil
}

// ---------------------------------------------------------------- traffic

func (a *App) cmdTrace(args []string) error {
	opts := engine.TraceOptions{}
	explain := false
	dryRun := false
	payloadSet := false
	var positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			positional = append(positional, arg)
			continue
		}
		name, inline, hasInline := splitFlagArg(arg)
		needVal := func() (string, error) {
			if hasInline {
				return inline, nil
			}
			if i+1 >= len(args) {
				return "", usageError("%s requires a value", name)
			}
			i++
			return args[i], nil
		}
		switch name {
		case "--data", "-d":
			v, err := needVal()
			if err != nil {
				return err
			}
			opts.Payload = v
			payloadSet = true
		case "--port":
			v, err := needVal()
			if err != nil {
				return err
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > 65535 {
				return usageError("--port expects an integer between 1 and 65535")
			}
			opts.Port = n
		case "--proto":
			v, err := needVal()
			if err != nil {
				return err
			}
			v = strings.ToLower(v)
			if v != "tcp" && v != "udp" {
				return usageError("--proto must be tcp or udp")
			}
			opts.Protocol = v
		case "--ttl":
			v, err := needVal()
			if err != nil {
				return err
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > 255 {
				return usageError("--ttl expects an integer between 1 and 255")
			}
			opts.TTL = n
		case "--explain":
			explain = true
		case "--dry-run":
			dryRun = true
		default:
			return usageError("unknown trace flag %q\nrun 'rodent help trace'", arg)
		}
	}
	if len(positional) != 2 {
		return usageError("trace needs an agent and a destination\nusage: rodent trace <agent> <destination> [--data TEXT] [--port N] [--proto tcp|udp] [--ttl N] [--explain] [--dry-run]")
	}
	if !payloadSet {
		opts.Payload = "ping"
	}
	e, release, err := a.loadState()
	if err != nil {
		return err
	}
	defer release()
	work := e
	if dryRun {
		work, err = cloneEngine(e)
		if err != nil {
			return err
		}
	}
	tr, err := work.Trace(positional[0], positional[1], opts)
	if err != nil {
		return err
	}
	if !dryRun {
		if err := a.saveState(work); err != nil {
			return err
		}
	}
	if a.JSON {
		return a.emitJSON(tr)
	}
	a.renderTrace(tr, explain, dryRun)
	return nil
}

func (a *App) cmdDNS(args []string) error {
	dryRun := false
	var positional []string
	for _, arg := range args {
		switch arg {
		case "--dry-run":
			dryRun = true
		default:
			if strings.HasPrefix(arg, "-") {
				return usageError("unknown dns flag %q\nusage: rodent dns <agent> <name> [--dry-run]", arg)
			}
			positional = append(positional, arg)
		}
	}
	if len(positional) != 2 {
		return usageError("dns needs an agent and a name\nusage: rodent dns <agent> <name> [--dry-run]")
	}
	e, release, err := a.loadState()
	if err != nil {
		return err
	}
	defer release()
	work := e
	if dryRun {
		work, err = cloneEngine(e)
		if err != nil {
			return err
		}
	}
	src, err := work.ResolveAgent(positional[0])
	if err != nil {
		return err
	}
	ans, err := work.LookupDNS(positional[0], positional[1])
	if err != nil {
		return err
	}
	if !dryRun {
		if err := a.saveState(work); err != nil {
			return err
		}
	}
	if a.JSON {
		return a.emitJSON(ans)
	}
	a.renderDNS(src, ans)
	return nil
}

// ---------------------------------------------------------------- firewall

func (a *App) cmdFirewall(args []string) error {
	if len(args) == 0 {
		return a.fwShow(nil)
	}
	switch args[0] {
	case "show", "ls", "list":
		return a.fwShow(args[1:])
	case "allow", "deny":
		return a.fwAdd(args[0], args[1:])
	case "enable", "disable":
		return a.fwToggle(args[0], args[1:])
	case "rm", "remove", "delete":
		return a.fwRemove(args[1:])
	case "move":
		return a.fwMove(args[1:])
	default:
		return usageError("unknown fw subcommand %q\nrun 'rodent help fw'", args[0])
	}
}

func (a *App) fwShow(args []string) error {
	lanFilter := ""
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
			return usageError("unknown flag %q\nusage: rodent fw show [lan] [--json]", arg)
		}
		if lanFilter != "" {
			return usageError("unexpected argument %q\nusage: rodent fw show [lan] [--json]", arg)
		}
		lanFilter = arg
	}
	e, release, err := a.loadState()
	if err != nil {
		return err
	}
	defer release()
	topo := &e.State.Topology
	if lanFilter != "" {
		lan := topo.Lan(lanFilter)
		if lan == nil {
			var ids []string
			for _, l := range topo.Lans {
				ids = append(ids, l.ID)
			}
			return fmt.Errorf("unknown lan %q (lans: %s)", lanFilter, strings.Join(ids, ", "))
		}
		if a.JSON {
			return a.emitJSON(lan)
		}
		a.renderLanPolicy(lan, topo.Site(lan.SiteID))
		return nil
	}
	if a.JSON {
		return a.emitJSON(topo.Lans)
	}
	for i := range topo.Lans {
		if i > 0 {
			fmt.Fprintln(a.Out)
		}
		a.renderLanPolicy(&topo.Lans[i], topo.Site(topo.Lans[i].SiteID))
	}
	return nil
}

func (a *App) fwAdd(action string, args []string) error {
	var positional []string
	nr := engine.NewRule{Action: action}
	top := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			positional = append(positional, arg)
			continue
		}
		name, inline, hasInline := splitFlagArg(arg)
		needVal := func() (string, error) {
			if hasInline {
				return inline, nil
			}
			if i+1 >= len(args) {
				return "", usageError("%s requires a value", name)
			}
			i++
			return args[i], nil
		}
		switch name {
		case "--from":
			v, err := needVal()
			if err != nil {
				return err
			}
			nr.From = v
		case "--to":
			v, err := needVal()
			if err != nil {
				return err
			}
			nr.To = v
		case "--proto":
			v, err := needVal()
			if err != nil {
				return err
			}
			nr.Protocol = v
		case "--port":
			v, err := needVal()
			if err != nil {
				return err
			}
			if v == "any" || v == "*" {
				nr.Port = 0
			} else {
				n, err := strconv.Atoi(v)
				if err != nil || n < 1 || n > 65535 {
					return usageError("--port expects 1-65535 or any")
				}
				nr.Port = n
			}
		case "--note":
			v, err := needVal()
			if err != nil {
				return err
			}
			nr.Note = v
		case "--top":
			top = true
		default:
			return usageError("unknown fw %s flag %q\nrun 'rodent help fw'", action, arg)
		}
	}
	if len(positional) != 2 {
		return usageError("usage: rodent fw %s <lan> <egress|ingress> --from SEL --to SEL [--proto P] [--port N] [--note TEXT] [--top]", action)
	}
	if nr.From == "" || nr.To == "" {
		return usageError("fw %s requires both --from and --to selectors", action)
	}
	nr.Top = top
	e, release, err := a.loadState()
	if err != nil {
		return err
	}
	defer release()
	rule, err := e.AddRule(positional[0], positional[1], nr)
	if err != nil {
		return err
	}
	if err := a.saveState(e); err != nil {
		return err
	}
	total := len(*e.State.Topology.Lan(positional[0]).Chain(positional[1]))
	pos := total
	if nr.Top {
		pos = 1
	}
	if a.JSON {
		return a.emitJSON(map[string]any{"rule": rule, "lan": positional[0], "chain": positional[1], "position": pos, "total": total})
	}
	act := a.actionLabel(rule.Action)
	fmt.Fprintf(a.Out, "%s  %s  %s  %s\n", a.Pal.greenBold("added "+rule.ID), act, a.Pal.dim(positional[1]+"@"+positional[0]), model.RuleSummary(*rule))
	fmt.Fprintf(a.Out, "  %s\n", a.Pal.dim(fmt.Sprintf("position %d of %d · hits 0 · enabled", pos, total)))
	if rule.Note != "" {
		fmt.Fprintf(a.Out, "  %s\n", a.Pal.dim("note: "+rule.Note))
	}
	return nil
}

func (a *App) fwToggle(action string, args []string) error {
	if len(args) != 1 {
		return usageError("usage: rodent fw %s <rule>", action)
	}
	enable := action == "enable"
	e, release, err := a.loadState()
	if err != nil {
		return err
	}
	defer release()
	rule, err := e.SetRuleEnabled(args[0], enable)
	if err != nil {
		return err
	}
	if err := a.saveState(e); err != nil {
		return err
	}
	if a.JSON {
		return a.emitJSON(rule)
	}
	state := a.Pal.yellow("disabled")
	if enable {
		state = a.Pal.green("enabled")
	}
	fmt.Fprintf(a.Out, "rule %s %s  %s  %s\n", a.Pal.bold(rule.ID), state, a.actionLabel(rule.Action), model.RuleSummary(*rule))
	return nil
}

func (a *App) fwRemove(args []string) error {
	if len(args) != 1 {
		return usageError("usage: rodent fw rm <rule>")
	}
	e, release, err := a.loadState()
	if err != nil {
		return err
	}
	defer release()
	removed, err := e.RemoveRule(args[0])
	if err != nil {
		return err
	}
	if err := a.saveState(e); err != nil {
		return err
	}
	if a.JSON {
		return a.emitJSON(removed)
	}
	fmt.Fprintf(a.Out, "removed rule %s  %s  %s\n", a.Pal.bold(removed.ID), a.actionLabel(removed.Action), model.RuleSummary(*removed))
	return nil
}

func (a *App) fwMove(args []string) error {
	if len(args) != 2 {
		return usageError("usage: rodent fw move <rule> <up|down|top|bottom>")
	}
	e, release, err := a.loadState()
	if err != nil {
		return err
	}
	defer release()
	rule, pos, err := e.MoveRule(args[0], args[1])
	if err != nil {
		return err
	}
	if err := a.saveState(e); err != nil {
		return err
	}
	lan, chain, _, _ := e.State.Topology.FindRule(rule.ID)
	total := 0
	if lan != nil {
		total = len(*lan.Chain(chain))
	}
	if a.JSON {
		return a.emitJSON(map[string]any{"rule": rule, "position": pos, "total": total})
	}
	fmt.Fprintf(a.Out, "moved rule %s to position %d of %d in %s@%s  %s\n",
		a.Pal.bold(rule.ID), pos, total, chain, lan.ID, model.RuleSummary(*rule))
	return nil
}

// ---------------------------------------------------------------- WAN

type wanView struct {
	model.WanLink
	Stats engine.LinkStats `json:"stats"`
}

func (a *App) cmdWan(args []string) error {
	if len(args) == 0 {
		return a.wanShow(nil)
	}
	switch args[0] {
	case "show", "ls", "list":
		return a.wanShow(args[1:])
	case "up", "down":
		return a.wanSet(args[0], args[1:])
	default:
		return usageError("unknown wan subcommand %q\nrun 'rodent help wan'", args[0])
	}
}

func (a *App) wanShow(args []string) error {
	if err := ensureNoExtra(args, "usage: rodent wan [show] [--json]"); err != nil {
		return err
	}
	e, release, err := a.loadState()
	if err != nil {
		return err
	}
	defer release()
	views := make([]wanView, 0, len(e.State.Topology.WanLinks))
	for _, l := range e.State.Topology.WanLinks {
		views = append(views, wanView{WanLink: l, Stats: e.State.Runtime.LinkStats[l.ID]})
	}
	if a.JSON {
		return a.emitJSON(views)
	}
	if len(views) == 0 {
		fmt.Fprintln(a.Out, "no WAN peerings configured")
		return nil
	}
	for i, v := range views {
		if i > 0 {
			fmt.Fprintln(a.Out)
		}
		status := a.Pal.redBold("DOWN")
		if v.Status == "up" {
			status = a.Pal.greenBold("UP")
		}
		peerA, peerB := v.ASiteID, v.BSiteID
		fmt.Fprintf(a.Out, "%s  %s  %s\n", a.Pal.bold(v.ID), padRight(status, 4), a.Pal.dim(fmt.Sprintf("cost %d", v.Cost)))
		fmt.Fprintf(a.Out, "  %s %s ↔ %s %s   %s\n", peerA, v.AIP, peerB, v.BIP, a.Pal.dim("overlay "+v.OverlayCIDR))
		flowWord := "flows"
		if v.Stats.Flows == 1 {
			flowWord = "flow"
		}
		fmt.Fprintf(a.Out, "  %s\n", a.Pal.dim(fmt.Sprintf("%d %s · %d packets · %s", v.Stats.Flows, flowWord, v.Stats.Packets, humanBytes(v.Stats.Bytes))))
		if v.Note != "" {
			fmt.Fprintf(a.Out, "  %s\n", v.Note)
		}
	}
	return nil
}

func (a *App) wanSet(direction string, args []string) error {
	if len(args) != 1 {
		return usageError("usage: rodent wan %s <link>", direction)
	}
	status := "up"
	if direction == "down" {
		status = "down"
	}
	e, release, err := a.loadState()
	if err != nil {
		return err
	}
	defer release()
	ch, err := e.SetWanStatus(args[0], status)
	if err != nil {
		return err
	}
	if ch.Changed {
		if err := a.saveState(e); err != nil {
			return err
		}
	}
	if a.JSON {
		return a.emitJSON(ch)
	}
	label := fmt.Sprintf("%s (%s)", ch.Link.ID, ch.Link.Name)
	if !ch.Changed {
		fmt.Fprintf(a.Out, "wan %s is already %s\n", label, a.Pal.bold(strings.ToUpper(status)))
		return nil
	}
	if status == "up" {
		fmt.Fprintf(a.Out, "%s wan %s  %s — %d route entries installed\n",
			a.Pal.greenBold("UP  "), label, a.Pal.green("reachable"), ch.RoutesAffected)
	} else {
		fmt.Fprintf(a.Out, "%s wan %s  %s — %d route entries withdrawn, %d flows purged\n",
			a.Pal.redBold("DOWN"), label, a.Pal.red("cut"), ch.RoutesAffected, ch.FlowsPurged)
	}
	return nil
}

func (a *App) actionLabel(action string) string {
	if action == "allow" {
		return a.Pal.greenBold("ALLOW")
	}
	return a.Pal.redBold("DENY")
}
