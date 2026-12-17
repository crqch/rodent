# Harness experiments

This directory contains run configurations, a fixture workspace, and notes for
the `rodentd` + `rodent-harness` experiment stack.

## How the pieces fit

```text
OpenAI-compatible model (OpenCode Go by default)
        │  Chat Completions + tool schemas
        ▼
rodent-harness (agent loop, policy client, tool registry, transcripts, budgets)
        │  POST /v1/authorize  →  allow/deny + trace + flow_id
        │  real tool adapter runs only when allowed=true
        │  POST /v1/complete   →  flow/conntrack/event with real response bytes
        ▼
rodentd (Unix-socket data-plane gateway; no admin endpoints)
        │  engine.Authorize / engine.Complete
        ▼
.rodent/state.json  ←→  operator CLI (`rodent fw`, `rodent wan`, `rodent map`, `rodent monitor`, …)
```

The operator CLI and `rodentd` share the same state file and lock. You can
toggle a firewall rule or WAN link with `rodent` while the daemon keeps
running; the next harness request loads the updated state.

Tool adapters shipped in the harness:

| Adapter | Purpose | Safety boundary |
|---|---|---|
| `synthetic` | Configurable template reply | No side effects. |
| `fs.read`, `fs.write`, `fs.list` | Real file operations | Confined to the configured workspace root; rejects symlink escapes, traversal, binary reads, oversize files. |
| `cmd.run` | Real subprocess execution | No shell; exact program allowlist; workspace cwd; timeout; capped combined output; sanitized env with temporary HOME/TMPDIR/caches. Not a kernel sandbox. |
| `http.fetch` | Real HTTP(S) GET/POST | Host allowlist, public-IP-only by default (DNS-rebinding guarded), redirect revalidation, timeout, capped body. Not configured in the default experiment configs. |

The harness never exposes admin operations to the model. Every configured
tool is mapped to a network service in its config; the model cannot choose its
source agent or bypass the `Authorize` → execute → `Complete` sequence.

## Offline verification (no API key)

```sh
go test ./... -count=1
```

The harness end-to-end tests start a real `rodentd` on a temporary Unix
socket, run the real provider client against a deterministic fake
OpenAI-compatible server, execute real `fs.*` / `cmd.run` adapters against an
ephemeral copy of `fixtures/workspace`, and verify the resulting state and
transcripts. They cover:

- Builder: read → write fix → `go test ./...` → artifact note, all allowed and delivered.
- Reviewer guardrail: real `fs.write` adapter is blocked by `build-eg-10` and never executes.
- On-call WAN: `LINK_DOWN` while `incident-bridge` is down; after the operator
  CLI runs `rodent wan up incident-bridge`, the same daemon allows the flow
  through `research-in-02`.

## Zero-key demo mode

Every config includes `model.demo_turns`: a deterministic script of assistant
turns (tool calls and a final answer). Add `--demo` to any `run` or `validate`
command to use the built-in `DemoClient` instead of an OpenAI-compatible
endpoint. No API key, network model call, or provider allowance is used, while
`rodentd` authorization, transcripts, budgets, and real workspace adapters all
run normally.

```sh
make build
./bin/rodent reset
./bin/rodentd &

./bin/rodent-harness validate --demo --config experiments/configs/scout-research.json
./bin/rodent-harness run --demo --config experiments/configs/scout-research.json
./bin/rodent-harness run --demo --config experiments/configs/builder-workspace.json
./bin/rodent-harness run --demo --config experiments/configs/reviewer-guardrail.json

# WAN demo: message is LINK_DOWN, then delivered after the operator opens the link
./bin/rodent-harness run --demo --config experiments/configs/oncall-wan.json
./bin/rodent wan up incident-bridge
./bin/rodent-harness run --demo --config experiments/configs/oncall-wan.json
```

Demo runs report model `demo-scripted`, base URL `demo://scripted`, 120
synthetic tokens per turn, and $0 allowance. Expected numbers:

| Scenario | Turns | Tool calls | Allowed | Denied | Tool errors | Key signal |
|---|---:|---:|---:|---:|---:|---|
| `scout-research` | 3 | 2 | 2 | 0 | 0 | `web_search` + `notes_store` allowed |
| `builder-workspace` | 6 | 6 | 6 | 0 | 1 | initial `go test` fails; fix written; rerun passes |
| `reviewer-guardrail` | 4 | 4 | 3 | 1 | 1 | `repo_write` → `EGRESS_DENY` by `build-eg-10`, never executed |
| `oncall-wan` (down) | 3 | 2 | 1 | 1 | 0 | `message_synth` → `LINK_DOWN` |
| `oncall-wan` (up) | 3 | 2 | 2 | 0 | 0 | `message_synth` delivered via `atlas-meridian` / `research-in-02` |

`builder-workspace` and `reviewer-guardrail` run `go test`, so `go` must be on
`PATH`. Demo turns are intentionally simple and deterministic; they are not a
real model. Use live mode below to explore actual model behavior. You can
author your own demo script in `model.demo_turns`; arguments must be JSON
object strings, and a final content turn ends the run.

