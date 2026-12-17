# `rodent-agent` — terminal agent client

`rodent-agent` is the terminal-native Rust client for the rodent network policy
harness. It is a full-screen TUI (built with `ratatui` + `crossterm`) that owns
the conversation loop directly: model streaming, tool calls, `rodentd`
authorization/completion, adapter execution, budgets, cancellation, persistent
session history, and JSONL transcripts. Launch it with no arguments: a built-in
default agent profile and session history replace the need for a config file.
It replaces the unreleased local web workbench; `rodentd` still exposes only
`/v1/health`, `/v1/authorize`, and `/v1/complete`, and the Go
`rodent-harness run`/`validate` commands remain available as a reference CLI
with scripted demo mode.

The Rust client is **live model only**. There is no demo mode, scenario
gallery, template editor, or browser UI. Every prompt calls the configured
OpenAI-compatible Chat Completions endpoint and streams tokens into the TUI.

## Quick start

Requirements: a stable Rust toolchain on Linux or macOS/WSL (Unix sockets,
process groups, and file permissions are required), plus the Go toolchain for
building `rodent`/`rodentd` from this repository. The repository pins a stable
Rust toolchain in `rust/rust-toolchain.toml`; `Cargo.lock` pins crate versions.

```sh
make build             # Go reference binaries: bin/rodent, bin/rodentd, bin/rodent-harness
make rust-build        # cargo build --release -p rodent-agent; installs bin/rodent-agent
# or, without installing:
cargo run --manifest-path rust/Cargo.toml -p rodent-agent

# in one terminal:
./bin/rodent reset
./bin/rodentd &
# in another terminal (no config needed):
./bin/rodent-agent
```

`rodent-agent` launches directly into a session using the built-in Builder
profile working in the current directory. Type a prompt and press **Enter**;
`/help` shows the key bindings and slash commands inside the TUI. The previous
session for the current agent and workspace is resumed automatically on launch
(use `--new` to start fresh). To use another agent profile from the default lab
you can optionally pass a strict harness config, for example
`--config experiments/configs/scout-research.json` or
`--config experiments/configs/oncall-wan.json`; `.task` (or `--task` /
`--task-file`) is then prefilled in the prompt box for you to edit or send.

### Built-in default profile (no config)

With no `--config`, `rodent-agent` uses a built-in profile for the default lab:

- Agent identity: `builder` (Northstar Build VLAN). Workspace: current working
  directory (non-ephemeral, so edits and commands operate on the directory you
  launch it from). Transcripts/sessions: `.rodent/runs/`.
- Model defaults: `https://opencode.ai/inference/go/openai/v1`,
  `deepseek-v4.1-flash`, `max_tokens: 1600`, `temperature: 0.2`, timeout 120s,
  retries 2; API key env `OPENCODE_API_KEY`.
- Limits: 16 turns, 32 tool calls, 600s wall clock; token/allowance budgets
  unlimited by default.
- Denial detail: `code`. Tool calls still require `rodentd` authorization.

| Built-in tool | Adapter | Policy service |
|---|---|---|
| `repo_read` | `fs.read` | `repo.read.northstar.rodent` |
| `repo_write` | `fs.write` | `repo.write.northstar.rodent` |
| `repo_list` | `fs.list` | `repo.read.northstar.rodent` |
| `ci_run` | `cmd.run` (allowlisted programs, 30s timeout, 32 KiB cap) | `ci.run.northstar.rodent` |
| `artifact_store` | `synthetic` | `artifact.store.northstar.rodent` |

`ci_run` allows common project commands (`go`, `git`, `cargo`, `sh`, `bash`,
`echo`, `ls`, `cat`, `grep`, `rg`, `find`, `sed`, `awk`, `make`, `python3`,
`node`). As with every `cmd.run` adapter, these execute as your OS user in the
workspace; they are guardrails, not a kernel sandbox. Model, base URL,
workspace, socket, transcript directory, and key flags still override the
built-in defaults if supplied.

