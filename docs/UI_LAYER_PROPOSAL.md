# UI layer proposal for `rodent-harness` (v0.1 beta research)

Status: design research; the recommended local-only UI was implemented after
`v0.1.0-beta.1` as `rodent-harness ui`, then expanded into the harness
workbench with a managed config library, template duplication, import/export,
and inline runs (see [`docs/WORKBENCH.md`](WORKBENCH.md)). This document
preserves the original investigation, rejected options, and roadmap. Audience:
creative explorers and future UI contributors.

## 1. Problem and audience

The CLI tells a precise story for systems people: a model asks for a tool,
`rodent-harness` sends the call through `rodentd`, the emulated network allows or
blocks it with a rule/trace, and a real adapter runs only on ALLOW. That causal
chain is the product's distinctive idea, but today it is spread across textual
traces, `.rodent/runs/*.jsonl` transcripts, `rodent monitor`, strict JSON configs,
and three processes (`rodent`, `rodentd`, `rodent-harness`).

Creative explorers want to *play*: pick a scenario (Reviewer's write denied by
`build-eg-10`, On-call blocked until `incident-bridge` is up), press Run, and watch
model turn → tool call → policy decision/rule/trace → adapter result → final
answer. Demo mode should require no API key; a live key should stay server-side.
This is a **single-user local lab bench**, not a hosted control plane or
multi-user dashboard, matching the repo's "systems emulator, not a web control
plane" identity.

## 2. Current integration reality (verified)

**Existing harness/daemon/CLI:**

- `cmd/rodent-harness/main.go` `cmdRun` is one synchronous run: load config,
  resolve key (`harness.ResolveAPIKey`), check `rodentd`, optionally copy an
  ephemeral workspace (`harness.PrepareWorkspace`), build `toolkit` adapters,
  construct provider + `policy.NewSocketClient`, call `harness.Runner.Run`.
  Cancellation is only the process signal context; there is no run API, event
  stream, or run registry.
- The beta's zero-key demo mode adds `model.provider: "demo"` / `--demo`:
  `model.demo_turns` are scripted
  `provider.ScriptedTurn`s replayed by `provider.NewDemoClient`, no API key or
  model cost; `Config.Validate` accepts `"openai"` or `"demo"`.
- `Runner.Run` (`internal/harness/loop.go`) writes JSONL through its `record`
  closure: `run_start`, `model_response`, `policy_decision`, `policy_complete`,
  `tool_result`, `tool_error`, `run_end`, immediately to `TranscriptPath`.
  `Runner.Logf` only emits human progress lines. Allowed-call order is
  `policy_decision` → (adapter executes) → `policy_complete` → `tool_result`;
  records join by `turn`, `tool_call_index`, `tool_call_id`, and `flow_id`.
- `handleToolCall` is the enforcement point: canonicalize args, `Authorize` with
  pinned `Config.Agent` and tool `Service`, execute `tool.Execute` **only** on
  `allowed:true`, then `Complete` with real bytes/summary on an independent 15s
  context. Denials return `network_blocked`, are recorded `executed:false`, and
  never run the adapter. Policy/Complete failures are fatal; `denial_detail`
  controls how much trace the model sees.
- `rodentd` (`internal/daemon/daemon.go`) has only `GET /v1/health`,
  `POST /v1/authorize`, `POST /v1/complete` on a `0600` Unix socket, loading state
  fresh under shared `flock` per request; `internal/policy` has no admin methods.
  The CLI edits state under the lock (`internal/cli/store.go`); read-only patterns
  exist (`monitor.go` follows lock-free snapshots/event-ID rewinds; `reach.go`
  dry-runs on a cloned engine; `--json` and `monitor --json` exist).
- `provider.Client` is a single `Chat(ctx, ChatRequest)` call; the OpenAI client
  requires a non-empty key. Tool calls return to the caller; the provider endpoint
  never executes tools.

**What works for our UI:** a new local server can import/drive `harness.Runner`,
`toolkit.Build`, `harness.PrepareWorkspace`, `policy.NewSocketClient`, and
`harness.ResolveAPIKey`, and read `.rodent/state.json` / transcripts directly. No
change to `internal/policy`, `internal/daemon`, engine Authorize/Complete
semantics, or `rodentd` endpoints is needed.

**What does not work:**

