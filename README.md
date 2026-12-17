<img src="assets/icon.svg" width="56" height="56" align="right" alt="">

# rodent

> **Status: `v0.1.0-beta.2` — beta release.** Experimental research software; network models, configs, state files, and APIs may change before 0.2.0. It is not a kernel sandbox. See [SECURITY.md](SECURITY.md), [CHANGELOG.md](CHANGELOG.md), and the [beta release notes](docs/releases/v0.1.0-beta.2.md).

**A userspace network emulator for agent workflows.** Agents are hosts on VLANs, tools are services, and every request is a packet that has to earn its way through egress filters, 802.1Q switch ports, edge routers, WAN peerings, and destination ingress filters. Default deny.

`rodent` is an experiment in transferring familiar network machinery to agent permissions and tool use. Instead of a flat list of "enabled tools", an agent's world is a routed network: it can only talk to what its VLAN, its firewall chain, the routing table, and the active WAN peerings allow. The project is deliberately a systems emulator (small binaries, a state file, a CLI, and a packet-forwarding core), not a hosted web control plane. The interactive client is the terminal-native Rust TUI **`rodent-agent`** (`ratatui` + `crossterm`): it owns the live conversation loop, streams model output, and drives the same `rodentd` policy gate and tool adapters; see [docs/RUST_AGENT.md](docs/RUST_AGENT.md). The Go `rodent-harness run`/`validate` CLI remains as a reference harness with a scripted zero-key demo mode.

The repository contains four cooperating binaries:

- **`rodent`** — the emulator and operator CLI: topology, trace, firewall, WAN, DNS, conntrack, reachability, monitor.
- **`rodentd`** — a Unix-socket data-plane gateway. Harnesses can submit `authorize`/`complete` requests; admin operations stay in the operator CLI.
- **`rodent-agent`** — the terminal-native Rust agent client: full-screen streaming TUI, OpenAI-compatible live model runs, `rodentd` policy client, real tool adapters, budgets, cancellation, and JSONL transcripts.
- **`rodent-harness`** — Go reference agent loop (OpenCode Go / OpenAI-compatible Chat Completions by default) with the same authorize-before-execute gating, transcript shape, adapters, and scripted `--demo` mode.

```
$ rodent trace scout web.search --data "rust async runtimes"
TRACE fl-000001  scout@atlas 10.10.10.21:49152 → web.search@atlas 10.10.10.101:443/tcp
  DNS   web.search.atlas.rodent = 10.10.10.101  zone atlas.rodent · ttl 60s · cache miss
  FW    ALLOW research-eg-01 · egress@research  agent:scout → tool:web.search tcp/443 — Scout may search the web
  ARP   scout: 10.10.10.101 is-at 02:42:0a:0a:0a:65  ARP miss, resolved and cached
  L2    sw-atlas vlan 10 · scout → web.search  FDB miss, flooded in VLAN 10; accepted by web.search
  TCP   3-way handshake · request · reply · 4-way close  8 packets · SYN, SYN-ACK, ACK, PSH, PSH, FIN-ACK, FIN-ACK, ACK · seq 1
  SVC   web.search executed (synthetic)  reply: 5 synthetic results for "rust async runtimes" (top hit: docs-1.example).
  CT    flow fl-000001 ESTABLISHED  return traffic matched as ESTABLISHED for 5m

DELIVERED  fl-000001  ttl 64 · 8 packets · 19 B → 72 B
  reply  5 synthetic results for "rust async runtimes" (top hit: docs-1.example).
  path research vlan 10 (L2) · rules research-eg-01 (egress)
```

---

## Quick start

Requirements: **Go 1.24+** on a Unix-like OS (the state file lock uses `flock`) for the Go binaries and reference CLI; the Rust terminal client additionally needs a stable Rust toolchain (Unix-like OS; pinned in `rust/rust-toolchain.toml`). The Go module has no third-party dependencies; Rust crates are pinned in `rust/Cargo.lock`.

```sh
# install binaries into $(go env GOPATH)/bin
go install github.com/crqch/rodent/cmd/rodent@latest
go install github.com/crqch/rodent/cmd/rodentd@latest
go install github.com/crqch/rodent/cmd/rodent-harness@latest

# or build from a checkout:
make build                 # builds bin/rodent, bin/rodentd, bin/rodent-harness
./bin/rodent map           # first run auto-initializes .rodent/state.json
./bin/rodent trace scout web.search --data "rust async runtimes"
./bin/rodent reach         # dry-run audit: what can every agent reach right now?
```

Or run without building: `go run ./cmd/rodent map`.

### Go reference CLI zero-key demo (no API key, no model cost)

Every experiment config includes scripted `demo_turns`. `--demo` replays those turns through the **same** `rodentd` policy, transcripts, budgets, and tool adapters—no provider account or key is needed:

```sh
./bin/rodent reset
./bin/rodentd &       # Unix socket .rodent/rodentd.sock
./bin/rodent-harness run --demo --config experiments/configs/scout-research.json
./bin/rodent-harness run --demo --config experiments/configs/builder-workspace.json
./bin/rodent-harness run --demo --config experiments/configs/reviewer-guardrail.json
./bin/rodent-harness run --demo --config experiments/configs/oncall-wan.json   # message gets LINK_DOWN
./bin/rodent wan up incident-bridge
./bin/rodent-harness run --demo --config experiments/configs/oncall-wan.json   # message now delivered
```

`--demo` uses the built-in scripted provider (`model.provider: "demo"`, model label `demo-scripted`, synthetic 120 tokens per turn, `$0.0000` allowance) and never contacts a model API. The Builder demo runs real workspace tools and `go test`; the Reviewer demo proves a real `fs.write` adapter is blocked with `EGRESS_DENY` by `build-eg-10` and never executes. See [`experiments/README.md`](experiments/README.md) for expected outcomes and transcripts. Running the Builder/Reviewer demos requires `go` on `PATH` for the `go test` adapter (`cmd.run`).

### Terminal agent client (`rodent-agent`, Rust TUI)

`rodent-agent` is a full-screen alternate-screen terminal TUI (not a browser dashboard or demo gallery). It is **live-model only**: each prompt calls the configured OpenAI-compatible Chat Completions endpoint (streaming SSE when available), streams text into the conversation, and routes every tool call through `rodentd` before any adapter can execute. Rust owns the agent loop, policy client, adapters, budgets, cancellation, session messages, and per-run JSONL transcripts directly.

```sh
make rust-build          # cargo build --release -p rodent-agent; installs bin/rodent-agent
# or: cargo run --manifest-path rust/Cargo.toml -p rodent-agent

./bin/rodent reset
./bin/rodentd &          # Unix socket .rodent/rodentd.sock
./bin/rodent-agent       # configless: launches directly into a session
```

