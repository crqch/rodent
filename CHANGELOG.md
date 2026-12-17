# Changelog

All notable changes to this project are documented here.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and releases use [Semantic Versioning](https://semver.org/). The `0.1.x` line is
an experimental beta: configs, state files, and the data-plane API may change
before `0.2.0`.

## [Unreleased]

### Added

- **Local harness workbench (`rodent-harness ui`)**: loopback-only single-user
  web workbench with an embedded, self-hosted frontend (no Node/CDN). It adds a
  managed config library (`--config-root`, default `.rodent/configs`), read-only
  starter templates from `experiments/scenarios.json`, and a full config editor
  for agent/task/system prompt, model/provider and demo turns, tools/adapters
  (`synthetic`, `fs.*`, `cmd.run`, `http.fetch`), limits, relative workspace,
  denial detail, and user agent. Supports New config, Duplicate/Revert/Save,
  inline delete confirmation, JSON import/export as strict CLI-runnable configs,
  and inline or saved runs in Demo/Live mode. Includes the live causal timeline
  (model turns → tool calls → policy decisions/rule/trace layers → adapter
  results → final answer), cancel support, transcript-reconstructed run
  history, and read-only Network and Reachability tabs.
- **Workbench config API** (`GET/POST /api/v1/configs`,
  `GET/PUT/DELETE /api/v1/configs/{id}`, `/configs/validate`,
  `/configs/export`) plus inline `config` and `config_id` support on
  `POST /api/v1/runs` (`scenario_id` remains a legacy alias). Strict decoding
  rejects unknown fields; validation reports per-config key availability and
  demo/live readiness. Config IDs are slug filenames; template IDs are
  reserved; workspace paths must resolve inside `--workspace-root` (symlink and
  traversal escapes rejected); `system_prompt_file`, `model.api_key_file`,
  `policy.socket`, and `transcript_dir` stay server-side/CLI and are not
  editable from the browser.
- **Security and session model**: session-link token exchanged for an
  `HttpOnly`/`SameSite=Strict` cookie, loopback `Host`/`Origin` checks,
  `X-Rodent-Request: 1` on all mutating methods, bounded strict JSON bodies,
  strict CSP, DOM text-only rendering of untrusted model/tool/trace data, and
  API keys never exposed in responses or transcripts.
- **Additive harness hooks**: `Runner.EventSink` for live transcript-record
  observers, `RunOptions.Labels` stored in `run_start`, `harness.ParseConfig`
  for strict in-memory config validation, and `policy.SocketClient.Health` for
  daemon preflight. `rodentd` and its data-plane endpoints are unchanged.
- **Docs**: [`docs/WORKBENCH.md`](docs/WORKBENCH.md) covering quickstart,
  flags, config rules, local API, security model, and known gaps.

## [0.1.0-beta.1] - 2026-12-17

First public beta of the rodent agent-network stack.

### Added

- **Userspace network emulator (`rodent`)**: sites/ASes, VLAN-backed LANs,
  802.1Q access/trunk ports, switch FDB learning/flooding, ARP caches, IPv4
  longest-prefix routing, TTL decrement/checksum rewrite, `/30` WAN peerings
  with route install/withdraw and conntrack purge, stateful ordered
  egress/ingress firewall chains with default deny, split-horizon DNS with
  search domains/CNAMEs/positive cache, real Ethernet/IPv4/TCP/UDP packet
  codecs with checksum verification, JSON state, and the operator CLI
  (`map`, `trace`, `dns`, `reach`, `fw`, `wan`, `routes`, `fdb`, `arp`, `flows`,
  `log`, `monitor`, `apply`, `reset`).
- **Data-plane daemon (`rodentd`)**: local Unix-socket HTTP gateway exposing
  only `/v1/health`, `/v1/authorize`, and `/v1/complete`; shares
  `.rodent/state.json` with the CLI under the same `flock`/atomic-write rules.
- **Agent harness (`rodent-harness`)**: config-driven agent loop with an
  OpenAI-compatible Chat Completions client (OpenCode Go defaults:
  `deepseek-v4.1-flash`, custom User-Agent, stable `x-opencode-session`),
  authorize-before-execute policy gating, OpenAI tool calling, JSONL
  transcripts, budgets (turns, tool calls, tokens, allowance, wall clock),
  ephemeral workspace copies, and fail-fast key/socket validation.
- **Safe starter tool adapters**: scripted `synthetic` tools, workspace-scoped
  `fs.read`/`fs.write`/`fs.list`, allowlisted `cmd.run` without a shell with
  sanitized environment/timeout/output caps/process-group cleanup, and
  allowlisted `http.fetch` with SSRF/DNS-rebinding/redirect guards.
- **Zero-key demo mode**: `--demo` / `model.provider: "demo"` replays
  `model.demo_turns` through the same `rodentd` policy, transcripts, budgets,
  and tool adapters with no API key and zero model cost. All four experiment
  configs include demo scripts.
- **Experiments**: `scout-research`, `builder-workspace`,
  `reviewer-guardrail`, and `oncall-wan` configs plus a failing-test Go fixture
  workspace and offline end-to-end tests.
- **Private key files**: API keys resolve from `model.api_key_file` /
  `--api-key-file` (mode 0600), `$OPENCODE_API_KEY`, or the 0600 fallback
  `~/.config/rodent/opencode.key`; insecure files are rejected.
- **Release automation**: tag-driven GitHub release workflow, deterministic
  release archives with checksums for Linux/macOS amd64/arm64, Makefile
  version injection, `scripts/build-release.sh`, a Dockerfile, and a Dev
  Container configuration.
- **Community and security docs**: `SECURITY.md`, `CONTRIBUTING.md`,
  `CODE_OF_CONDUCT.md`, issue templates, pull-request template, release notes,
  and a UI-layer proposal for the next iteration.

### Changed

- Split engine packet handling into `Authorize` and `Complete` with
  serializable pending flows (10-minute lease, 128-entry cap). Existing
  `rodent trace` remains the synthetic CLI wrapper.
- Pending flows and policy decisions survive daemon state reloads; operator
  CLI commands (`fw`, `wan`, `apply`, `reset`, `monitor`) can run while
  `rodentd` is up.
- Pinned Go module path to `github.com/crqch/rodent`; project license is MIT.

### Security

- Default-deny at both source egress and destination ingress; an adapter only
  executes after `rodentd` returns `allowed: true`, and blocked calls never
  reach adapters.
- `rodentd` refuses to replace non-socket or foreign-owned paths at its
  socket, removes only stale owned sockets, and exposes no admin endpoints.
- Tool filesystem operations reject traversal, absolute paths, symlink
  escapes, binary reads, and oversize files. `http.fetch` enforces optional
  ports in allowed hosts, blocks non-public IPv4/IPv6 including NAT64, 6to4,
  and Teredo embeddings, and revalidates redirects. `cmd.run` kills surviving
  process-group descendants after the main process exits.
- Security review findings were addressed before this beta; see `SECURITY.md`
  for the threat model and caveats.

### Known limitations

- The emulator models the network in userspace; TCP after the validated SYN is
  accounted logically rather than run as a full TCP state machine. Tools are
  synthetic by default in the lab; real side effects occur only through
  harness adapters.
- `fs.*` and `cmd.run` are process-level restrictions, not a kernel sandbox.
  `cmd.run` programs run as the invoking OS user. Use a container or VM for
  untrusted code.
- Unix-like operating systems only (Unix sockets, `flock`, process groups).
  Windows is not supported.
- Live model runs require an API key and provider access; OpenCode Go's
  free-tier models are not available to external harnesses. Demo mode is
  scripted, not a real model.
- No GUI/playground UI in this release; see
  [`docs/UI_LAYER_PROPOSAL.md`](docs/UI_LAYER_PROPOSAL.md) for the proposed
  local playground layer.
- No MCP bridge or drop-in adapter for existing coding-agent harnesses yet.
  `rodentd` is a data-plane policy API, not a model/chat endpoint.
- No NAT, IPv6 packet forwarding, IP fragmentation, DNS negative caching, or
  multi-hop WAN transit. State files are ordinary local JSON with no tamper
  evidence.