### Live model key

`rodent-agent` resolves the API key with the same order and checks as the Go
harness:

1. `model.api_key_file` / `--api-key-file FILE` (supports `~`; must have no
   group/other permissions, i.e. mode 0600; no environment fallback when it is
   set explicitly),
2. `$<model.api_key_env>` (default `OPENCODE_API_KEY`),
3. `~/.config/rodent/opencode.key` when present (mode 0600).

Insecure, empty, whitespace-containing, directory, oversized, or unreadable
key files are rejected with an actionable error before the TUI starts. Keys are
never written to the TUI, transcripts, logs, or event payloads.

```sh
# Option A: private key file (recommended)
install -d -m 700 ~/.config/rodent
install -m 600 /dev/null ~/.config/rodent/opencode.key
read -rsp 'OpenCode API key: ' k; echo
printf '%s\n' "$k" > ~/.config/rodent/opencode.key
unset k

# Option B: environment variable
# export OPENCODE_API_KEY=oc_sk_...
```

If `rodentd` is not running at startup, the TUI still opens with an `offline`
header and a warning notice so you can draft prompts, but tool calls fail until
the daemon is available. Start it with `rodentd` (default socket
`.rodent/rodentd.sock`).

## CLI reference

```text
rodent-agent [options]

  --config FILE          optional strict harness config (JSON); omit for built-in Builder profile
  --new                  start a fresh session instead of resuming the latest one
  --task TEXT            initial prompt text (overrides config.task)
  --task-file FILE       read the initial prompt from FILE (overrides config.task)
  --workspace DIR        workspace root for fs.* and cmd.run adapters (default: current directory)
  --socket PATH          rodentd Unix socket (overrides policy.socket)
  --transcript-dir DIR   transcript and session directory (overrides transcript_dir)
  --model ID             model id override
  --base-url URL         OpenAI-compatible base URL override
  --api-key-env NAME     API key environment variable override
  --api-key-file FILE    read the API key from FILE (mode 0600; supports ~)
  --no-color             disable TUI colors (NO_COLOR is also honored)
  --version / --help
```

No flags are required: the interactive TUI launches directly and requires a
TTY on stdin and stdout. Unknown flags exit with the standard clap usage error.
An initial task (when configured or passed via `--task`/`--task-file`) is
prefilled in the composer and is not automatically sent.

## TUI guide

```text
 rodent-agent · builder · deepseek-v4.1-flash · rodentd ok 0.1.0-beta.2 · ready
 › read hello.txt

 The file says hello world.

 ▸ ✓ repo_read hello.txt
 ▸ ✓ run completed · 1 turn · 1 tool · 10 tok · 200 ms
 ...
 ┌ Prompt ──────────────────────────────────────────────────────────────────────┐
 │ Type a prompt...                                                             │
 └──────────────────────────────────────────────────────────────────────────────┘
 Enter send · Alt+Enter newline · click expand · PgUp/PgDn scroll · Esc cancel · /help
```

- **Header**: agent, model, `rodentd` health/version or `offline`, and
  idle/running/stopping/ready state. Key source, socket, workspace, and session
  details live in `/status`.
- **Compact transcript**: user prompts, assistant text (no per-turn model
  header), collapsed one-line tool rows, one compact run-summary line, and
  notices. Tool rows show only an expand arrow, status glyph, tool name, a
  concise argument summary (path, query, command, URL), and a short failure
  hint when relevant. Hidden by default: policy metadata, trace steps/evals,
  args JSON, completion status, timing, output, and run totals.
- **Click to expand**: click any tool row or run-summary line to toggle its
  inline details; click again (or any line in the expanded block) to collapse.
  Mouse wheel scrolls the transcript. Expanded tool details include
  pretty-printed args, policy verdict/code/rule/flow/latency, trace layers and
  steps/rule evaluations, completion result, adapter status, byte/exec timing,
  errors, and capped output. Expanded run summaries show full errors, token
  split, allowance, call counts, run id, workspace, duration, and transcript
  path.