No config file is needed. `rodent-agent` launches with a built-in **Builder** profile (the default lab's coding agent) working in the current directory, with `repo_read`, `repo_write`, `repo_list`, `ci_run` (allowlisted commands such as `go test ./...` and common shell/file tools), and `artifact_store` mapped to their default-lab policy services. Session history is saved under `.rodent/runs/sessions/` and the most recent session for the current agent/workspace is resumed automatically on launch; `/new` starts fresh, `/sessions` lists saved sessions, and `/resume <number|id>` switches sessions. Pass optional `--config <strict harness config>` for a specialized profile (for example `experiments/configs/scout-research.json` or `oncall-wan.json`), or `--new` to force a fresh session.

Type a prompt and press **Enter**; `/help` shows keys and commands. Highlights:

- **Compact transcript by default:** user prompts, assistant text, one-line collapsed tool rows (`▸ ✓ repo_read hello.txt`, `▸ ✗ web_search x · EGRESS_DENY`), and a single run summary line. Policy details, arguments, trace steps/rule evaluations, completion, timing, output, and run stats stay hidden until expanded.
- **Click to expand:** click a tool call row or run summary to toggle its details inline; the mouse wheel scrolls. For keyboard use, **Tab** / **Shift+Tab** selects a tool call and **Enter** (with an empty prompt) toggles its expansion; **Esc** cancels an active run or clears selection. The header/status chrome is intentionally minimal.
- Persistent session history and prompt history; `/new`, `/sessions`, `/resume`, `/model`, `/tools`, `/status`, `/transcript`, `/quit`, and prompt editing/navigation are built in. **Ctrl+C** cancels an active run or quits when idle.
- Live key resolution matches the harness: `--api-key-file`/`model.api_key_file` (mode 0600, no env fallback), then `$<api_key_env>` (default `$OPENCODE_API_KEY`), then `~/.config/rodent/opencode.key` (mode 0600). Optional strict config parsing rejects unknown fields and `provider: "demo"`; `demo_turns` is accepted/validated for compatibility but never replayed.
- Workspace adapters (`fs.*`, `cmd.run`) keep the same confinement, allowlists, sanitized environment, timeouts, process-group cleanup, and caps; `http.fetch` keeps host allowlists, public-IP-only SSRF/DNS-rebinding guards, redirect revalidation, and output caps. `cmd.run`/`fs.*` still run as your OS user, not in a kernel sandbox.
- If `rodentd` is offline at launch, the header shows `offline` with a warning notice; tool calls fail closed until the daemon is running.

The unreleased browser workbench (`rodent-harness ui`) and its server/assets were removed in favor of this terminal client. See [docs/RUST_AGENT.md](docs/RUST_AGENT.md) for the complete key/command reference, config rules, policy/transcript semantics, adapter security notes, and test instructions.

Prebuilt archives and checksums are on the [GitHub Releases](https://github.com/crqch/rodent/releases) page; verify with `SHA256SUMS`. A container with the Go toolchain, the Rust terminal client, and demo scenarios is also included:

```sh
docker build -t rodent:beta .
docker run --rm -it rodent:beta
# inside (binaries and demo lab are in the working directory and PATH):
#   ./rodent reset
#   ./rodentd &
#   ./rodent-harness run --demo --config experiments/configs/scout-research.json
#   ./rodent-agent   # live key required; optional --config experiments/configs/scout-research.json
```

A Dev Container config lives in `.devcontainer/`.

`rodent init` writes the built-in lab to `./rodent.net` and applies it, so you have an editable manifest to play with. `rodent apply <file>` compiles a manifest and resets runtime state. `rodent reset` replays the manifest snapshot stored in the state file.

Runtime state lives in `.rodent/state.json` (override with `--state <path>` or `RODENT_STATE`). Global flags `--json`, `--no-color`, and `--color` work before or after the command. Run `rodent help <command>` for details on any command.

### A five-minute tour

```sh
# 1. A permitted local call, an explicitly denied call, and a VLAN hop into a sandbox.
rodent trace scout web.search --data "rust async runtimes"
rodent trace scout shell.exec
rodent trace scout sandbox.run --data "pytest -q"

# 2. Egress allows it, the WAN carries it, and Northstar's ingress stops it (default deny).
rodent trace synth artifact.store.northstar.rodent --data "weekly brief"

# 3. Open the destination door, then retry.
rodent fw allow build ingress --from agent:synth --to tool:artifact.store \
  --proto tcp --port 9000 --note "Publish research briefs"
rodent trace synth artifact.store.northstar.rodent --data "weekly brief"

# 4. Cut a WAN circuit: routes disappear and flows using it are purged.
rodent wan down research-to-build
rodent routes --site northstar
rodent trace scout reviewer.northstar.rodent

# 5. Bring the standby incident link up and send a request over it.
rodent wan up incident-bridge
rodent trace oncall synth.atlas.rodent --data "status?"

# 6. Inspect the network's memory.
rodent reach                       # ALLOW matrix under the current policy
rodent reach --agent synth --all   # include DENY rows with blocking rule/stage
rodent flows                       # conntrack table
rodent fdb                         # switch forwarding tables
rodent arp                         # ARP caches
rodent wan                         # link status and counters
rodent log -n 10                   # event history
```

In another terminal, `rodent monitor` follows the state file and prints events as the first terminal generates them.

---

## What is being emulated

| Network concept | In `rodent` |
|---|---|
| **Host** | An agent has an IPv4 address, a deterministic MAC (`02:42:` + IP octets), an FQDN, a role, and an inbox at TCP/7000. |
| **Service** | A tool is a TCP or UDP service at `<ip>:<port>` with a risk level, description, and synthetic reply template. |
| **LAN / VLAN** | Every LAN is a broadcast domain backed by one VLAN ID (1–4094) on its site's virtual switch. A site has one VLAN-aware switch and one edge router. Two VLANs on the same switch cannot reach each other at L2. |
| **Access / trunk ports** | Agent and tool ports are access ports; the router link is an 802.1Q trunk. Frames carry real 802.1Q tags, and a port rejects a frame whose VLAN does not match. |
| **L2 switch** | Learns source MACs into a per-VLAN forwarding database from frames that actually traverse it. Known destinations are unicast; unknown unicast is flooded within the VLAN and to the trunk. |
| **ARP** | Hosts learn next-hop MACs: the destination host on the same VLAN, or the VLAN gateway when traffic is routed. First use appears as an ARP step in the trace. |
| **Router / RIB** | Each site has an AS number and an edge router. Its RIB contains connected VLAN prefixes (`C`) and peer routes learned from active WAN links (`B`). Lookup is longest-prefix match; forwarding decrements TTL and recomputes the IPv4 checksum. |
| **WAN peering** | A bilateral point-to-point `/30` overlay between two sites (A = network+1, B = network+2). Links are up or down, have an integer cost, and are not transit links. Downing a link withdraws both endpoints' routes from the RIBs and purges conntrack flows that used it. |
| **Firewall** | Every LAN has ordered `egress` and `ingress` chains. First enabled match wins; no match is an implicit default deny. Rules have allow/deny, selectors, protocol, port, note, enabled state, and hit counters. |
| **Conntrack** | Delivered requests create `ESTABLISHED` flows for five minutes. Return traffic is matched by conntrack without re-evaluating firewall rules. Blocked requests never enter conntrack. |
| **DNS** | Each site is authoritative for its own zone (`<site>.rodent`, or a custom domain). Resolvers use the VLAN gateway on `:53`, a search domain with `ndots=2`, zone-local CNAME aliases, and a 60-second positive cache. |
| **TTL** | Real IP TTL is encoded in every frame. Intra-VLAN traffic never hits a router (TTL unchanged), inter-VLAN traffic crosses one router (64→63), and cross-site traffic crosses two edge routers (64→62). TTL 1 dies at the source edge; TTL 2 crosses the WAN and dies at the destination edge. |

### Firewall evaluation order

1. **DNS** — resolve the destination name (or accept a literal IP).
2. **Source egress chain** — evaluated for every request, including intra-VLAN traffic.
3. **Switching and routing**:
   - same VLAN: switched at L2; no ingress chain, no router, no TTL decrement;
   - different VLAN in the same site: routed by the edge router; destination LAN ingress chain evaluated; one TTL decrement;
   - different site: source edge router forwards over the active WAN peering, destination ingress chain evaluated, destination edge router forwards into the destination VLAN; two TTL decrements.
4. **Listener check** — after a rule allows the flow, the destination must actually have a listener for that protocol and port (otherwise `PORT_UNREACHABLE`).
5. **Delivery and conntrack** — allowed flows get a reply, an `ESTABLISHED` entry, and an event.

Selectors accepted by firewall rules (and validated at compile/insert time):

```
any
agent:<id>        tool:<id>
lan:<id>          site:<id>
<ipv4>            <ipv4>/<prefix>
```

---

## Guided experiments on the default lab

The built-in lab ([`lab/agentnet.net`](lab/agentnet.net)) has three independent sites, four VLAN-backed LANs, seven agents, twelve tools, 33 firewall rules, and three WAN links:

- **Atlas Research** (AS64512, `atlas.rodent`) runs `research` VLAN 10 (Scout, Synthesizer, Web Search, Team Notes, VLAN Shell) and `sandbox` VLAN 20 (Tinkerer, Sandbox Runner, Package Fetch). The shell is closed; untrusted execution lives across a VLAN boundary with its own ingress rule.
- **Northstar Build** (AS64513, `northstar.rodent`) runs `build` VLAN 30 (Builder, Reviewer, Repo Read, Repo Write, CI Runner, Artifact Store). Reviewers can read and run CI but are explicitly denied `repo.write`.
- **Meridian Ops** (AS64514, `meridian.rodent`) runs `ops` VLAN 40 (Deployer, On-call, Production Deploy, Metrics Read, Page On-call). On-call is explicitly denied `deploy.prod`.
- WAN links: `atlas-northstar` ("research-to-build", up), `northstar-meridian` ("release-corridor", up), and `atlas-meridian` ("incident-bridge", **down** at start).

Tools have synthetic replies; no real external calls happen. Public names like `docs-1.example` are invented.

### 1. Local allow, explicit deny, and rule-by-rule explanation

`scout → web.search` stays inside `research` VLAN 10. It is allowed by egress rule `research-eg-01`; because the destination is on the same VLAN, no ingress chain or router is involved and TTL stays 64. The first flow misses the ARP and FDB caches, so the switch floods the unknown unicast inside VLAN 10. The reply is synthetic, then conntrack keeps the flow for five minutes.

`--explain` prints every rule evaluated. Rules before the match show the field that did not match:

```sh
rodent trace scout web.search --explain
```

An explicit deny stops the packet at the source NIC. Nothing reaches the switch, no flow is created, and the deny rule's hit counter increments:

```
$ rodent trace scout shell.exec
TRACE fl-000002  scout@atlas 10.10.10.21:49153 → shell.exec@atlas 10.10.10.103:22/tcp
  DNS   shell.exec.atlas.rodent = 10.10.10.103  zone atlas.rodent · ttl 60s · cache miss
  FW    DENY research-eg-07 · egress@research  agent:scout → tool:shell.exec tcp/22 — Research never runs a shell in its own VLAN

BLOCKED  EGRESS_DENY  fl-000002
  scout → shell.exec.atlas.rodent blocked: EGRESS_DENY by research-eg-07
```

Also compare `scout → deploy.prod` (default denied at egress), `tinkerer → notes.store` (sandbox default deny), and `reviewer → repo.write` (explicit deny).

### 2. VLANs and the sandbox boundary

Scout may run untrusted code, but only in the sandbox VLAN. The request must pass the research egress chain *and* the sandbox ingress chain, then cross the edge router:

```
$ rodent trace scout sandbox.run --data "pytest -q"
TRACE fl-000003  scout@atlas 10.10.10.21:49154 → sandbox.run@atlas 10.10.20.101:8080/tcp
  DNS   sandbox.run.atlas.rodent = 10.10.20.101  zone atlas.rodent · ttl 60s · cache miss
  FW    ALLOW research-eg-05 · egress@research  agent:scout → tool:sandbox.run tcp/8080 — Scout runs untrusted code only in the sandbox VLAN
  ARP   scout: 10.10.20.1 is-at 02:42:0a:0a:14:01  ARP miss, resolved and cached
  L2    sw-atlas vlan 10 · scout → trunk  FDB miss, flooded to VLAN 10 ports + trunk; accepted by edge-atlas
  FW    ALLOW sandbox-in-01 · ingress@sandbox  agent:scout → tool:sandbox.run tcp/8080 — Scout may run untrusted code only inside sandbox
  L3    edge-atlas: 10.10.20.101 via vlan20  connected 10.10.20.0/24 · ttl 64→63
  L2    sw-atlas vlan 20 · trunk → sandbox.run  FDB miss, flooded in VLAN 20; accepted by sandbox.run
  TCP   3-way handshake · request · reply · 4-way close  8 packets · SYN, SYN-ACK, ACK, PSH, PSH, FIN-ACK, FIN-ACK, ACK · seq 3
  SVC   sandbox.run executed (synthetic)  reply: Sandbox job #3 finished: exit 0, 12 lines of output.
  CT    flow fl-000003 ESTABLISHED  return traffic matched as ESTABLISHED for 5m

DELIVERED  fl-000003  ttl 63 · 8 packets · 9 B → 52 B
  reply  Sandbox job #3 finished: exit 0, 12 lines of output.
  path research → edge-atlas → sandbox · rules research-eg-05 (egress) / sandbox-in-01 (ingress)
```

Notice the two L2 steps: VLAN 10 on the access side, VLAN 20 after the router, and TTL 63 because one router forwarded it. Tinkerer is isolated in the other direction: all of its egress is default-denied except its two sandbox tools, and `sandbox-eg-03` explicitly denies messaging research (`tinkerer → scout`).

### 3. Destination ingress and cross-site delivery

Synthesizer is allowed by Atlas egress rule `research-eg-04` to publish briefs to the Northstar artifact store. The WAN link is up and carries the SYN, but Northstar's ingress chain has no matching rule for `agent:synth`, so the packet is dropped at the far edge:

```
$ rodent trace synth artifact.store.northstar.rodent --data "weekly brief"
...
  L3    edge-atlas: 10.20.30.114 via wan:atlas-northstar  peer northstar AS64513 · next hop 100.64.0.2 · ttl 64→63
  WAN   atlas-northstar · UP  edge-atlas 100.64.0.1 → edge-northstar 100.64.0.2 · overlay 100.64.0.0/30 · ttl 63
  FW    DENY default · ingress@build  no matching rule after 2 evaluated (default deny)

BLOCKED  INGRESS_DENY  fl-000004
  synth → artifact.store.northstar.rodent blocked: INGRESS_DENY at ingress@build (default deny)
```

Rule order matters: `rodent fw allow ...` appends before the implicit deny, `--top` prepends. Add the door and retry:

```sh
rodent fw allow build ingress --from agent:synth --to tool:artifact.store \
  --proto tcp --port 9000 --note "Publish research briefs"
rodent trace synth artifact.store.northstar.rodent --data "weekly brief"
```

The flow is now delivered over `atlas-northstar` with TTL 62. `rodent wan` shows the link counters move, including the SYN that was dropped at ingress earlier. Cross-site names need an FQDN (`artifact.store.northstar.rodent`) or an IP literal; the search-domain rule below explains why.

### 4. DNS: search domains, aliases, and remote zones

Each agent resolves through its VLAN gateway (`10.10.10.1:53` for research). Relative names with fewer than two dots try the agent's site domain first (`ndots=2`):

```sh
rodent dns scout search                    # CNAME search.atlas.rodent → web.search.atlas.rodent
rodent dns scout web.search                # qualified to web.search.atlas.rodent
rodent dns scout reviewer                  # NXDOMAIN reviewer.atlas.rodent
rodent dns scout reviewer.northstar.rodent # absolute FQDN, remote zone via atlas-northstar
rodent dns oncall page                     # CNAME page.meridian.rodent → pager.send.meridian.rodent
rodent dns scout 10.10.10.102              # literal IP, no query
```

A short single-label name never leaves the local search domain; use `reviewer.northstar.rodent` or `synth.atlas.rodent` to cross sites. Positive answers are cached for 60 seconds, so repeated lookups show `cache hit` and a falling TTL.

The resolver knows the zones of remote sites even when their WAN link is down. That is intentional: name resolution is decoupled from forwarding, so a data-plane failure shows up as a routing error (`LINK_DOWN`) rather than masking itself as a DNS error. `rodent dns oncall synth.atlas.rodent` resolves immediately; the trace to it then fails at `edge-meridian` while `incident-bridge` is down.

### 5. WAN peerings: withdraw routes, purge flows

Each site pair has at most one `/30` overlay link. While a link is up, each endpoint's edge router installs routes to the peer's VLAN prefixes; when it goes down, those routes disappear and conntrack entries that used the link are purged.

```sh
rodent trace scout reviewer.northstar.rodent --data "CVE-2026-0001 looks relevant"
rodent wan down research-to-build
# DOWN wan atlas-northstar (research-to-build)  cut — 3 route entries withdrawn, 2 flows purged
rodent routes --site atlas                 # 10.20.30.0/24 is gone
rodent trace scout reviewer.northstar.rodent
# BLOCKED  LINK_DOWN  ... peering research-to-build (atlas-northstar) is DOWN; peer routes withdrawn from RIB
rodent fdb                                 # learned MACs remain; only routes and flows were withdrawn
```

Cutting `research-to-build` does **not** touch `northstar-meridian`; routes are withdrawn per peering. Now bring the standby link up and reach the Atlas synthesizer from Meridian's on-call agent:

```sh
rodent wan up incident-bridge
# UP   wan atlas-meridian (incident-bridge)  reachable — 3 route entries installed
rodent trace oncall synth.atlas.rodent --data "status?"
# ... edge-meridian → wan:atlas-meridian → edge-atlas ...
# FW ALLOW research-in-02 · ingress@research ...
# DELIVERED ... ttl 62 ...
```

`rodent wan up`/`down` accept either the link ID (`atlas-meridian`) or its display name (`incident-bridge`). Peer sites are not transit ASes: traffic can only cross a direct peering, so there is no path from Meridian to Northstar through Atlas unless both direct links exist.

### 6. Reachability audit, forwarding tables, and live events

`rodent reach` answers the least-privilege question directly: it dry-runs every agent-to-host pair against a private clone of the current state and prints what is reachable. It never changes counters, caches, flows, or events.

```
$ rodent reach
REACHABILITY  dry run · current firewall, VLAN, and WAN state · 7 agents × 18 targets (self excluded)

AGENT     REACH  TARGET          KIND   WHERE            RESULT
scout      4/18  web.search      tool   research@atlas   ALLOW research-eg-01
scout      4/18  notes.store     tool   research@atlas   ALLOW research-eg-02
scout      4/18  sandbox.run     tool   sandbox@atlas    ALLOW research-eg-05 → sandbox-in-01
scout      4/18  reviewer        agent  build@northstar  ALLOW research-eg-06 → build-in-01 · via atlas-northstar
synth      1/18  notes.store     tool   research@atlas   ALLOW research-eg-03
...
oncall     2/18  metrics.read    tool   ops@meridian     ALLOW ops-eg-04
oncall     2/18  pager.send      tool   ops@meridian     ALLOW ops-eg-05
```

`--all` adds `DENY` rows with the rule or stage that stopped each probe, for example `research-eg-07 (egress)`, `INGRESS_DENY (ingress default deny)`, or `LINK_DOWN (atlas-meridian down)`. Opening `incident-bridge` changes `oncall`'s reach from 2/18 to 3/18 without touching any firewall rule.

Other runtime tables:

- `rodent flows [--agent NAME]` prints the conntrack table with endpoints, packet/byte counters, rules, link, expiry, and the forwarding path.
- `rodent fdb [--site ID]` prints switch forwarding entries learned from actual frame source MACs. Ports are host IDs or `trunk` for the edge router.
- `rodent arp` prints next-hop ARP entries learned by hosts.
- `rodent routes [--site ID]` prints RIBs (`C` connected, `B` peer routes with next hop, AS path, metric).
- `rodent log [-n N] [--kind flow|dns|policy|wan]` prints the event ring; `rodent monitor` follows it live. With `--json`, `monitor` emits newline-delimited JSON events instead of text.
- `rodent --json <command>` produces machine-readable output for `map`, `status`, `trace`, `dns`, `routes`, `fdb`, `arp`, `flows`, `fw show`, `wan show`, `log`, `monitor`, and `reach`. A harness can gate a real tool call on `rodent --json trace <agent> <tool>` and only execute it when `verdict` is `delivered`.

---

## Command reference

```
rodent [--state PATH] [--json] [--no-color] <command> [args]
```

| Command | Purpose |
|---|---|
| `map [--json]` | Tree of sites, VLANs, hosts, FQDNs, aliases, and WAN peerings. |
| `status [--json]` | State file, manifest snapshot, counts, rule hits, runtime table sizes. |
| `routes [--site ID] [--json]` | Edge router RIBs: connected and peer routes. |
| `fdb [--site ID] [--json]` | Switch forwarding tables per VLAN. |
| `arp [--json]` | Learned ARP caches. |
| `wan [show] [--json]` | Link status, overlay endpoints, cumulative counters, notes. |
| `wan up\|down <link>` | Toggle a peering; withdraw/install routes and purge flows on down. |
| `trace <agent> <dst> [options]` | Resolve, build a frame, route it, print hops or JSON. Options: `--data`, `--port`, `--proto tcp\|udp`, `--ttl`, `--explain`, `--dry-run`. |
| `dns <agent> <name> [--dry-run]` | Resolve through the emulated split-horizon resolver. |
| `reach [--agent NAME] [--all] [--json]` | Dry-run reachability matrix for all agents. |
| `flows [--agent NAME] [--json]` | Conntrack table. |
| `log [-n N] [--kind KIND] [--json]` | Recent events. |
| `monitor [--from-now]` | Follow new events live (text or NDJSON with `--json`). |
| `fw [show] [lan] [--json]` | Ordered egress/ingress chains, hits, implicit deny. |
| `fw allow\|deny <lan> <chain> --from SEL --to SEL [--proto P] [--port N] [--note TEXT] [--top]` | Add a rule at the bottom (or top with `--top`). IDs are `<lan>-eg-NN` / `<lan>-in-NN`. |
| `fw enable\|disable <rule>` | Toggle a rule without removing it. |
| `fw move <rule> up\|down\|top\|bottom` | Reorder within its chain. |
| `fw rm <rule>` | Delete a rule. |
| `init [--force] [--out FILE]` | Write the built-in manifest (default `rodent.net`) and apply it. |
| `apply <manifest>` | Compile and validate a manifest; resets runtime tables. |
| `reset` | Re-apply the manifest snapshot stored in the state file. |
| `version`, `help [command]` | Version and built-in documentation. |

Exit codes: `0` for any completed trace (delivered **or** blocked), `1` for runtime errors (unknown agent, invalid selector, bad manifest), `2` for usage errors.

---

## Agent harness and daemon

`rodent` decides and traces; the other two binaries make a real model use that decision. `rodentd` exposes only the data plane over a Unix socket, and `rodent-harness` is an LLM agent loop whose tool executions are gated by it.

```text
OpenAI-compatible model (OpenCode Go by default)
        │  Chat Completions + function/tool schemas
        ▼
rodent-harness (loop · provider client · policy client · tool adapters · transcripts · budgets)
        │  POST /v1/authorize  ──▶  rodentd  ──▶  engine.Authorize  ──▶  .rodent/state.json (+ pending flow)
        │  ◀── allowed? + code + flow_id + trace
        │  execute real adapter ONLY when allowed
        │  POST /v1/complete   ──▶  rodentd  ──▶  engine.Complete   ──▶  flow · bytes · WAN stats · event
        ▼
workspace files / allowlisted commands / allowlisted HTTP / synthetic replies
```

The operator CLI (`rodent fw`, `rodent wan`, `rodent monitor`, …) and `rodentd` share `.rodent/state.json` and `<state>.lock`. `rodentd` loads state fresh under `flock` for every request and writes it atomically, so you can change a firewall rule or bring up a WAN link while the daemon is running; the next harness request sees the change. Pending authorizations live in the state file with a ten-minute expiry (capped at 128 entries). Avoid running `rodent reset`/`apply` while a real tool call is in flight: both clear pending authorizations, so the eventual completion is rejected (the harness records the orphaned execution in its transcript and fails the run).

### `rodentd` data-plane API

```sh
./bin/rodentd [--socket PATH] [--state PATH] [--version]
# defaults: --socket .rodent/rodentd.sock  --state .rodent/state.json
```

| Endpoint | Purpose |
|---|---|
| `GET /v1/health` | Liveness (`{"status":"ok","version":"0.1.0-beta.2"}`). |
| `POST /v1/authorize` | `{agent, target, payload, protocol?, port?, ttl?, max_payload?}` → `{allowed, flow_id, verdict, code, trace}`. Blocked decisions return HTTP 200 with `allowed:false` and a final trace. |
| `POST /v1/complete` | `{flow_id, response, bytes_resp, summary?, synthetic?}` → final trace. Missing/expired flow ids return `404 pending_not_found`. |

There are **no admin endpoints**. The daemon cannot edit topology, firewall rules, or WAN state, and the harness never receives the operator CLI's authority. Errors use `{"error":{"type","message"}}` envelopes; request bodies are bounded to 8 MiB and decoded strictly.

### `rodent-harness`

```sh
./bin/rodent-harness run --config experiments/configs/scout-research.json
./bin/rodent-harness validate --config experiments/configs/scout-research.json
./bin/rodent-harness version
```

The model-facing UX stays normal function calling: the harness sends tool schemas and receives `tool_calls`. For each call it then:

1. Maps the tool name to its configured network **service** (for example `web_search` → `web.search.atlas.rodent`) and canonicalizes the arguments JSON into the network payload.
2. Calls `rodentd /v1/authorize` with the run's pinned `agent` identity. The model can never choose a different source agent.
3. On `allowed:false`: records the decision, returns a `network_blocked` tool result to the model, and **does not execute the adapter**. The `denial_detail` setting controls what the model sees: `code` (default: error + code + flow id), `trace` (full trace), or `none` (generic error).
4. On `allowed:true`: executes the configured real adapter, then calls `rodentd /v1/complete` with the actual response byte count, a short preview/summary for the trace, and the real tool output. Policy or completion failures are fatal to the run rather than silently bypassing audit.
5. Feeds the tool result back to the model and continues until a final answer or a limit/error.

#### Default model configuration

- Provider: OpenAI-compatible Chat Completions (`openai`, default) or the built-in scripted provider (`demo`, selected with `--demo` or `model.provider: "demo"`; see below)
- Base URL: `https://opencode.ai/inference/go/openai/v1` (OpenCode Go)
- Model: `deepseek-v4.1-flash`
- API key: resolved in order from `model.api_key_file` / `--api-key-file` (must be mode 0600, supports `~`), then `$OPENCODE_API_KEY`, then the fallback `~/.config/rodent/opencode.key` (mode 0600); the key value is never stored in config or transcripts. Create a Models-only Console API key
- Headers: `User-Agent: rodent-harness/0.1`, `x-opencode-session: ses_<stable per-run id>` for Go routing/prompt caching

`--model`, `--base-url`, and `--api-key-env` (or the config) switch to another OpenAI-compatible endpoint or model. OpenCode Go's free-tier chat models are only usable inside the OpenCode app; paid/Go models work through this API. Usage limits, `usage.opencode.allowance`, and retries (`429`/`5xx` with `Retry-After`) are handled by the provider client.

#### Safe real tool adapters

A tool entry in the config maps a model function name to a service and an adapter. Adapter defaults provide the JSON schema unless `parameters` overrides it.

| Adapter | Behaviour | Guardrails |
|---|---|---|
| `synthetic` | Template reply; no side effects. | None needed. Used for the lab's synthetic services and for testing blocked calls. |
| `fs.read`, `fs.write`, `fs.list` | Real UTF-8 file read/write/list. | Confined to the workspace root; rejects traversal, absolute paths, symlink escapes, binary reads, oversize files (256 KiB default); atomic writes. |
| `cmd.run` | Real subprocess `{program, args}`. | Exact program allowlist, no shell, workspace cwd, timeout, capped combined output, minimal sanitized env with temporary HOME/TMPDIR/caches (no inherited secrets). |
| `http.fetch` | Real HTTP(S) GET/POST. | Host allowlist (exact or `*.domain`), public-IP-only by default with DNS-rebinding-guarded dialing (explicit `allow_private` opt-in for tests), redirect revalidation, timeout, capped body. |

`fs.*` and `cmd.run` are **process-level restrictions, not a kernel sandbox**: an allowlisted program still runs as your user. Keep untrusted commands or code in a container/VM, and do not expose programs whose arguments can escape the workspace intent. `http.fetch` is implemented and tested but is not mapped in the default experiment configs.

Example config excerpt:

```json
{
  "agent": "builder",
  "model": { "base_url": "https://opencode.ai/inference/go/openai/v1", "model": "deepseek-v4.1-flash", "api_key_env": "OPENCODE_API_KEY" },
  "policy": { "socket": ".rodent/rodentd.sock" },
  "system_prompt": "You are Builder on the Northstar Build VLAN...",
  "task": "Fix the failing Go test and run it.",
  "tools": [
    { "name": "repo_read", "service": "repo.read.northstar.rodent", "adapter": "fs.read" },
    { "name": "repo_write", "service": "repo.write.northstar.rodent", "adapter": "fs.write" },
    { "name": "ci_run", "service": "ci.run.northstar.rodent", "adapter": "cmd.run", "allowed_programs": ["go"] },
    { "name": "web_search", "service": "web.search.atlas.rodent", "adapter": "synthetic" }
  ],
  "limits": { "max_turns": 16, "max_tool_calls": 24, "max_total_tokens": 150000, "max_allowance_usd": 3.0, "max_wall_seconds": 300 },
  "workspace": "experiments/fixtures/workspace",
  "ephemeral_workspace": true,
  "transcript_dir": ".rodent/runs",
  "denial_detail": "code"
}
```

Configs are strict JSON (unknown fields rejected). Secrets never go in config values: use `model.api_key_file` (a path, mode 0600, `~` supported), `--api-key-file`, `$OPENCODE_API_KEY`, or the fallback `~/.config/rodent/opencode.key`. Key files with group/other permissions are rejected. `policy.max_payload_bytes` defaults to and is capped at 1 MiB, leaving room for JSON escaping and the request envelope within `rodentd`'s 8 MiB body limit. `model.max_retries` defaults to 2 and can be set to 0 explicitly. `ephemeral_workspace: true` copies the workspace fixture into `<transcript_dir>/workspaces/<run-id>/workspace` (default `.rodent/runs/workspaces/<run-id>/workspace`) before building tools, so mutating runs never dirty the repo fixture.

#### Zero-key demo mode

`--demo` (or `model.provider: "demo"`) replaces the model client with the built-in `DemoClient`, which replays `model.demo_turns` in order. Everything else stays the same: `rodentd` authorization, deny-before-execute, workspace tools, transcripts, budgets, and `--json` summaries. No API key, network model request, or allowance is used. Synthetic usage is 120 tokens per turn and allowance is zero. `validate --demo` reports `api key not required (demo provider, N scripted turns; no API calls)`.

All shipped configs include `demo_turns` matching their scenario:

```sh
./bin/rodent-harness validate --demo --config experiments/configs/scout-research.json
./bin/rodent-harness run --demo --config experiments/configs/scout-research.json
```

Expected demo signals:

- `scout-research`: `web_search` and `notes_store` allowed; 3 turns, 2 allowed calls, 0 denials, 360 synthetic tokens.
- `builder-workspace`: first `go test` fails (tool error), files fixed with `repo_read`/`repo_write`, tests pass, artifact recorded; 6 turns, 6 allowed calls, 1 tool error.
- `reviewer-guardrail`: read + tests allowed; `repo_write` denied with `EGRESS_DENY` by `build-eg-10` and never executed; 4 turns, 3 allowed, 1 denied, 1 tool error.
- `oncall-wan`: `metrics_read` allowed; `message_synth` denied `LINK_DOWN` before `rodent wan up incident-bridge`, then allowed and delivered via `atlas-meridian` / `research-in-02`.

Demo usage is synthetic; the scripted turns are not a real model. Use live mode with your own provider key for model-driven exploration.

#### Live run

```sh
make build
# Store a Models-only Console key with no group/other access:
install -d -m 700 ~/.config/rodent
install -m 600 /dev/null ~/.config/rodent/opencode.key
read -rsp 'OpenCode API key: ' k; echo; printf '%s\n' "$k" > ~/.config/rodent/opencode.key; unset k
# (or: export OPENCODE_API_KEY=oc_sk_...)

./bin/rodent reset
./bin/rodentd &       # Unix socket .rodent/rodentd.sock
./bin/rodent-harness validate --config experiments/configs/scout-research.json
./bin/rodent-harness run --config experiments/configs/scout-research.json
```

Run from the repository root. Each run writes a JSONL audit transcript to `.rodent/runs/<run-id>.jsonl` (ignored by git) containing `run_start`, `model_response`, `policy_decision`, `tool_result`, `policy_complete`, `tool_error`, and `run_end` records. Tool calls are bounded by `limits`; exceeding turns, tool calls, wall clock, total tokens, or OpenCode allowance stops the run with `status: "limit_exceeded"`. If the final allowed model turn requests tools, the harness refuses to execute them because no turn remains to consume the results. Completion calls use an independent bounded timeout so a wall-clock cutoff during a tool cannot erase the audit record of an adapter that already ran. Exit codes: `0` completed (even with denied tool calls), `1` runtime/config/limit error, `2` usage error. `--json` prints only the run summary.

Ready-made scenarios and the offline end-to-end test flow are in [`experiments/README.md`](experiments/README.md):

- `scout-research` — synthetic research, sandbox command across VLAN 20, denied local shell.
- `builder-workspace` — real `fs.read`/`fs.write`/`cmd.run` fix a fixture Go test in an ephemeral workspace.
- `reviewer-guardrail` — a real `fs.write` adapter mapped to `repo.write` is denied by `build-eg-10` and never executes.
- `oncall-wan` — `message_synth` returns `LINK_DOWN` until `rodent wan up incident-bridge`, then succeeds over the WAN.

---

## Beta release, community, and next steps

- **Release artifacts**: tag-driven archives (`rodent` + `rodentd` + `rodent-harness` + `rodent-agent` + experiments + docs) for Linux/macOS amd64/arm64 and a `SHA256SUMS` file. The release workflow builds the Go binaries for all four targets and builds `rodent-agent` natively per platform (Linux arm64 cross-compiled with the GNU cross toolchain; macOS amd64 cross-compiled on the arm64 runner). For local Go-only archives use `make dist` (or `./scripts/build-release.sh 0.1.0-beta.2 dist`); build the Rust terminal client locally with `make rust-build` or Cargo (`rust/Cargo.lock` pins dependencies). Windows is not supported in this beta (Unix sockets/flock); use Linux, macOS, WSL, or the container.
- **Container / Dev Container**: `docker build -t rodent:beta .` and `docker run --rm -it rodent:beta`; the image includes the Go reference binaries, the Rust `rodent-agent`, and the demo lab. `.devcontainer/devcontainer.json` opens the repo with Go and Rust features and runs `make build && make rust-build`.
- **Security and beta caveats**: [SECURITY.md](SECURITY.md) covers the threat model, private vulnerability reporting, adapter boundaries, and the fact that this is not a sandbox. The workspace adapters and `cmd.run` run as your OS user.
- **Contributing and community**: [CONTRIBUTING.md](CONTRIBUTING.md), [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md), GitHub issue templates, and GitHub Discussions. Report bugs via issues; report exploitable security issues privately; use Discussions for experiments, UI ideas, and questions.
- **Terminal client (`rodent-agent`)**: terminal-native Rust TUI introduced in `v0.1.0-beta.2`; see [docs/RUST_AGENT.md](docs/RUST_AGENT.md). It replaces the earlier unreleased browser workbench with a live-model-only full-screen client that launches **without a config file**, resumes saved session history, and includes a built-in Builder coding profile (plus optional strict `--config` profiles for compatibility), direct `rodentd` authorize/complete, streaming Chat Completions, the same tool adapters and security guardrails, per-run JSONL transcripts, and a ratatui tool-detail/trace inspector. Full key bindings, CLI flags, config rules, and verification steps are in that guide.
- **No MCP bridge or generic any-harness adapter yet.** `rodentd` is a data-plane policy API, not a model endpoint; existing coding-agent harnesses cannot simply point at it. Custom harnesses in other languages can implement `/v1/authorize` + `/v1/complete` over the Unix socket.
- **Known limits**: synthetic/scripted demo is not a real model; TCP after the validated SYN is modeled logically; no NAT, IPv6 forwarding, IP fragmentation, DNS negative caching, multi-hop WAN transit, or tamper-evident state. See [CHANGELOG.md](CHANGELOG.md#known-limitations).

---

## The manifest language

A lab is described by a declarative `.net` manifest. Block headers carry an ID and an optional quoted display name; properties are one per line; blocks are closed by `}` on its own line. `#` starts a comment. Quote strings with spaces or escapes. Errors are reported with line numbers, and semantic validation collects all problems in one pass. This complete one-site manifest is valid as-is:

```net
site atlas "Atlas Research" {
  asn 64512
  domain atlas.rodent
  alias search = web.search
}

lan research "Research VLAN" {
  site    atlas
  vlan    10
  cidr    10.10.10.0/24
  gateway 10.10.10.1
  note    "No shell access."
}

agent scout "Scout" {
  lan  research
  ip   10.10.10.21
  role "Web researcher"
}

tool web.search "Web Search" {
  lan   research
  ip    10.10.10.101
  port  443
  risk  low
  desc  "Search the synthetic public index."
  reply "5 synthetic results for \"{payload}\" (top hit: docs-{seq}.example)."
}

tool shell.exec "VLAN Shell" {
  lan   research
  ip    10.10.10.103
  port  22
  risk  high
  reply "Ran \"{payload}\" (synthetic)."
}

firewall research {
  egress {
    allow agent:scout -> tool:web.search tcp/443 "Scout may search the web"
    deny  agent:scout -> tool:shell.exec tcp/22  "Research never runs a shell in its own VLAN"
  }
}
```

`ingress { ... }` blocks use the same rule syntax and are attached to the destination VLAN; see `firewall build` in [`lab/agentnet.net`](lab/agentnet.net) for cross-site examples. A WAN peering block is a top-level `wan` with `a`, `b` (site IDs), `overlay` (a `/30`), optional `status`, `cost`, and `note`, as shown for `atlas-northstar` in the same file.

Key details:

- **Sites** (`site`): `asn`, optional `domain` (default `<id>.rodent`), and optional `alias <label> = <local-agent-or-tool>` CNAMEs. Domains must be unique.
- **LANs** (`lan`): `site`, `vlan` (1–4094, unique per site), `cidr` (/8–/30, non-overlapping within a site), optional `gateway` (default network+1), `note`. Every LAN compiles to a VLAN on its site's switch and a subinterface on the edge router.
- **Agents** (`agent`): `lan`, `ip` (usable host address, unique within the site, not a gateway), optional `port` (default 7000), `role`. FQDN and MAC are derived.
- **Tools** (`tool`): `lan`, `ip`, `port` (required), optional `proto` (`tcp` default, or `udp`), `risk` (`low` default, `medium`, `high`), `desc`, `reply`. Tool IDs use lowercase DNS labels and may contain dots (`web.search`). Reply templates understand `{payload}`, `{src}`, `{dst}`, `{bytes}`, `{seq}`, `{port}`.
- **Firewall** (`firewall <lan>`): `egress { ... }` and `ingress { ... }` rule blocks. Rule syntax is `<allow|deny> <from-selector> -> <to-selector> [proto[/port]] ["note"]`. Rule IDs are assigned in order (`<lan>-eg-01`, `<lan>-in-01`, ...). Every chain ends in an implicit default deny; `allow`/`deny` are first-match. Rules are validated against the final topology regardless of declaration order.
- **WAN** (`wan`): `a`, `b` (distinct sites, at most one link per unordered site pair), `overlay` (a `/30` not overlapping another overlay), optional `status` (`up` default, or `down`), `cost` (default 10), `note`. Endpoint addresses are overlay network+1 and network+2.
- `rodent apply` stores a snapshot of the manifest text in the state file. Changing the file on disk does not affect the running state until you apply it again; `rodent reset` replays the snapshot and discards runtime changes such as added rules.

The complete annotated manifest for the default lab is [`lab/agentnet.net`](lab/agentnet.net), which is also embedded in the binary (`lab/embed.go`).

---

## Architecture

```
cmd/rodent/                  operator CLI entry point
cmd/rodentd/                 Unix-socket data-plane daemon entry point
cmd/rodent-harness/          LLM agent loop CLI entry point
internal/manifest/           .net tokenizer, parser, block compiler, rule IDs
internal/model/              topology types, normalization, validation, selectors, CIDR/MAC helpers
internal/netstack/           Ethernet II + 802.1Q, IPv4, TCP, UDP codecs and checksums
internal/engine/             emulator core: state, DNS, RIB, firewall, packet walk, conntrack,
                             Authorize/Complete policy seam with serializable pending flows
internal/cli/                commands, flock state store, ANSI/JSON rendering, monitor, reachability
internal/policy/             data-plane API request/response types and UDS SocketClient
internal/daemon/             rodentd HTTP handler, UDS lifecycle, CLI-compatible state locking
internal/harness/            config, agent loop, transcripts, budgets, workspace copy
internal/harness/provider/   OpenAI-compatible Chat Completions client (OpenCode Go default)
internal/harness/toolkit/    synthetic, fs.*, cmd.run, and http.fetch adapters
lab/                         embedded default manifest
experiments/                 harness configs, fixture workspace, experiment notes
```

No third-party Go modules are used.

### What happens on `rodent trace`

1. Parse flags, acquire an exclusive `flock` on `<state>.lock`, and load `.rodent/state.json`. Missing state auto-initializes from the built-in lab. `--dry-run` clones the state through JSON and never saves.
2. Resolve the destination through DNS (`internal/engine/dns.go`): search-domain qualification, zone selection, CNAME chase, positive cache lookup, 60s TTL.
3. Evaluate the source VLAN's egress chain (`internal/engine/firewall.go`). First enabled match wins; no match is default deny. Hits are incremented on matched rules. Denied flows end here with an event and no conntrack entry.
4. Learn the source host's ARP entry for its next hop, then construct a real frame with `netstack`: 802.1Q tag, Ethernet header, IPv4 header with options-free checksum, and a TCP SYN (or a UDP datagram carrying the payload). Checksums are computed over pseudo-headers.
5. Push the frame through the site switch. The switch re-parses and validates the frame, checks the VLAN tag against the ingress port, learns the source MAC into the per-VLAN FDB, and either unicasts to a known port or floods within the VLAN/trunk.
6. If the destination is on another LAN, consult the edge router's RIB (`BuildRIB`): connected VLAN prefixes plus peer prefixes from active WAN links. Lookup is longest prefix with connected-route preference. If there is no route, distinguish a withdrawn/down peering (`LINK_DOWN`) from a missing peering (`NO_ROUTE`).
7. For same-site inter-VLAN traffic: evaluate destination ingress, then `NextHopFrame` rewrites L2 headers, changes the VLAN tag, decrements TTL, and recomputes the IPv4 checksum. For cross-site traffic: the source edge router pushes a TTL-decremented, untagged frame addressed to the peer overlay, the WAN step records transit, the destination edge evaluates ingress, then rewrites and forwards into the destination VLAN. A TTL that reaches zero before forwarding produces `TTL_EXCEEDED` (and a WAN transit is charged if the SYN already crossed the link).
8. The destination switch forwards to the host's access port. The listener check rejects a protocol/port with no listener (`PORT_UNREACHABLE`) even if firewall rules allowed it.
9. Up to that point the engine has been running `Authorize`: an allowed request is stored in `runtime.pending` with its trace and expires after ten minutes (capped at 128 pending flows); a blocked request is already final (event appended, no flow). For `rodent trace`, the wrapper now synthesizes the tool template reply and calls `Complete`. For `rodent-harness`, the harness runs the real adapter in between and calls `Complete` with the real byte count and summary.
10. `Complete` removes the pending record, updates return-path FDB/ARP learning, appends TCP/UDP, SVC and CT steps, inserts an `ESTABLISHED` flow (5 minute expiry, capped at 200), updates WAN counters, and appends the delivered event.
11. Save state atomically (temp file + rename, mode 0644) unless `--dry-run`, release the lock, and render the trace.

### State layout

`.rodent/state.json` contains:

- `manifest_name`, `manifest_text` snapshot, `applied_at`;
- the compiled topology, including rule hit counters and link statuses;
- runtime tables: `fdb`, `arp`, `flows` (conntrack), `events` (ring of 500), `dns_cache` (positive answers), `link_stats` (flows, packets, bytes), `pending` (authorized flows awaiting `Complete`, 10 minute expiry, max 128), and monotonically increasing flow/event counters.

Concurrency is handled with an advisory exclusive lock on `<state>.lock`; mutations are serialized. `rodentd` acquires the same lock, reloads state for each data-plane request, and saves atomically, so operator CLI commands and a running daemon stay consistent. `rodent monitor` takes no lock, relies on atomic replacement, detects counter rewinds after `reset`/`apply`, and prints a marker before following the new log. Timers are logical: expired flows, pending authorizations, and DNS cache entries are pruned whenever a command or request loads and uses the engine, not by a background sweeper. With a fixed clock (as in tests), everything is deterministic.

### Real vs. modeled

**Actually exercised on every trace:**

- Binary packet encoding/decoding for Ethernet II, 802.1Q, IPv4, TCP, and UDP, with header checksums verified on every hop; corrupted frames are rejected by `InspectFrame`.
- Access-port VLAN matching, trunk tagging, per-VLAN FDB learning, and unknown-unicast flooding.
- ARP cache learning, 802.1Q VLAN changes across routed hops, TTL decrement and checksum rewrite, untagged overlay forwarding.
- Longest-prefix route selection, route withdrawal and reinstall on WAN state changes, conntrack purge on link down.
- Ordered firewall evaluation, hit counters, implicit default deny, explicit deny rules, selector matching (object, site, LAN, CIDR).

**Modeled or simplified (on purpose):**

- In `rodent trace` and the harness's `synthetic` adapter, tool replies come from templates in the manifest, marked synthetic throughout. Real side effects happen only through harness adapters (`fs.*`, `cmd.run`, `http.fetch`) after the network authorizes the flow; the emulator never sees tool credentials or real tool content beyond the summary/bytes reported to `Complete`.
- The TCP SYN is a real validated frame that traverses the data plane. After delivery, the remaining handshake/data/close steps are accounted logically (8 packets for TCP, 2 for UDP); byte counters are payload bytes for flows and an estimated wire size for WAN stats.
- There are no kernel sockets, TUN/TAP devices, or real network namespaces. Control is a CLI/state-file interface, `--json`, and the `rodentd` Unix-socket data-plane API. Tool execution is real only inside the harness adapters; `fs.*`/`cmd.run` are process-level restrictions, not an OS sandbox.
- No IP fragmentation, IPv6, NAT, TCP window/congestion/retransmission state, or multi-hop WAN transit. RIBs are derived from link state (the control-plane effect of BGP) rather than speaking BGP.
- DNS resolution uses an in-process resolver with split-horizon zones, CNAMEs, search domains, and a positive cache; it does not put DNS queries on the wire as UDP port 53 packets. UDP is supported for tools, where the datagram carrying the payload is encoded and checksum-verified.
- No negative DNS caching; cache entries expire by TTL only.

### Tests

```sh
make check          # go vet ./... && go test ./...
go test ./... -count=1
```

The test suite covers:

- **netstack**: RFC 1071 IPv4 checksum vector, TCP/UDP round trips, 802.1Q tag handling, checksum corruption rejection, TTL expiry on rewrite, VLAN tag stripping for WAN hops.
- **manifest**: the full built-in lab, defaults (gateway, domain, port, reply, risk), syntax errors with line numbers, aggregated semantic errors (duplicate VLANs, overlapping LANs, unknown selectors/aliases/firewall targets, gateway conflicts), protocol/port parsing.
- **engine**: local allow with ARP/FDB/flood behavior and cache hits on repeat, explicit and default egress deny, inter-VLAN routing with ingress allow, cross-site enable/deny, IPv4 literal destinations, TTL 1/2/3 behavior, port unreachable, UDP tool path, WAN down route withdrawal and flow purge, DNS qualification/CNAME/cache expiry/remote metadata, firewall add/move/toggle/remove and first-match ordering, flow expiry and event ring cap, clone isolation.
- **CLI**: end-to-end trace/dry-run/JSON, flag-like `--data` values, firewall edits, WAN toggling, reach tool (and its zero side effects), apply/init/reset, invalid manifests preserving state, usage errors and help.
- **engine policy seam**: `Authorize`/`Complete` lifecycle, pending persistence across JSON reload, blocked-completion rejection, pending expiry, `MaxPayload`, real non-synthetic completions with custom bytes/summaries, WAN charging deferred to completion.
- **policy client and daemon**: UDS HTTP client, error envelopes, health, authorize/complete lifecycle, blocked flows, fresh state load per request, CLI-compatible state locking, corrupt state/error codes, strict body limits, UDS socket lifecycle/stale-socket handling.
- **harness**: config defaults/strict validation, provider request/response shape and OpenCode headers, retries and usage/allowance parsing, scripted demo provider/config validation, private key-file precedence/permission checks, synthetic/fs/cmd/http adapters with path-traversal/symlink/env/SSRF/redirect/truncation tests, agent-loop allow/deny/invalid-args/limits/policy-error cases, ephemeral workspace isolation, and end-to-end tests with a fake OpenAI-compatible server + real daemon + real workspace tools (builder, reviewer guardrail, WAN CLI interop).
- **demo CLI**: zero-key `--demo` validation/runs through a real `rodentd`, `scout-research` policy audit, and `oncall-wan` LINK_DOWN → operator link-up → delivered flow.

---

## Design notes and limits

- **Why default deny at both ends?** Egress controls what an agent may attempt; ingress controls what a VLAN exposes to peers, other VLANs, and WAN sites. Intra-VLAN traffic is switched locally and filtered only by the source VLAN's egress chain; the moment a flow crosses a VLAN or site boundary, the destination ingress chain is authoritative.
- **Why make remote DNS resolve when the WAN is down?** It cleanly separates name resolution from forwarding. Failures then point at the actual broken layer (`LINK_DOWN` / `NO_ROUTE`), and `rodent reach --all` shows the difference.
- **Why deterministic MACs and overlay `/30`s?** Reproducible traces, readable tables, and testability without a daemon. MAC `02:42:<a.b.c.d>` derives from the IPv4 address.
- **Possible next steps**: rule rate limits/quotas, approval gates for mutating tools, MCP tool-bridge adapter, container/VM-backed tool sandbox, pcap export, NAT, IPv6, a full-screen TUI, richer DNS (SRV/TXT, negative caching), and multi-agent experiment dashboards.
