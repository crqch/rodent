# Harness workbench (local UI)

`rodent-harness ui` starts a **local-only, single-user** web workbench for the
harness. It is a packet lab bench and config console, not a hosted control
plane: the server binds `127.0.0.1`, embeds its own frontend/fonts (no CDN, no
Node build step), and drives the real `harness.Runner` against the configured
`rodentd` daemon.

It keeps the project's boundaries:

- `rodentd` still exposes only `/v1/health`, `/v1/authorize`, and `/v1/complete`.
  The workbench adds **no** admin, topology, or policy endpoints.
- Configs are managed as strict harness config files under a config library.
  Starter templates stay read-only; saving creates/updates files under the
  config root. The browser cannot choose arbitrary config paths, socket paths,
  or transcript paths.
- API keys stay server-side. They resolve with the same rules as the CLI from
  `$<model.api_key_env>` (default `OPENCODE_API_KEY`) or the fallback
  `~/.config/rodent/opencode.key` (mode 0600). Key-file paths and API key
  values are never sent to the browser.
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

The printed URL contains a local session link. Opening it sets an `HttpOnly`,
`SameSite=Strict` cookie and redirects to `/` so the token does not linger in
the address bar. The server keeps running until Ctrl-C.

The workbench opens with the four starter templates from
`experiments/scenarios.json`. Each template is read-only:

- Duplicate it to create an editable draft (for example
  `scout-research-copy`).
- Edit the agent, task, system prompt, model/provider, demo turns, tools and
  adapters, limits, workspace, denial detail, and user agent.
- Run the draft inline at any time, or save it into the config library under
  `.rodent/configs/<id>.json`.
- Export the current form as a strict CLI-runnable harness config JSON, or
  import an existing strict config/export as a new draft.
- Delete saved configs from the library with inline confirmation.

Saved library files are ordinary strict `rodent-harness` configs (no
workbench-only fields):

```sh
./bin/rodent-harness validate --config .rodent/configs/my-agent.json
./bin/rodent-harness run --config .rodent/configs/my-agent.json
```

**Demo vs Live:** Demo replays the config's `model.demo_turns` for zero-key,
zero-cost runs; it is available whenever demo turns are present (or the config
uses `model.provider: "demo"`). Live calls an OpenAI-compatible endpoint using
the config's model/base URL and the server-resolved key. A config can support
both modes; switch the mode next to the Run button.

### Options

```text
rodent-harness ui [--addr 127.0.0.1:0]
                  [--scenario-root DIR]
                  [--config-root DIR]
                  [--workspace-root DIR]
                  [--transcript-dir DIR]
                  [--state FILE]
                  [--socket PATH]
```

| Flag | Default | Purpose |
|---|---|---|
| `--addr` | `127.0.0.1:0` | Loopback listen address; non-loopback hosts are rejected. |
| `--scenario-root` | `experiments` | Directory containing `scenarios.json`; supplies read-only starter templates. |
| `--config-root` | `.rodent/configs` | Managed editable config library (`<id>.json` files). |
| `--workspace-root` | `.` | Approved root for relative config workspaces. |
| `--transcript-dir` | `.rodent/runs` | JSONL transcripts and run history. |
| `--state` | `$RODENT_STATE` or `.rodent/state.json` | Read-only network observatory state file. |
| `--socket` | from template config or `.rodent/rodentd.sock` | Override the `rodentd` Unix socket for health and runs. |

In the Docker beta image, run `./rodent reset`, `./rodentd &`, then
`./rodent-harness ui --addr 127.0.0.1:8080` if you need to publish the port;
the container keeps the Go toolchain so Builder/Reviewer configs can run `go
test`. By design the UI binds loopback inside the container; forwarding a port
is your explicit choice.

## What the workbench shows

- **Library**: saved configs from the config root, plus an unsaved draft when
  editing. `New config` starts a minimal OpenAI-compatible agent;
  `Import JSON` loads a strict config or exported workbench file as a draft.
- **Templates**: the read-only starter experiments with titles, blurbs, lessons,
  and expected outcomes. Duplicate any template to edit.
- **Config editor**:
  - **Agent & task**: config ID (filename slug), agent ID, denial detail, task,
    inline system prompt.
  - **Model & demo turns**: provider (`openai` or `demo`), model, base URL, API
    key env var, max tokens, temperature, timeout, retries, and the scripted
    `demo_turns` JSON array. The server reports whether a live key is ready
    and its non-secret source.
  - **Tools & adapters**: add/remove tools, map function name → service →
    adapter (`synthetic`, `fs.read`, `fs.write`, `fs.list`, `cmd.run`,
    `http.fetch`), adapter-specific fields (reply template, allowed programs,
    allowed hosts, allow-private opt-in, timeouts, output/file byte caps).
  - **Limits & workspace**: turn/tool/token/allowance/wall budgets, relative
    workspace path (inside `--workspace-root`), ephemeral copy toggle, and
    user-agent header.
  - Edit, duplicate, revert, save, delete (with inline confirmation), export
    JSON, and run. Controls lock while a run is active. Switching away from a
    dirty draft requires Save or Revert to avoid accidental loss.