- **Arbitrary OpenAI-compatible chat UIs:** pointing them at OpenCode Go or a raw
  proxy enforces nothing. Chat Completions has no server-side tool execution; the
  client receives tool calls and runs them outside `rodentd`. A proxy that enforces
  policy must be a full harness owning the loop, pinned agent, service mapping,
  adapters, Authorize→execute→Complete, budgets, and transcripts — option (c), not
  a generic proxy. The UI's native browser/files/shell tools stay outside rodent.
- **Existing coding agents (OpenCode, Claude Code, Codex):** they have native
  executors and never call `rodentd` today. An MCP bridge gates only MCP-routed
  tools; native bash/edit/web tools bypass it. Whole-agent confinement needs an
  OS/container/namespace sandbox; rodent is a userspace emulator. MCP also lacks
  rodent's loop budgets, transcripts, and causal turn records unless the bridge
  adds them.
- **`rodentd` or an OpenAI proxy alone:** `rodentd` only returns decisions; a
  client can ignore `allowed:false` or send any `agent` field. Policy is
  cooperative, not kernel isolation (`fs.*`/`cmd.run` run as the user; README says
  so). The trusted component is the harness owning adapters and obeying the
  decision. `rodentd` must not gain admin/run endpoints.
- **An MCP bridge** enables "one gated tool for an MCP-capable client" (agent
  pinned per bridge process), not "any UI drives the harness" or whole-agent
  confinement.

## 3. Options

| Option | What it is | Security boundary | Effort | Fit |
|---|---|---|---|---|
| **(a) Read-only visualizer** | Viewer over `state.json`, `.rodent/runs/*.jsonl`, `rodent --json`/monitor. No runs, keys, edits. | No new authority; still needs loopback/XSS hygiene. | 2–4 dev-days | Low-risk preview; not interactive |
| **(b) Local playground driving `rodent-harness`** | `rodent-harness ui`: loopback server imports harness, runs allowlisted scenarios, streams typed events, cancels runs; read-only network/reach; demo/live keys server-side. | Trusted local server same-user authority, narrow browser surface: no daemon admin, no arbitrary configs/paths, no key I/O, loopback + token + Origin/Host checks. | 10–15 MVP; +8–12 polish | **Recommended** for v0.1.x/v0.2 |
| **(c) Generic run API + any-UI clients** | Versioned headless API + external clients, streaming, persistence, concurrency options. | Same trust model, larger API/security surface; still not an OpenAI proxy; needs auth story if clients vary. | 18–30+ dev-days | Shape API now via (b); productize only on demand |
| **(d) MCP bridge** | stdio/HTTP MCP server exposing configured tools; handler Authorize→adapter→Complete. | Only MCP tools gated; native tools bypass. Pin one agent per bridge; own config/transcript/budget safety. | 4–8 dev-days spike | v0.2 experiment for coding-agent users; scoped claims only |
| **(e) External UIs / harness-as-model shim** | OpenAI-compatible shim running a scenario and returning final text, or chat-UI plugins. | Brittle (tool calls/streaming hidden), duplicates run API, auth/data exposure beyond loopback. | 5–10+ per integration | Not recommended now |

**Recommendation:** ship v0.1 beta on CLI + zero-key demo and announce UI
exploration. Build (b) next (v0.1.x/v0.2) on a small `/api/v1` that could later back
(c). Treat (d) as a separate spike; skip (e).

## 4. Recommended architecture (if built)

**Process boundary.** Add `rodent-harness ui` (one subcommand/binary) backed by
`internal/playground` + embedded `web/`. It is a local single-user process binding
`127.0.0.1` on a random port, requiring a running `rodentd` (check `/v1/health`,
show actionable disconnected state), using `policy.NewSocketClient` only as a
harness client. Never add admin/run endpoints to `rodentd` or `internal/policy`;
never expose the data-plane socket to the browser.

**Running scenarios.** Trusted scenario registry (e.g. `experiments/scenarios.json`:
`id`, relative `config`, `title`, `blurb`, `lesson`) under a scenario root (default
`experiments/configs`). Browsers send only `scenario_id`, optional `task`, and mode;
never paths, config JSON, socket paths, model URLs, or key settings. Configs stay
strict `harness.LoadConfig` files; task maps to `RunOptions.Task`. Serialize runs
(one active per server; second gets `409`) and prepare workspaces like `cmdRun`
(ephemeral copy for mutating scenarios). JSONL stays canonical.

