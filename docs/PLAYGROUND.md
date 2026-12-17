# Playground (local UI)

`rodent-harness ui` starts a **local-only, single-user** web playground for the
experiments in this repository. It is a packet lab bench, not a hosted control
plane: the server binds `127.0.0.1`, embeds its own frontend/fonts (no CDN, no
Node build step), and drives the real `harness.Runner` against the configured
`rodentd` daemon.

It keeps the project's boundaries:

- `rodentd` still exposes only `/v1/health`, `/v1/authorize`, and `/v1/complete`.
  The playground adds **no** admin, topology, or policy endpoints.
- The browser strips run requests down to `{scenario_id, task?, mode?}`. It
  cannot choose config paths, socket paths, model URLs, tools, or key settings.
- API keys resolve server-side with the same rules as the CLI and never appear
  in HTTP responses, logs, or transcripts; rendered model/tool/trace text is
  always escaped via DOM text nodes.
- Adapters execute only through the normal authorize-before-execute harness
  loop. `fs.*` and `cmd.run` still run as your OS user; `cmd.run` is not a
  kernel sandbox.

## Quick start

Run from the repository root (or an extracted release archive root) so the
scenario registry and fixture workspace paths resolve.

```sh
make build
./bin/rodent reset
./bin/rodentd &
./bin/rodent-harness ui
# open the printed http://127.0.0.1:<port>/?token=... URL in a browser
```

The printed URL contains a local session link. Opening it sets an
`HttpOnly`, `SameSite=Strict` cookie and redirects to `/` so the token does not
linger in the address bar. The server keeps running until Ctrl-C.

- **Demo mode** (default) requires no API key. It replays each scenario's
  `model.demo_turns` through `rodentd`, real tool adapters, budgets, and JSONL
  transcripts exactly like `rodent-harness run --demo`.
- **Live mode** uses `model.provider: "openai"` and resolves the key from
  `model.api_key_file` / `--api-key-file`, `$OPENCODE_API_KEY`, or
  `~/.config/rodent/opencode.key` (mode 0600). The sidebar shows whether a key
  is available and its non-secret source, or an actionable error.

### Options

```text
rodent-harness ui [--addr 127.0.0.1:0]
                  [--scenario-root DIR]
                  [--transcript-dir DIR]
                  [--state FILE]
                  [--socket PATH]
```

| Flag | Default | Purpose |
|---|---|---|
| `--addr` | `127.0.0.1:0` | Loopback listen address; non-loopback hosts are rejected. |
| `--scenario-root` | `experiments` | Directory containing `scenarios.json`. |
| `--transcript-dir` | `.rodent/runs` | JSONL transcripts and run history. |
| `--state` | `$RODENT_STATE` or `.rodent/state.json` | Read-only network observatory state file. |
| `--socket` | scenario config `policy.socket` | Override the `rodentd` Unix socket for health and runs. |

In the Docker beta image, run `./rodent reset`, `./rodentd &`, then
`./rodent-harness ui --addr 127.0.0.1:8080` if you need to publish the port;
the container keeps the Go toolchain so the Builder and Reviewer demos can run
`go test`. By design the UI binds loopback inside the container; forwarding a
port is your explicit choice.

## What the playground shows

- **Scenario gallery** from `experiments/scenarios.json`: title, blurb, lesson,
  expected observations, tools/adapters, limits, and an editable task prefilled
  from the scenario config. `Reset task` restores the default.
- **Provider toggle**: Demo or Live per scenario. Controls lock while a run is
  active. Only one run is active at a time; a second start returns `409`.
- **Live causal timeline**: model turn → tool call arguments → policy decision
  (ALLOW/DENY stamp, code, flow ID, matched rule) → trace layers with
  expandable rule evaluations → adapter result (executed or blocked before
  execution) → completion → final answer, followed by a run-end summary card.
- **Network tab**: read-only snapshot of sites, VLANs/LANs, agents, tools, WAN
  links, active flows, recent events, and counts from `.rodent/state.json`.
- **Reach tab**: read-only dry-run reachability matrix for every agent, with
  egress/ingress rules, WAN link, or blocking code; toggle denied rows.
- **Run log**: recent runs from `.rodent/runs/*.jsonl` (survives restart) with
  reopenable timelines and the transcript path.

The UI is read-only for network policy. To change WAN or firewall state, use
the operator CLI (for example `rodent wan up incident-bridge`) and rerun the
On-call scenario; the observatory refreshes after a run completes.

## Scenario registry

`experiments/scenarios.json` is a small allowlist over the existing strict
harness configs:

```json
{
  "scenarios": [
    {
      "id": "scout-research",
      "title": "Scout · Research run",
      "blurb": "A researcher searches the synthetic index and records a finding.",
      "lesson": "Watch an ordinary ALLOW chain.",
      "config": "configs/scout-research.json",
      "expected": ["web_search and notes_store are allowed and delivered"]
    }
  ]
}
```

- `id` must match `^[a-z0-9][a-z0-9-]{0,63}$` and be unique.
- `config` is relative and must stay inside the scenario root.
- Each config is loaded with `harness.LoadConfig` (strict JSON, validated).
- Scenarios with `model.demo_turns` can run in Demo; scenarios with
  `model.provider: "openai"` can run Live when a key is available.
- `expected` is optional display guidance, not enforced.

To add a scenario, add the config under `experiments/configs/` (or your own
scenario root), register it in `scenarios.json`, and run `go test ./...`.

## Local HTTP API

The embedded UI uses `/api/v1` with same-origin credentials. It is a local
control surface, not a stable public API; endpoints and JSON fields may change
before 0.2.0. JSON errors use `{"error":{"type":"...","message":"..."}}`.

| Method | Path | Purpose |
|---|---|---|
| `GET` | `/api/v1/health` | Playground version, `rodentd` reachability, demo/live availability, non-secret key status, paths. |
| `GET` | `/api/v1/scenarios` | Browser-safe scenario metadata and tool/limit summaries. |
| `GET` | `/api/v1/runs` | `active_run_id` plus recent runs (newest first, active included). |
| `POST` | `/api/v1/runs` | Start a run with `{scenario_id, task?, mode?}`; returns `202 {run}`. Requires `X-Rodent-Request: 1`. |
| `GET` | `/api/v1/runs/{id}` | One run view. |
| `GET` | `/api/v1/runs/{id}/events?after=N` | Events with `seq > N`, `next_seq`, and the current run view. |
| `POST` | `/api/v1/runs/{id}/cancel` | Cancel the active run; `202 {run}`, or `409` if not active. |
| `GET` | `/api/v1/state` | Read-only network snapshot (`503 state_unavailable` if not initialized). |
| `GET` | `/api/v1/reach` | Dry-run reachability matrix (`503 state_unavailable` if not initialized). |

Run statuses: `running`, `completed`, `error`, `limit_exceeded`, `canceled`,
`interrupted` (historical transcript without `run_end`). Event types mirror
JSONL transcript records: `run_start`, `model_response`, `policy_decision`,
`policy_complete`, `tool_result`, `tool_error`, `run_end`. Events are
reconstructed from `.rodent/runs/*.jsonl` for history and reuse the same shape
during live runs.

## Security notes

- **Loopback only**: `--addr` rejects non-loopback hosts; no remote mode.
- **Session link**: a random path token is exchanged for an `HttpOnly`,
  `SameSite=Strict` session cookie. API requests without the cookie get `401`.
- **Request checks**: `Host` must be loopback; cross-origin `Origin` /
  cross-site `Sec-Fetch-Site` are rejected; POSTs require
  `X-Rodent-Request: 1`; request bodies are bounded and strict JSON.
- **Browser hardening**: strict `Content-Security-Policy` (`default-src 'self'`,
  no inline script/style), `nosniff`, `no-store`, no CORS, `frame-ancestors
  'none'`, and all dynamic text rendered with DOM APIs (no `innerHTML`).
- **No keys in browser**: keys stay in the Go process; health exposes only a
  boolean and a non-secret source label.
- **Not an authorization boundary**: anyone who can run processes as your user
  can drive the CLI or harness directly. Keep the server on trusted local
  machines and stop it when finished.

## Known gaps

- No remote/multi-user deployment, no hosted dashboard, no browser-based
  topology/firewall/WAN editing (operator CLI remains the authority).
- No MCP bridge or generic OpenAI-compatible proxy; those do not enforce
  rodent policy for clients that execute tools themselves.
- Unix-like OS only (Unix sockets, `flock`, process groups).
- The UI binds loopback; exposing it through a proxy/port forward is outside
  the supported single-user model.

## Verification

`internal/playground` tests run real demo runs against a temporary `rodentd`
and test a live-mode run against a fake OpenAI-compatible server. They cover
token/cookie auth, Host/Origin/POST-header checks, CSP and static assets,
health/key resolution (env, mode-0600 file, insecure file, unavailable),
validation errors, single-active serialization, cancel, event sequencing,
historical transcript reconstruction, interrupted/corrupt transcripts,
read-only state/reach and their `503` states, and that API keys never appear
in responses or transcripts.
