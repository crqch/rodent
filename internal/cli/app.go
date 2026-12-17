// Package cli implements the rodent command-line front end: state handling,
// human and JSON rendering, and the emulator commands.
package cli

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// Version is the operator CLI version; release builds override it with -ldflags.
var Version = "0.1.0-beta.1"

// App carries process-wide options into command handlers.
type App struct {
	Out       io.Writer
	Err       io.Writer
	StatePath string
	JSON      bool
	Pal       palette
	Now       func() time.Time
}

type usageErr struct{ msg string }

func (e usageErr) Error() string { return e.msg }

func usageError(format string, args ...any) error {
	return usageErr{msg: fmt.Sprintf(format, args...)}
}

// Run is the CLI entry point. It returns the process exit code:
// 0 success (including blocked flows), 1 runtime error, 2 usage error.
func Run(args []string, out, errOut io.Writer, now func() time.Time) int {
	statePath := ""
	jsonOut := false
	noColor := false
	forceColor := false
	help := false
	rest := []string{}

	// Command flags that consume the following argument. Values of these
	// flags must never be mistaken for global flags (e.g. --data "--json").
	valueFlags := map[string]bool{
		"--data": true, "-d": true, "--port": true, "--proto": true, "--ttl": true,
		"--from": true, "--to": true, "--note": true, "--site": true,
		"-n": true, "--last": true, "--kind": true, "--agent": true,
		"--out": true, "--name": true,
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--json":
			jsonOut = true
		case arg == "--no-color":
			noColor = true
		case arg == "--color":
			forceColor = true
		case arg == "--help" || arg == "-h":
			help = true
		case arg == "--state":
			if i+1 >= len(args) {
				fmt.Fprintln(errOut, "rodent: --state requires a path")
				return 2
			}
			i++
			statePath = args[i]
		case strings.HasPrefix(arg, "--state="):
			statePath = strings.TrimPrefix(arg, "--state=")
		case valueFlags[arg]:
			rest = append(rest, arg)
			if i+1 < len(args) {
				rest = append(rest, args[i+1])
				i++
			}
		default:
			rest = append(rest, arg)
		}
	}

	app := &App{
		Out: out, Err: errOut, StatePath: statePath, JSON: jsonOut, Now: now,
		Pal: palette{on: colorEnabled(out, noColor, forceColor)},
	}
	if app.Now == nil {
		app.Now = time.Now
	}

	if help {
		topic := ""
		if len(rest) > 0 {
			topic = rest[0]
		}
		if !app.printHelp(topic) {
			return 2
		}
		return 0
	}
	if len(rest) == 0 {
		app.printHelp("")
		return 0
	}
	cmd := rest[0]
	cmdArgs := rest[1:]
	if cmd == "help" {
		topic := ""
		if len(cmdArgs) > 0 {
			topic = cmdArgs[0]
		}
		if !app.printHelp(topic) {
			return 2
		}
		return 0
	}

	var err error
	switch cmd {
	case "version", "--version":
		if err = ensureNoExtra(cmdArgs, "usage: rodent version"); err == nil {
			fmt.Fprintf(app.Out, "rodent %s\n", Version)
		}
	case "init":
		err = app.cmdInit(cmdArgs)
	case "apply":
		err = app.cmdApply(cmdArgs)
	case "reset":
		err = app.cmdReset(cmdArgs)
	case "status":
		err = app.cmdStatus(cmdArgs)
	case "map", "topology":
		err = app.cmdMap(cmdArgs)
	case "trace":
		err = app.cmdTrace(cmdArgs)
	case "dns":
		err = app.cmdDNS(cmdArgs)
	case "routes", "route":
		err = app.cmdRoutes(cmdArgs)
	case "fdb":
		err = app.cmdFDB(cmdArgs)
	case "arp":
		err = app.cmdARP(cmdArgs)
	case "flows", "conntrack":
		err = app.cmdFlows(cmdArgs)
	case "fw", "firewall":
		err = app.cmdFirewall(cmdArgs)
	case "reach", "reachability", "audit":
		err = app.cmdReach(cmdArgs)
	case "wan":
		err = app.cmdWan(cmdArgs)
	case "log", "events":
		err = app.cmdLog(cmdArgs)
	case "monitor":
		err = app.cmdMonitor(cmdArgs)
	default:
		err = usageError("unknown command %q\nrun 'rodent help' to see available commands", cmd)
	}
	if err == nil {
		return 0
	}
	var ue usageErr
	if errors.As(err, &ue) {
		fmt.Fprintf(app.Err, "%s\n", app.Pal.redBold("rodent: "+ue.msg))
		return 2
	}
	fmt.Fprintf(app.Err, "%s %v\n", app.Pal.redBold("rodent:"), err)
	return 1
}