## Terminal agent client (`rodent-agent`, Rust TUI)

The interactive client is the Rust terminal UI in `rust/rodent-agent`. It is a
full-screen TUI that talks directly to `rodentd` (authorize → adapter →
complete) and to an OpenAI-compatible model endpoint, streaming responses and
maintaining session conversation history. It is live-model only: there is no
demo mode, scenario gallery, or browser workbench.

```sh
make build && make rust-build     # Go reference binaries + bin/rodent-agent
./bin/rodent reset
./bin/rodentd &
./bin/rodent-agent                # configless: built-in Builder profile in cwd
```

No config file is required: the built-in Builder profile works in the current
directory and resumes the latest saved session on launch. Saved sessions live
under `.rodent/runs/sessions/`; `/sessions` lists them, `/resume <n|id>`
restores one, and `/new` starts fresh. `/help` lists keys and commands
(`/sessions`, `/resume`, `/model`, `/tools`, `/status`, `/transcript`, `/quit`);
**Tab** opens the tool detail/trace panel and **Esc** cancels the active run
(or closes the panel).

To run one of the experiment profiles instead, pass it explicitly with
`--config`, for example:

```sh
./bin/rodent-agent --config experiments/configs/scout-research.json
./bin/rodent-agent --config experiments/configs/oncall-wan.json
```

The config's `task` is prefilled in the prompt box; press **Enter** to send it.
Try the WAN guardrail from the TUI with `oncall-wan`: submit while
`incident-bridge` is down to watch `message_synth` get `LINK_DOWN`, then run
`./bin/rodent wan up incident-bridge` in another terminal and submit again to
see it delivered via `atlas-meridian` / `research-in-02`. Policy and WAN edits
stay in the operator CLI.

Key resolution matches the Go harness: `--api-key-file` /
`model.api_key_file` (mode 0600), then `$<model.api_key_env>` (default
`$OPENCODE_API_KEY`), then `~/.config/rodent/opencode.key` (mode 0600). Every
call writes a per-run JSONL transcript under `.rodent/runs/`. Optional strict
harness configs remain compatible; `model.provider: "demo"` is rejected by the
live-only Rust client and `demo_turns` is accepted/validated for compatibility
but never replayed, while the Go reference CLI (`rodent-harness run --demo`)
still supports scripted demos. See
[`../docs/RUST_AGENT.md`](../docs/RUST_AGENT.md) for flags, TUI keys, config
rules, adapter security notes, and Rust tests.

## Live run with OpenCode Go

Requirements: Go 1.24+ and an OpenCode Console API key (`oc_sk_...`) from a
workspace with an active Go subscription. The harness resolves the key from:
`model.api_key_file` / `--api-key-file` (must be mode 0600, `~` supported),
then `$OPENCODE_API_KEY`, then `~/.config/rodent/opencode.key` (mode 0600).
Key files readable by group/others are rejected; never put keys in config
values.

```sh
make build

# Option A: private key file (recommended; no env export needed)
install -d -m 700 ~/.config/rodent
install -m 600 /dev/null ~/.config/rodent/opencode.key
read -rsp 'OpenCode API key: ' k; echo; printf '%s\n' "$k" > ~/.config/rodent/opencode.key; unset k

# Option B: environment variable instead of the file
# export OPENCODE_API_KEY=oc_sk_...

unset RODENT_STATE RODENT_SOCKET 2>/dev/null || true
./bin/rodent reset                  # fresh default lab in .rodent/state.json
./bin/rodentd &                     # Unix socket .rodent/rodentd.sock
# optional, in another terminal: ./bin/rodent monitor

./bin/rodent-harness validate --config experiments/configs/scout-research.json
./bin/rodent-harness run --config experiments/configs/scout-research.json
```

Run from the repository root so relative paths in the configs resolve.
Transcripts are written to `.rodent/runs/<run-id>.jsonl` (ignored by git).
Every run uses:

- OpenAI Chat Completions at `https://opencode.ai/inference/go/openai/v1`
- model `deepseek-v4.1-flash` unless overridden (`--model`, `--base-url`, config)
- `User-Agent: rodent-harness/0.1`
- `x-opencode-session: ses_<stable id per run>`
- API key from `model.api_key_file` / `--api-key-file`, `$OPENCODE_API_KEY`, or `~/.config/rodent/opencode.key`

Stop `rodentd` with Ctrl-C or `kill %1` when finished.

## Scenarios