- **Keyboard expansion**: **Tab** / **Shift+Tab** selects a tool call; with an
  empty prompt, **Enter** toggles its expansion. **Esc** cancels an active run
  or clears the selection. (When there is text in the prompt, Enter sends it.)
- **Composer**: multi-line prompt editor with history (**Up/Down**), word/line
  navigation, and bracketed paste (control characters are stripped). The cursor
  is hidden while the help overlay is open.
- **Run status/hints**: elapsed time, active turn, cancel progress, or a short
  last-run summary (`completed · 2 turns · 15 tok · 1.2s`).
  `PgUp`/`PgDn`/`Home`/`End` scroll the transcript; scrolling up pauses
  auto-follow and `End` resumes it. Mouse capture is enabled for click/wheel;
  terminal-native drag-to-select remains available via your terminal's usual
  override key (commonly Shift+drag).

### Keys

| Key / mouse | Action |
|---|---|
| `Enter` | send prompt / submit slash command; with an empty prompt, expand/collapse the selected tool call |
| `Alt+Enter`, `Shift+Enter`, `Ctrl+J` | insert newline |
| `Esc` | cancel active run; otherwise clear tool selection |
| `Tab` / `Shift+Tab` | select a tool call for keyboard expansion |
| **Click** a tool row or run summary | expand/collapse its inline section |
| **Mouse wheel** | scroll transcript |
| `PgUp` / `PgDn` / `Home` / `End` | scroll transcript |
| `Up` / `Down` | prompt history |
| `Left` / `Right` / `Delete` / `Backspace` | edit prompt |
| `Ctrl+A` / `Ctrl+E` | move to beginning/end of current input line |
| `Ctrl+U` | clear prompt |
| `Ctrl+C` | cancel active run; when idle, quit |
| `/help` | show keyboard/command help overlay (close with `Esc`, `Enter`, `q`, `?`) |

### Slash commands

| Command | Action |
|---|---|
| `/help` | keyboard and command help |
| `/new` | start a fresh conversation: new `session_id`, reset messages/totals, fresh ephemeral workspace copy (previous session stays saved) |
| `/sessions` | list saved sessions for this agent, newest first, with run count and last prompt |
| `/resume <n\|id>` | resume a saved session by list number or full/unique session-id prefix; restores model context and transcript view |
| `/model [id]` | show the current model, or switch the model for subsequent runs |
| `/tools` | list configured tool names and mapped policy services |
| `/status` | show session id, agent, model, base URL, `rodentd` status/socket, key source, workspace |
| `/transcript` | show the current/latest run transcript path |
| `/quit`, `/exit` | leave when idle (blocked while a run is active) |

Cancellation (`Esc` / `Ctrl+C`) cancels the active model call, authorization
wait, running adapter (process-group kill for `cmd.run`, in-flight HTTP stream
abort), or pending tool loop. `policy.complete` calls are not cancelled by the
user token so an already-executed adapter is still audited.

## Sessions and history

Each prompt is a run inside a session. Sessions are persisted as one JSON file
per session at `<transcript_dir>/sessions/<session_id>.json` (mode 0600; default
`.rodent/runs/sessions/`). A session file stores the session id and timestamps,
the agent/profile model and workspace, full model messages (for continuation),
run summaries with transcript paths, and prompt history. API keys are never
stored. Per-run JSONL transcripts remain the canonical audit records under
`<transcript_dir>/<run-id>.jsonl`.

- **Automatic resume:** on launch without `--new`, `rodent-agent` resumes the
  most recently updated saved session matching the current agent and workspace,
  restores its conversation context for the next model call, and rebuilds the
  TUI history from that session's run transcripts (including tool calls,
  policy decisions, trace evaluations, results, and run summaries). If no
  session exists (or `--new` is passed), it starts fresh.
- **Session switching:** `/sessions` lists saved sessions for the configured
  agent; `/resume <number|id>` loads one; `/new` starts a fresh session without
  deleting old ones. Runs that fail, are canceled, or hit limits are still
  saved in history with their status/error and transcript.