Provider selection stays server-side, shared with CLI construction: `mode:"demo"`
uses the configured demo provider (`provider:"demo"` + `demo_turns`); `mode:"live"`
requires `provider:"openai"` and resolves the key via `harness.ResolveAPIKey`.
Browser never sends/receives keys or key paths; health exposes only
`demo_available`/`live_key_available` and a non-secret source label. Each run has a
context; `POST .../cancel` cancels it and `Runner.Run` still writes `run_end`
(cancellation yields `status:"error", error:"context canceled"` today; registry
metadata can label it "stopped" without changing transcript semantics).

**Events and API.** Add a small additive `EventSink` callback fired from `record`
(same object written to JSONL; sink errors ignored) — or tail the transcript file if
core edits are frozen. Polling is the MVP transport (resumable, simple); SSE can
follow.

```
GET  /api/v1/health                  -> {ok, version, rodentd:{reachable}, demo_available, live_key_available}
GET  /api/v1/scenarios               -> [{id, title, blurb, agent, model, provider, needs_key, task, tools}]
POST /api/v1/runs                    {scenario_id, task?, mode?:"demo"|"live"} -> 202 {run_id, status, transcript}
GET  /api/v1/runs                    -> active + recent run summaries (scan run_end in transcript dir)
GET  /api/v1/runs/{id}               -> {run_id, status, summary?, transcript}
GET  /api/v1/runs/{id}/events?after= -> {next_seq, events:[{seq, time, type, data}]}
POST /api/v1/runs/{id}/cancel        -> 202
GET  /api/v1/state                   -> trimmed topology, WAN, flows, events, digest, applied_at
GET  /api/v1/reach                   -> dry-run reachability matrix (no mutations)
```

Events mirror transcript records (`run_start`, `model_response`, `policy_decision`,
`policy_complete`, `tool_result`, `tool_error`, `run_end`) plus optional
`run_status` (waiting for model / tool executing). UI joins by
`turn`/`tool_call_id`/`flow_id` and renders `trace.steps`; it never recomputes
policy.

**State/history reads.** Read `.rodent/state.json` via lock-free snapshots with
retry around atomic rename (like `readStateSnapshot` in `internal/cli/store.go` and
`monitor.go`); never hold the state lock in HTTP handlers. Extract the pure
reachability logic from `internal/cli/reach.go` (clone engine, no side effects) for
CLI+UI reuse, or shell to `rodent --json reach --all`. List runs only from the
configured transcript dir with strict ID validation; map missing/bad state to
actionable hints (`rodent reset`), not stack traces.

**Policy/WAN editing.** Defer all writes in MVP; show copyable operator commands
(e.g. `rodent wan up incident-bridge`) for the WAN scenario. Later, allow only a
confirmed allowlist (`wan up/down`, `fw enable/disable`) via the operator CLI path
(same authority as terminal), never through `rodentd`, never exposed to the model,
always behind local token/Origin checks. No manifest editor.

**Stack and browser security.** MVP: `//go:embed` static HTML/CSS/ES modules + SVG;
no Node/CDN/remote assets, zero third-party Go modules, works with `go install`.
Polished version may use TS/Vite with committed dist so builds never require Node.
Security: loopback `127.0.0.1` only (no remote flag at first); Host/Origin
validation; startup random token exchanged for HttpOnly `SameSite=Strict` cookie or
sent as `X-Rodent-Token` on `/api`; no CORS; CSP `default-src 'self'`,
`frame-ancestors 'none'`; `no-store`; bounded bodies; strict ID allowlists; render
all model/tool/trace text escaped (never raw HTML); no secrets/absolute paths/stack
traces in responses/logs. Show a persistent note that adapters run as the user and
`cmd.run` is not an OS sandbox.

## 5. UX proposal for the local playground

- **Header/preflight:** lab digest, `rodentd` connected, mode badge (`Demo` / `Live model`), key status (`ready` / `demo only — add key for live`), state freshness.
- **Left — Scenario gallery + Run form:** four experiment cards (`Scout Research`,
  `Builder Workspace`, `Reviewer Guardrail`, `On-call WAN`) with agent/VLAN, tools,
  one-line lesson, expected allow/deny; selecting fills an editable task and shows
  tools/limits. Run/Cancel; live disabled with key hints when unavailable.
- **Center — Live causal timeline:** turn cards with latency/tokens/allowance/text/
  tool chips. Each tool call expands to model request → **Policy decision** badge
  (ALLOW/DENY), code, rule/flow IDs, verdict, latency → trace steps
  (DNS→FW→ARP→L2→L3→WAN→SVC→CT with evaluated rules from `trace.steps`) → adapter
  result (executed/not executed, summary, output preview, bytes, exec_ms, tool_ok)
  → Complete verdict. Distinguish policy denial, adapter error (`tool_ok:false`),
  and input error (`tool_error`). Final answer card; optimistic waiting/executing
  status; `run_end` card with totals, duration, limit/error/stopped reason.