var rootHelp = `rodent ` + Version + ` — a userspace network emulator for agent workflows

Every agent is a host on a VLAN, every tool is a TCP/UDP service, and every
request is a packet routed through L2 switches, TTL-decrementing edge routers,
stateful firewall chains, WAN peerings, conntrack, and a split-horizon DNS
resolver. Default deny everywhere.

USAGE
  rodent [--state <path>] [--json] [--no-color] <command> [arguments]

NETWORK
  map [--json]                  sites, VLANs, hosts, addresses, and WAN links
  status [--json]               state file and runtime summary
  routes [--site ID] [--json]   edge router RIBs (connected + WAN routes)
  fdb [--site ID] [--json]      switch forwarding tables learned from frames
  arp [--json]                  ARP caches learned by hosts
  wan [show] [--json]           WAN link status, overlay addresses, counters
  wan up|down <link>            toggle a peering (withdraws routes, purges flows)

TRAFFIC
  trace <agent> <dst> [options] route one request and print the hop trace
      --data TEXT               payload (default "ping")
      --port N                  override the destination port
      --proto tcp|udp           override the destination protocol
      --ttl N                   initial IP TTL (default 64)
      --explain                 show every firewall rule evaluated
      --dry-run                 simulate without changing state
  dns <agent> <name> [--dry-run] resolve through the emulated resolver
  reach [--agent NAME] [--all] [--json]
                                dry-run what every agent can reach right now
  flows [--agent NAME] [--json]  conntrack table (ESTABLISHED sessions)
  log [-n N] [--kind KIND] [--json] recent events
  monitor [--from-now]          follow new events as other commands run

FIREWALL
  fw [show] [lan] [--json]      ordered egress/ingress chains per VLAN
  fw allow|deny <lan> <egress|ingress> --from SEL --to SEL
      [--proto any|tcp|udp|icmp] [--port N] [--note TEXT] [--top]
  fw enable|disable <rule>      toggle a rule without deleting it
  fw move <rule> <up|down|top|bottom>
  fw rm <rule>                  delete a rule

LIFECYCLE
  init [--force] [--out FILE]   write the built-in lab to rodent.net and apply it
  apply <manifest>              compile a .net manifest and reset runtime state
  reset                         re-apply the manifest snapshot stored in state
  version                       print version
  help [command]                this help, or detailed help for one command

Selectors:  any | agent:<id> | tool:<id> | lan:<id> | site:<id> | <ip>[/<prefix>]
State:      .rodent/state.json (or $RODENT_STATE, or --state <path>)
`