- **Live causal timeline**: model turn → tool call arguments → policy decision
  (ALLOW/DENY stamp, code, flow ID, matched rule) → trace layers with
  expandable rule evaluations → adapter result (executed or blocked before
  execution) → completion → final answer, followed by a run-end summary card.
  The timeline shows the most recent/last viewed run; selecting another config
  does not erase the run history.
- **Network tab**: read-only snapshot of sites, VLANs/LANs, agents, tools, WAN
  links, active flows, recent events, and counts from `.rodent/state.json`.
- **Reach tab**: read-only dry-run reachability matrix for every agent, with
  egress/ingress rules, WAN link, or blocking code; toggle denied rows.
- **Run log**: recent runs from `.rodent/runs/*.jsonl` (survives restart) with
  reopenable timelines and the transcript path.

The UI is read-only for network policy. To change WAN or firewall state, use
the operator CLI (for example `rodent wan up incident-bridge`) and rerun an
On-call/imported config; the observatory refreshes after a run completes.

## Config document rules and safety boundaries

The config editor is intentionally narrower than raw JSON files:

- **Config IDs** are filename slugs: `^[a-z0-9][a-z0-9-]{0,63}$`. Template
  IDs are reserved; duplicating creates a new draft ID.
- **Saved files** are canonical strict harness config JSON under
  `--config-root` (default `.rodent/configs`). `id` comes from the filename
  and is not written into the JSON. Defaults are filled in, policy socket and
  transcript directory are set to portable defaults, and workspace stays
  relative for CLI reuse. Server runtime socket/transcript paths always
  override configs at run time.
- **Workspace** must be a relative path that resolves inside
  `--workspace-root` and exists as a directory. Absolute paths, `..` escapes,
  and symlinks that resolve outside the root are rejected. Leave it empty for
  synthetic-only tools.
- **File paths kept out of the browser**: `system_prompt_file` and
  `model.api_key_file` are rejected by the config API and import; use inline
  `system_prompt` and environment/fallback keys instead. `policy.socket` and
  `transcript_dir` are server-managed and not editable in the UI.
- **Imports** accept either a workbench-exported strict config or a
  `ConfigDocument` with an optional `id`. `policy`/`transcript_dir` are ignored
  and rebuilt; `api_key_file`/`system_prompt_file` are rejected. The imported
  draft gets a unique ID derived from its `id` or filename.
- **Exports** return a strict CLI-runnable harness config JSON attachment
  named `<id>.json` (no workbench-only `id` field).
- **Hand-written library files** that use `system_prompt_file` or
  `model.api_key_file`, or fail strict validation, are skipped in the library
  listing and reported as warnings instead of breaking the workbench.

## Starter templates

`experiments/scenarios.json` remains a small registry over the experiment
configs, now used as starter templates:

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
- Templates are read-only in the workbench; duplicate one into a library config
  to edit it. The registry is also still exposed at `/api/v1/scenarios` and
  `scenario_id` remains a legacy alias for `config_id` on `POST /api/v1/runs`.

## Local HTTP API

The embedded UI uses `/api/v1` with same-origin credentials. It is a local
control surface, not a stable public API; endpoints and JSON fields may change
before 0.2.0. JSON errors use
`{"error":{"type":"...","message":"..."}}`.