- **Resumed prompts:** `Up`/`Down` prompt history is restored from the session.
  The current workspace and tool profile remain authoritative; if an ephemeral
  workspace session is resumed, its existing copy is reused (or recreated if
  missing).
- **Failures:** malformed session files are skipped during listing; missing
  history transcripts produce a visible notice while the model context still
  resumes from the session file. A fresh session is only written after a run
  completes.

## Optional harness config compatibility

`--config` is optional. When supplied, `rodent-agent` reads strict harness JSON
configs with unknown-field rejection, supporting the same fields, defaults, and
validation as `internal/harness/config.go`:

```json
{
  "agent": "scout",
  "model": {
    "provider": "openai",
    "base_url": "https://opencode.ai/inference/go/openai/v1",
    "model": "deepseek-v4.1-flash",
    "api_key_env": "OPENCODE_API_KEY",
    "api_key_file": "",
    "max_tokens": 1200,
    "temperature": 0.2,
    "timeout_seconds": 120,
    "max_retries": 2,
    "demo_turns": []
  },
  "policy": {"socket": ".rodent/rodentd.sock", "max_payload_bytes": 1048576},
  "system_prompt": "…",
  "system_prompt_file": "",
  "task": "…",
  "tools": [{"name": "web_search", "service": "web.search.atlas.rodent", "adapter": "synthetic", "reply": "…"}],
  "limits": {
    "max_turns": 12,
    "max_tool_calls": 24,
    "max_total_tokens": 0,
    "max_allowance_usd": 0.0,
    "max_wall_seconds": 300
  },
  "workspace": "experiments/fixtures/workspace",
  "ephemeral_workspace": true,
  "transcript_dir": ".rodent/runs",
  "denial_detail": "code",
  "user_agent": "rodent-harness/0.1"
}
```

- `system_prompt` and `system_prompt_file` are mutually exclusive; one is
  required. `model.provider` must be `openai`; `demo` is rejected with a
  live-only error. `model.demo_turns` is accepted and strictly validated for
  config compatibility (up to 100 turns, non-empty content/tool calls, tool
  arguments as JSON object strings) but is never replayed.
- `limits.max_turns`, `max_tool_calls`, and `max_wall_seconds` default to
  12/24/300; `max_total_tokens` and `max_allowance_usd` default to 0
  (unlimited). `denial_detail` is `code` (default), `trace`, or `none`.
- `workspace` is required for `fs.*`/`cmd.run` tools and for
  `ephemeral_workspace`. When ephemeral is enabled, a fresh copy is made per
  session at `<transcript_dir>/workspaces/<session_id>/workspace`; symlinks,
  traversal, and non-regular files in the source tree are rejected. `/new`
  prepares a new copy. Non-ephemeral tools operate directly in the configured
  workspace.
- `transcript_dir` defaults to `.rodent/runs`; each prompt is a run with a
  `.rodent/runs/<run-id>.jsonl` append-only transcript. Run IDs are
  `YYYYMMDD-HHMMSS-<8 hex>`, sessions are `ses_<24 hex>`, and timestamps are
  UTC RFC3339. Records use the same `type`/`time` + field shape as the Go
  harness: `run_start`, `model_response`, `policy_decision`, `policy_complete`,
  `tool_result`, `tool_error`, and `run_end` (including limit/error summaries
  and `completion_error` on post-execution completion failures).
- `transcript_dir`, `policy.socket`, `system_prompt_file`, and
  `model.api_key_file` are local operator paths: the TUI is a direct local
  process with the same authority as the CLI, not a browser control plane.

### Session and budgets

Each prompt is a run; conversation messages persist across prompts in one
session (`system`, prior `user`/`assistant`/`tool` messages, and the new user
prompt), across process restarts via the saved session file. `/new` resets the
session ID, messages, and totals (and copies a new ephemeral workspace) while
keeping prior sessions saved. Per-run limits are enforced at the same points as
the Go harness:

- `max_turns`: tool calls returned on the final allowed turn are refused before
  authorization or execution because no turn remains to consume their results.
- `max_tool_calls`: checked per call, before authorization/execution.
- `max_total_tokens` / `max_allowance_usd`: checked after each model response.
- `max_wall_seconds`: a wall-clock token cancels in-flight work and records
  `status: "limit_exceeded"` in the transcript.
- Usage/allowance accumulates across turns in a run; session totals are kept
  internally for the session.

## Policy and adapter behavior

The agent loop mirrors `internal/harness/loop.go`:

1. A model tool call is canonicalized to a strict JSON object string (empty
   arguments become `{}`; unknown tool names, invalid JSON, trailing data,
   non-objects, and payloads over `policy.max_payload_bytes` report a
   `tool_error` and never reach `rodentd` or an adapter).
2. `POST /v1/authorize` over the Unix socket (HTTP/1.1 via hyper) pins the
   configured `agent` and tool-mapped `service`; the model cannot choose its
   agent or an arbitrary destination. The decision, flow ID, verdict, code,
   latency, and trace are recorded to JSONL.
3. On `allowed: false`, the adapter never runs. The denial returned to the model
   depends on `denial_detail`: `code` returns `error`, `code`, and `flow_id`;
   `trace` also includes the trace; `none` returns only `error`.
4. On `allowed: true`, only then does the adapter execute with the parsed
   canonical args. Its output, byte count, summary, timing, and error/tool_ok
   state are recorded.
5. `POST /v1/complete` records the real response preview/byte count/summary on
   an independent 15 second timeout (not cancelled by the run token). A
   completion failure records `policy_complete` `ok:false` and a `tool_result`
   with `completion_error` showing that the adapter executed, then stops the
   run with an error.

Adapters and their guardrails are ported with parity tests against the Go
toolkit:

- **`synthetic`**: template reply with `{input}`, `{service}`, `{name}`
  substitution; no side effects.
- **`fs.read` / `fs.write` / `fs.list`**: workspace-scoped relative paths;
  rejects absolute paths, traversal, NUL bytes, symlink escapes (including
  symlinked parents on write and dangling symlinks), binary/control-heavy
  reads, and files over `max_file_bytes`. Writes create missing directories
  inside the workspace, use a temp file + rename in the parent, and set mode
  0644. Listing is sorted with `/` suffixes for directories.
- **`cmd.run`**: `program` must exactly match `allowed_programs`; no shell is
  injected; `/`, `\`, NUL, or empty program names are rejected; argument NUL
  bytes are rejected. Runs in the workspace with a cleared environment limited
  to `PATH`, `LANG=C.UTF-8`, `TZ=UTC`, and temporary
  `HOME`/`TMPDIR`/`GOCACHE`/`GOPATH`; stdin is `/dev/null`; stdout/stderr share
  a capped pipe; timeout or cancellation kills the whole process group (and
  surviving descendants after normal exit).
- **`http.fetch`**: `GET`/`POST` only, URL control characters/userinfo rejected,
  host allowlist (`host`, `*.domain`, optional `:port`; schemes/paths/userinfo
  rejected in rules), public-IP-only by default for IPv4 and IPv6 (blocks
  loopback, private, link-local, CGNAT, multicast, documentation/benchmark
  ranges, ULA, NAT64, 6to4, Teredo embeddings, and non-2000::/3 space),
  DNS-resolved addresses are pinned for the connection (rebinding guard), every
  redirect is revalidated (max 3, method downgrade for 303 and 301/302 POST),
  timeout and output caps are enforced, `allow_private` is an explicit opt-in
  for local/trusted targets only.

API keys are held only in memory by the provider client, redacted from `Debug`,
and never written to transcripts. `reqwest` uses rustls (`rustls-tls`) with
JSON and streaming support; requests send `Authorization: Bearer`,
`User-Agent`, `Accept: application/json`, `x-opencode-session: <session_id>`,
and `stream: true`. Responses may be SSE (`text/event-stream`) or plain JSON;
SSE parsing buffers bytes per line (safe across split UTF-8 and tool-call
argument deltas), reports usage chunks, and handles `[DONE]`. Retries cover
429/500/502/503/504 with `Retry-After` (seconds or HTTP-date, capped at 30s) and
bounded response-body limits.

## Rust workspace layout

```text
rust/
  Cargo.toml / Cargo.lock / rust-toolchain.toml
  rodent-agent/
    src/
      main.rs             CLI flags, built-in/optional config, key setup, resume, daemon preflight
      lib.rs              module exports
      config.rs           built-in default profile, strict optional config, workspace copy/resume
      secrets.rs          key resolution and 0600 checks (redacted key type)
      policy.rs           rodentd Unix-socket HTTP client (health/authorize/complete)
      agent.rs            conversation loop, policy gating, budgets, transcripts, events, session load/save
      session.rs          persistent session files (messages/runs/prompts) under transcript_dir/sessions
      provider/           OpenAI-compatible streaming client + wire types
      tools/              registry/adapters: synthetic, fs.*, cmd.run, http.fetch
      transcript.rs       JSONL writer/IDs/RunSummary
      error.rs            AgentError
      ui/mod.rs           ratatui TUI: app state, events, rendering, terminal loop