var commandHelp = map[string]string{
	"init": `rodent init [--force] [--out FILE]

Write the built-in lab manifest (agentnet.net) to FILE (default: ./rodent.net)
and apply it to the state file. Refuses to overwrite an existing file unless
--force is passed.

Options:
  --force       overwrite an existing manifest file
  --out FILE    write the manifest to FILE instead of ./rodent.net
`,
	"apply": `rodent apply <manifest>

Compile a .net topology manifest, validate it, and replace the current topology
and runtime tables (flows, FDB, ARP, DNS cache, events, counters). The manifest
text is stored in the state file so 'rodent reset' can re-apply it later.

Manifest blocks: site, lan, agent, tool, firewall, wan. See lab/agentnet.net.
`,
	"reset": `rodent reset

Re-apply the manifest snapshot stored in the state file. Policies changed with
'rodent fw' commands are discarded; FDB, ARP, flows, DNS cache, counters, and
events are cleared.
`,
	"status": `rodent status [--json]

Show the state file, manifest snapshot, topology counts, firewall rule counts
and hits, and runtime table sizes.
`,
	"map": `rodent map [--json]

Print the lab as a tree: each site (AS, DNS zone), its VLAN-backed LANs with
gateway addresses, agents and tools with IP/port/FQDN, DNS aliases, and WAN
peerings with overlay endpoints. --json prints the full topology object.
`,
	"routes": `rodent routes [--site ID] [--json]

Print edge router RIBs. Codes:
  C  connected VLAN prefix on a local subinterface (vlanN)
  B  peer prefix learned from a WAN link, with next hop, AS path, and metric
Down WAN links withdraw the peer's routes from both endpoints' RIBs.
`,
	"fdb": `rodent fdb [--site ID] [--json]

Print switch forwarding tables learned from the source MACs of frames that
actually traversed the emulated switches. Ports are host IDs or "trunk" for
the edge router.
`,
	"arp": `rodent arp [--json]

Print ARP caches populated as hosts resolve next hops (destination hosts on the
same VLAN, or the VLAN gateway when traffic is routed).
`,
	"flows": `rodent flows [--agent NAME] [--json]

Print the conntrack table. Entries are created only for delivered requests and
stay ESTABLISHED for five minutes; return traffic is matched by conntrack
without re-evaluating firewall rules. Flows that used a WAN link are purged
when that link goes down.
`,
	"trace": `rodent trace <agent> <destination> [options]

Resolve the destination through DNS, build a real Ethernet/802.1Q/IPv4/TCP or
UDP frame with valid checksums, and walk it through the source egress chain,
VLAN switch, edge routers, WAN peering (if any), destination ingress chain,
listener check, service handler, and conntrack.

Destinations are resolved like a host with search domain <site-domain> and
ndots=2: "web.search" tries web.search.<your-site-domain>; remote sites need an
FQDN such as "reviewer.northstar.rodent" or an IP address literal.

Options:
  -d, --data TEXT     payload (default "ping", max 1024 bytes)
      --port N        override destination port
      --proto tcp|udp override destination protocol
      --ttl N         initial TTL 1-255 (default 64)
      --explain       print every firewall rule evaluated for each FW step
      --dry-run       simulate on a copy; state is not modified
      --json          print the complete trace object

Exit status is 0 for both delivered and blocked verdicts; inspect verdict/code
in the output or JSON. Errors (bad agent, unowned IP literal, bad flags) exit 1.
`,
	"reach": `rodent reach [--agent NAME] [--all] [--json]

Dry-run an agent → host probe for every pair against a private clone of the
current state (firewall rules, VLAN boundaries, WAN link status, DNS). State
is never modified, so counters, caches, flows, and events stay untouched.

By default only ALLOW rows are printed, with each agent's reachable target
count. --all lists DENY rows too, naming the rule (egress/ingress) or stage
that blocked the probe. --json returns the full matrix.
`,
	"dns": `rodent dns <agent> <name> [--dry-run] [--json]

Resolve a name as seen from an agent's LAN resolver (the VLAN gateway on :53).
Relative names with fewer than two dots try the agent's site search domain
first (ndots=2); FQDNs and trailing-dot names are absolute. Each site is
authoritative for its own zone and serves local CNAME aliases. Positive answers
are cached for 60 seconds. Remote zones are known to the resolver even when a
WAN link is down; the forward path then fails at routing.
`,
	"fw": `rodent fw <subcommand>

  fw [show] [lan] [--json]
      Print ordered chains (egress, ingress, implicit default deny) with
      positions, rule IDs, hit counters, enabled state, and notes.

  fw allow|deny <lan> <egress|ingress> --from SEL --to SEL
        [--proto any|tcp|udp|icmp] [--port N] [--note TEXT] [--top]
      Append a rule (or prepend with --top). Rule IDs are <lan>-eg-NN or
      <lan>-in-NN. First enabled match wins; no match means deny.

  fw enable|disable <rule>
  fw move <rule> <up|down|top|bottom>
  fw rm <rule>

Every flow is evaluated against the source VLAN's egress chain. A flow that
crosses a VLAN or site boundary is additionally evaluated against the
destination VLAN's ingress chain. Intra-VLAN flows do not hit ingress.
`,
	"wan": `rodent wan [show|up|down] ...

  wan [show] [--json]   link status, overlay endpoints, stats, notes
  wan up <link>         bring a link up (id or name), install peer routes
  wan down <link>       cut a link: withdraw peer routes and purge conntrack
                        flows that used it

Overlay links are /30 point-to-point peerings: the A end is network+1 and the
B end is network+2. A site pair can have at most one link. Peer sites are not
transit ASes; traffic only crosses a direct peering.
`,
	"log": `rodent log [-n N] [--kind KIND] [--json]

Print recent events in chronological order (default last 20). Kinds: flow, dns,
policy, wan. Verdicts: delivered, blocked, resolved, failed, info.
`,
	"monitor": `rodent monitor [--from-now]

Follow the state file and print events as other rodent commands append them.
Existing history is shown (last five events) unless --from-now is passed. Stop
with Ctrl-C. If the state is re-applied or reset, a marker is printed and
following resumes from the new event log.
`,
	"version": `rodent version

Print the rodent version.
`,
	"help": `rodent help [command]

Print top-level help or detailed help for one command. 'rodent <command> --help'
is equivalent.
`,
}

func (a *App) printHelp(topic string) bool {
	if topic == "" {
		fmt.Fprint(a.Out, rootHelp)
		return true
	}
	if topic == "topology" {
		topic = "map"
	}
	if topic == "firewall" {
		topic = "fw"
	}
	if topic == "events" || topic == "log" {
		topic = "log"
	}
	if topic == "conntrack" {
		topic = "flows"
	}
	if topic == "reachability" || topic == "audit" {
		topic = "reach"
	}
	if text, ok := commandHelp[topic]; ok {
		fmt.Fprint(a.Out, text)
		return true
	}
	fmt.Fprintf(a.Err, "rodent: no help for unknown command %q\n", topic)
	return false
}