| Method | Path | Purpose |
|---|---|---|
| `GET` | `/api/v1/health` | Workbench version, `rodentd` reachability, demo/live template/key flags, `scenario_root`, `config_root`, `workspace_root`, transcript/state paths. |
| `GET` | `/api/v1/scenarios` | Legacy starter-template metadata list. |
| `GET` | `/api/v1/configs` | `{configs, templates, config_root, workspace_root, warnings?}` — saved library and read-only templates. |
| `POST` | `/api/v1/configs` | Create a library config from `{config}`; `201`. |
| `GET` | `/api/v1/configs/{id}` | `{config, summary, readonly}` for a library config or template. |
| `PUT` | `/api/v1/configs/{id}` | Update an existing library config from `{config}`; templates are read-only (`409 config_read_only`). |
| `DELETE` | `/api/v1/configs/{id}` | Delete a library config; returns `{deleted:true,id}`. |
| `POST` | `/api/v1/configs/validate` | Validate `{config}` and return `{valid, error?, key:{available,source,error}, demo_available, live_available, provider, model, base_url}`. |
| `POST` | `/api/v1/configs/export` | Validate `{config}` and return a strict harness config attachment `<id>.json`. |
| `GET` | `/api/v1/runs` | `active_run_id` plus recent runs (newest first, active included). |
| `POST` | `/api/v1/runs` | Start `{config_id?, config?, task?, mode?}`; inline `config` runs the current workbench form without saving. Returns `202 {run}`. `scenario_id` is a legacy alias for `config_id`. |
| `GET` | `/api/v1/runs/{id}` | One run view. |
| `GET` | `/api/v1/runs/{id}/events?after=N` | Events with `seq > N`, `next_seq`, and the current run view. |
| `POST` | `/api/v1/runs/{id}/cancel` | Cancel the active run; `202 {run}`, or `409` if not active. |
| `GET` | `/api/v1/state` | Read-only network snapshot (`503 state_unavailable` if not initialized). |
| `GET` | `/api/v1/reach` | Dry-run reachability matrix (`503 state_unavailable` if not initialized). |

All mutating methods (`POST`, `PUT`, `DELETE`) require the `X-Rodent-Request: 1`
header in addition to the session cookie. Config mutations can return
`invalid_request`, `invalid_config`, `config_not_found`, `config_exists`, or
`config_read_only`; run start can return `invalid_config`, `key_unavailable`,
`daemon_unavailable`, `run_active`, or not-found errors.

Run statuses: `running`, `completed`, `error`, `limit_exceeded`, `canceled`,
`interrupted` (historical transcript without `run_end`). Event types mirror
JSONL transcript records: `run_start`, `model_response`, `policy_decision`,
`policy_complete`, `tool_result`, `tool_error`, `run_end`. `RunView.scenario_id`
and `scenario_title` are the legacy JSON field names; for workbench configs
they carry the config ID and title. Events are reconstructed from
`.rodent/runs/*.jsonl` for history and reuse the same shape during live runs.

## Security notes

- **Loopback only**: `--addr` rejects non-loopback hosts; no remote mode.
- **Session link**: a random path token is exchanged for an `HttpOnly`,
  `SameSite=Strict` session cookie. API requests without the cookie get `401`.
- **Request checks**: `Host` must be loopback; cross-origin `Origin` /
  cross-site `Sec-Fetch-Site` are rejected; mutating methods require
  `X-Rodent-Request: 1`; request bodies are bounded and strict JSON (unknown
  fields such as `api_key_file` are rejected). Static HTML cannot be framed;
  CSP is self-only.
- **Browser hardening**: strict `Content-Security-Policy` (`default-src 'self'`,
  no inline script/style), `nosniff`, `no-store`, no CORS, `frame-ancestors
  'none'`, and all dynamic text rendered with DOM APIs (no `innerHTML`).
- **No keys in browser**: keys stay in the Go process; validation/health expose
  only a boolean and a non-secret source label. API key file paths and key
  values are never editable or returned.
- **Bounded file surface**: browser config documents can only reference a
  relative workspace inside `--workspace-root`; saved files only use
  slug-named `<id>.json` under `--config-root`; system-prompt/key file paths
  are rejected. Template IDs are reserved.
- **Trusted local operator**: the browser can set model base URLs, tool
  allowlists, workspace paths inside the root, and run configs. That is the
  same authority as editing a config file and running the CLI. Keep the server
  on a trusted local machine and stop it when finished.

## Known gaps

- No remote/multi-user deployment, no hosted dashboard, no browser-based
  topology/firewall/WAN editing (operator CLI remains the authority).
- No API key entry in the browser and no `model.api_key_file` or
  `system_prompt_file` editing; those stay server-side/CLI.
- No MCP bridge or generic OpenAI-compatible proxy; those do not enforce
  rodent policy for clients that execute tools themselves.
- Unix-like OS only (Unix sockets, `flock`, process groups).
- The UI binds loopback; exposing it through a proxy/port forward is outside
  the supported single-user model.

## Verification

`internal/playground` tests run real demo runs against a temporary `rodentd`
and test live runs against a fake OpenAI-compatible server. They cover
token/cookie auth, Host/Origin/POST-header checks, CSP and static assets,
health/key resolution, template read-only behavior, config create/update/delete
and strict CLI-loadable export/import shapes, field validation, workspace/
symlink escape guards, inline draft runs, live/demo runs, validation key
status, single-active serialization, cancel, event sequencing, historical
transcript reconstruction, interrupted/corrupt transcripts, read-only
state/reach and their `503` states, and that API keys never appear in
responses or transcripts.
