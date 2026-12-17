# Changelog

All notable changes to this project are documented here.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and releases use [Semantic Versioning](https://semver.org/). The `0.1.x` line is
an experimental beta: configs, state files, and the data-plane API may change
before `0.2.0`.

## [Unreleased]

## [0.1.0-beta.2] - 2026-12-17

### Added

- **Terminal-native agent client (`rodent-agent`)**: a Rust full-screen TUI
  (`ratatui` + `crossterm`) that is the live harness client. It launches with
  **no config file required**, using a built-in Builder coding profile in the
  current directory (`repo_read`, `repo_write`, `repo_list`, allowlisted
  `ci_run`, `artifact_store` mapped to default-lab policy services), while
  preserving optional strict `--config` profiles for specialized harness
  agents. It streams OpenAI-compatible Chat Completions responses, renders
  conversation turns and tool calls live, shows policy decisions/trace layers
  and a tool detail panel (arguments, matched rules, trace steps/evaluations,
  completion, output, errors), and supports multiline editing, paste
  sanitization, transcript scrolling, cancellation, and an offline-`rodentd`
  header/warning. Live-model only: no demo provider, gallery, or browser UI.
- **Persistent session history**: sessions are saved as 0600 JSON files under
  `<transcript_dir>/sessions/` with model messages, run summaries/transcript
  paths, and prompt history. Launching resumes the latest matching session and
  rebuilds the transcript view (including tool/policy traces) from saved JSONL
  runs; `/sessions`, `/resume <n|id>`, `/new`, and `--new` manage history.
  `rodent-agent` is now configless by default instead of requiring a harness
  JSON file.
- **Compact terminal transcript**: tool calls and run summaries are collapsed to
  one line by default (status glyph, tool name, concise argument summary, short
  failure hint); clicking a row or summary expands/collapses inline details
  (args, policy verdict/code/rule/flow, trace layers and steps/evaluations,
  completion, adapter timing/output, run stats/transcript). Keyboard selection
  uses Tab/Shift+Tab + Enter on an empty prompt; mouse wheel scrolls; the
  header/status/hints were reduced to compact chrome, following OpenCode's
  compact one-line-tool / expand-on-demand transcript pattern.
- **Direct policy/client loop in Rust**: strict harness config parsing/defaults
  and validation, same API-key resolution order and 0600 checks (redacted key
  type), Unix-socket `rodentd` client (`/v1/health`, `/v1/authorize`,
  `/v1/complete`), session conversation memory, per-run limits (turns, tool
  calls, tokens, allowance, wall clock), authorize-before-execute gating with
  denial-detail modes, fail-closed completion auditing, and per-run JSONL
  transcripts with the Go harness record shape.
- **Rust adapters with security parity**: `synthetic`, workspace-scoped
  `fs.read`/`fs.write`/`fs.list` (traversal/symlink/binary/size guards),
  allowlisted `cmd.run` (sanitized environment, workspace cwd, timeout and
  cancellation process-group kill, capped output), and `http.fetch` (host
  allowlists, public-IP-only IPv4/IPv6 SSRF guards with pinned DNS, redirect
  revalidation, caps, `allow_private` opt-in).
- **Rust tests and docs**: offline tests with fake Unix-socket daemon, fake SSE
  and JSON OpenAI-compatible server, adapter security cases, agent loop
  allow/deny/budget/cancel/transcript tests, and ratatui `TestBackend` UI tests;
  Cargo workspace/toolchain/lockfile, Makefile `rust-*` targets, CI Rust job,
  and [`docs/RUST_AGENT.md`](docs/RUST_AGENT.md).
- **Additive Go harness hooks**: `Runner.EventSink`, `RunOptions.Labels`,
  `harness.ParseConfig`, and `policy.SocketClient.Health` remain available to
  the reference Go harness; `rodentd` and its data-plane endpoints are
  unchanged.

### Removed

- **Unreleased browser workbench**: removed `rodent-harness ui`,
  `internal/playground` (embedded HTML/CSS/JS/fonts, workbench config API, and
  tests), `experiments/scenarios.json`, web workbench docs, and related UI
  references. The Go `rodent-harness run`/`validate` commands remain as the
  reference CLI, including scripted `--demo` mode.

### Changed

- The primary interactive client is now the terminal-native Rust
  `rodent-agent` TUI. Go `rodent-harness` is documented as the reference CLI.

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
- No GUI/playground UI in this release (the proposed local UI layer was later
  replaced by the terminal-native Rust client; see
  [`docs/RUST_AGENT.md`](docs/RUST_AGENT.md)).
- No MCP bridge or drop-in adapter for existing coding-agent harnesses yet.
  `rodentd` is a data-plane policy API, not a model/chat endpoint.
- No NAT, IPv6 packet forwarding, IP fragmentation, DNS negative caching, or
  multi-hop WAN transit. State files are ordinary local JSON with no tamper
  evidence.