- **Right/lower tabs — Network, Reachability, Run log:** sites/VLANs as lanes,
  agents/tools as nodes, WAN up/down + counters, active agent/latest flows
  highlighted. Reachability table from dry-run reach (ALLOW rule path/WAN, DENY
  stage/rule, filter, show-all). Run log shows transcript records/output previews,
  tokens/allowance vs limits, relative transcript path, and reopenable recent runs.
- **Empty/error/demo states:** no `rodentd` → banner + copyable `rodentd` command
  and Retry; no state → `rodent reset` hint; no key + Live → key file/env help and
  Demo offer; model/policy/limit failures → readable card citing transcript;
  malformed transcript line → skip with warning; empty history → "Pick a scenario".
- **Accessibility/responsive:** landmarks/headings; keyboard-operable controls with
  visible focus; polite ARIA live region for run/timeline updates; icon+text and
  color for ALLOW/DENY; contrast; reduced-motion; monospace IDs; single-column
  narrow layout; no hover-only info.

## 6. Work breakdown, estimate, risks

**MVP ~10–15 dev-days.** Buildable with **zero changes** to `internal/policy`,
`internal/daemon`, engine Authorize/Complete semantics, or `rodentd` endpoints;
only additive harness seams (event callback, provider-construction helper) and an
optional reachability extraction: backend 4–6d (scenario registry, loopback server
with token/Origin/Host checks, serialized run registry + cancel, event/transcript
adapter, state/history reads, reach helper, validation, tests); frontend 4–5d
(embedded shell, scenario/run form, causal timeline, topology/reach tabs,
usage/history, empty/error/demo states); security/e2e/docs 2–3d (fake-provider +
fake-daemon e2e, XSS/origin tests, quickstart, screenshots, release wiring).

**Polished +8–12 dev-days:** interactive SVG topology with trace-path highlight
(2–3d); run comparison/filters/export (2–3d); optional guarded WAN/rule toggles
with confirmation/audit (2–3d); accessibility/design/large-output polish (1–2d);
tutorials/packaging (1d). Total **~18–27 dev-days**. Read-only visualizer alone:
2–4 dev-days.

**Risks:** (1) scope drift into a web control plane — keep local, single-user,
scenario-driven. (2) Local web threats (CSRF, DNS rebinding, XSS from model/tool
output) — token + Host/Origin + CSP + escaping + tests. (3) Transcript coupling —
version the JSONL/event schema and keep hooks additive. (4) Concurrent demo work
evolving — share provider factory and scenario mode, keep demo details out of the
frontend. (5) Locking/concurrency/workspace growth — serialize runs, lock-free
snapshots, document `.rodent/runs/workspaces`. (6) False sandbox impression —
visible disclaimer; Unix-only backend (`flock`/UDS) documented.

## 7. v0.1 beta recommendation

**Ship beta without an interactive UI**; announce UI exploration and collect
feedback. Exact beta artifacts/docs if deferred:

1. **Zero-key demo path:** `--demo` / `model.provider:"demo"` with `demo_turns` works through `rodent-harness run` with at least one allow and one deny scenario documented; live key setup stays optional.
2. **Creative quickstart:** build/install, `rodent reset`, `rodentd`, run a demo scenario, read output/transcript, try `rodent monitor`, plus one `rodent wan up/down` example.
3. **Scenario tour:** all four `experiments/configs/*.json` with expected observations and copyable commands; explicitly note `cmd.run` is not a kernel sandbox.
4. **Transcript contract doc:** JSONL records/fields and `run_end` summary (already in `experiments/README.md`) as the stable surface for future UI/API/clients; document `rodent --json` and `rodent monitor --json`.
5. **UI roadmap note:** this proposal (or a trimmed public version) plus a README/ROADMAP line: "No web UI in this beta; local playbench proposed for v0.1.x/v0.2; feedback wanted." State non-goals: no admin UI, MCP bridge, OpenAI proxy, or multiuser service.

Optional stretch after release blockers: static sample tour from a recorded
transcript/state snapshot or README screenshot/GIF (~0.5–1 day), not worth delaying
beta. Open decisions: whether a read-only viewer/static tour ships in beta; whether
any operator actions belong in the first UI; vanilla JS vs TS/Vite for polish;
prioritizing MCP/coding-agent users for v0.2.