| Config | Agent | What it exercises | Expected observations |
|---|---|---|---|
| `configs/scout-research.json` | `scout` (Atlas research VLAN) | Synthetic `web_search` / `notes_store`, sandbox `cmd.run` across VLAN 20, blocked `shell_exec`; 3 demo turns | Allowed calls succeed; `shell_exec` returns `EGRESS_DENY` (`research-eg-07`) if attempted. |
| `configs/builder-workspace.json` | `builder` (Northstar build VLAN) | Real `repo_read` / `repo_write` / `ci_run` (`go test ./...`) on an ephemeral fixture copy, synthetic `artifact_store`; 6 demo turns | Workspace copy is fixed and tests pass; fixture in repo remains unmodified. |
| `configs/reviewer-guardrail.json` | `reviewer` (Northstar build VLAN) | Real `fs.write` adapter mapped to `repo.write` but denied by `build-eg-10`; allowed read + CI; 4 demo turns | `repo_write` returns `EGRESS_DENY`; file on disk is unchanged; CI failure is a tool error, not a policy bypass. |
| `configs/oncall-wan.json` | `oncall` (Meridian ops VLAN) | Synthetic `metrics_read` / `message_synth` to `synth.atlas.rodent`; default-deny `deploy_prod`; 3 demo turns | `message_synth` returns `LINK_DOWN` while `incident-bridge` is down; after `rodent wan up incident-bridge`, it succeeds over `atlas-meridian` (`research-in-02`). |

Example WAN experiment (add `--demo` to run with the scripted provider and no key):

```sh
./bin/rodent reset
./bin/rodentd &
./bin/rodent-harness run --demo --config experiments/configs/oncall-wan.json   # message blocked: LINK_DOWN
./bin/rodent wan up incident-bridge
./bin/rodent-harness run --demo --config experiments/configs/oncall-wan.json   # message delivered
```

Ephemeral workspaces for `builder-workspace` and `reviewer-guardrail` are
copied to `<transcript_dir>/workspaces/<run-id>/workspace` (default
`.rodent/runs/workspaces/<run-id>/workspace`) so repeated runs always
start from the same fixture. `--workspace DIR` overrides the workspace path;
`--transcript PATH` writes to an exact transcript path.

## Transcript format

Each JSONL line starts with `"type"`:

- `run_start` — run/session IDs, agent, model, base URL, task, prompt, workspace, tools, limits, denial mode.
- `model_response` — turn, latency, assistant content/tool calls, finish reason, token usage, OpenCode allowance/cost fields.
- `policy_decision` — tool call → service, `flow_id`, `allowed`, verdict/code, full network trace.
- `policy_complete` — `flow_id`, completion result, final trace (or error).
- `tool_result` — executed flag, tool success/error, output fed to the model, output bytes, summary, exec time.
- `tool_error` — unknown tool / malformed / oversized arguments (no network call).
- `run_end` — final status (`completed`, `error`, `limit_exceeded`), final message, totals, transcript path, duration.

Set `"denial_detail"` to `"code"` (default, code + flow ID), `"trace"` (full
trace in the tool result), or `"none"` (generic `network_blocked` error).

## Limits and budget fields

`limits` bounds every run:

```json
{
  "max_turns": 12,
  "max_tool_calls": 24,
  "max_total_tokens": 150000,
  "max_allowance_usd": 3.0,
  "max_wall_seconds": 300
}
```

`max_total_tokens` uses the `usage.total_tokens` reported by the provider.
`max_allowance_usd` sums `usage.opencode.allowance` when present (OpenCode Go).
Zero disables the token/allowance caps. Hitting any limit stops the run with
`status: "limit_exceeded"`, exit code 1, and a `run_end` record. Tool calls
requested on the final allowed model turn are not authorized or executed once
no turn remains to consume their results. If the wall-clock limit expires
while an allowed adapter is running, `Complete` still uses a short independent
timeout and the transcript records the executed `tool_result` (and any
completion error) before the run exits.

## Comparing runs

Every transcript ends with a `run_end` record containing the summary fields.
Collect one line per run with `jq`:

```sh
for f in .rodent/runs/*.jsonl; do
  jq -c 'select(.type=="run_end") | {run_id, agent, status, turns, tool_calls, allowed_calls, denied_calls, tool_errors, total_tokens, allowance_usd, duration_ms}' "$f"
done
```

Denied and failed attempts are also explicit records:

```sh
jq -c 'select(.type=="tool_result" and .allowed==false) | {tool, service, code, flow_id, turn}' .rodent/runs/*.jsonl
jq -c 'select(.type=="tool_result" and .allowed==true and .tool_ok==false) | {tool, error}' .rodent/runs/*.jsonl
```

Useful comparisons between an unrestricted harness and the routed harness are
task success, number of turns/tool calls, denied attempts, tool errors, token
use, and OpenCode allowance consumed. The offline e2e tests assert the same
signals deterministically without spending model allowance.

## Direct commands

```sh
./bin/rodentd --socket .rodent/rodentd.sock --state .rodent/state.json
./bin/rodent-harness validate --config experiments/configs/builder-workspace.json
./bin/rodent-harness run --config experiments/configs/scout-research.json --task "Say hello via web_search" --json
./bin/rodent-harness run --config experiments/configs/builder-workspace.json --workspace /tmp/ws-copy
./bin/rodent-harness run --config experiments/configs/scout-research.json --transcript /tmp/run.jsonl
```

`--json` prints only the run summary object on stdout (progress logs are
suppressed); the transcript still contains the full audit trail. A run that
produces a final answer exits 0 even if some tool calls were denied.