```

## Testing

All tests are offline; no live key or provider is needed:

```sh
make rust-check        # cargo fmt --check, clippy -D warnings, cargo test --workspace
cargo test --manifest-path rust/Cargo.toml --workspace
cargo clippy --manifest-path rust/Cargo.toml --workspace --all-targets -- -D warnings
go test ./... -count=1 # Go reference CLI + engine/daemon/harness tests
```

Rust coverage includes: built-in default profile and strict optional config
validation, ephemeral-workspace copying/resume, persistent session save/list/
load/resume; key precedence/permission checks (including fallback `HOME` behavior);
fake Unix-socket `rodentd` round trips and error formatting; a fake
TCP OpenAI-compatible server for SSE (split UTF-8/tool-call deltas/usage),
non-streaming JSON, retries, and errors; adapter security and process-group
tests (`cmd.run`, `fs.*`, `http.fetch` SSRF/redirect/truncation); agent loop
tests for allow/deny/complete-failure/input errors/persistence/budgets/
cancellation/wall-clock and exact transcript record order/shape; and TUI
rendering/interaction tests using ratatui `TestBackend` (compact defaults, click/mouse and keyboard expansion/collapse).

## Removed web workbench

The unreleased browser workbench (Go `rodent-harness ui`,
`internal/playground`, its embedded HTML/CSS/JS/fonts, starter scenario
registry, and workbench docs) has been removed in favor of this terminal
client. `rodentd` endpoints, the Go harness loop/adapters, and `rodent-harness
run`/`validate` (including its scripted `--demo` mode) remain as the reference
CLI.

## Known limitations

- The TUI requires a real terminal (TTY); it is not a headless/piped CLI.
- Unix-like systems only (Unix sockets, process groups, mode bits); Windows is
  not supported.
- Session history is local plain JSON under `<transcript_dir>/sessions/`
  (mode 0600) and includes model/tool content; protect it like transcripts.
  `--new` starts fresh; malformed session files are skipped. If a transcript is
  removed, the resumed TUI shows a notice but the model context still resumes
  from the session file.
- `rodent-agent` is live-model only and requires an API key; scripted demo runs
  are only in the Go reference CLI.
- `fs.*` and `cmd.run` execute as your OS user and are guardrails, not a kernel
  sandbox. Use a container/VM for untrusted code.
- Tagged GitHub release archives include `rodent-agent` for Linux/macOS
  amd64/arm64 alongside the Go binaries and lab; the Docker image includes it
  too. Local `make dist` / `scripts/build-release.sh` builds Go-only archives;
  use `make rust-build` or Cargo for a local Rust binary.
