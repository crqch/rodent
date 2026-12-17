# Security policy

`rodent` is an experimental beta research tool, not a hardened security
boundary. It is designed to make agent network policy and tool gating
inspectable; it is not a substitute for OS/container isolation, sandboxing, or
production access control.

## Supported versions

| Version | Supported |
|---|---|
| `0.1.x` (beta) | Yes, best-effort security fixes |
| Older / untagged builds | No |

## Reporting a vulnerability

Please **do not open a public issue** for a vulnerability that could let an
agent bypass network policy, execute a blocked tool, leak a configured API
key, or escape a tool adapter's documented workspace/allowlist restrictions.

Use GitHub's private vulnerability reporting on this repository:

1. Open the repository's **Security** tab.
2. Select **Report a vulnerability** (GitHub Security Advisory).
3. Include the version/tag, config, reproduction steps, and impact. Redact API
   keys and other secrets.

If private reporting is unavailable, open a minimal public issue asking the
maintainers for a private channel without disclosing exploit details.

## Threat model and guarantees

These are the intended guarantees for this beta:

- **Authorize before execute.** `rodent-harness` calls `rodentd
  /v1/authorize` before any real tool adapter runs. A call is executed only
  when the policy decision has `allowed: true`. Denied calls return a tool
  result to the model and never reach the adapter.
- **Source identity is pinned by the harness.** The model does not choose the
  source agent; the run config does. Tool calls are mapped to configured
  network services; the model cannot select an arbitrary destination service.
- **Policy errors fail closed.** If `rodentd` is unreachable, a request is
  malformed, or `/v1/complete` fails, the harness stops the run rather than
  silently executing or ignoring the audit path. If completion fails after an
  adapter ran, the transcript records the executed `tool_result` (including
  `completion_error`) before the run exits.
- **Data-plane/admin separation.** The `rodentd` Unix socket exposes only
  `/v1/health`, `/v1/authorize`, and `/v1/complete`. It has no topology,
  firewall, WAN, or state-editing endpoints. Operator administration stays in
  the local `rodent` CLI and the local state file.
- **Local sockets and state.** The `rodentd` socket is created with mode
  `0600`; it refuses to replace a non-socket or foreign-owned path. State and
  its lock are local files controlled by the invoking user.
- **Secrets stay out of config and transcripts.** API keys are read from
  `model.api_key_file` / `--api-key-file`, an environment variable
  (`OPENCODE_API_KEY` by default), or `~/.config/rodent/opencode.key`. Key
  files with group/other permissions are rejected; key values are never
  logged or written to transcripts. The model never receives the key.
- **Local harness workbench stays local and server-side.** `rodent-harness ui`
  binds loopback only, exchanges a random printed token for an `HttpOnly`,
  `SameSite=Strict` cookie, rejects cross-origin/cross-site requests, requires
  `X-Rodent-Request: 1` on mutating requests, bounds strict JSON bodies, and
  serves a strict self-only CSP. Config documents from the browser may set
  agent/prompt/model, tools/adapters, limits, and a **relative** workspace
  contained in `--workspace-root` (symlinks leaving the root are rejected).
  They may not set `policy.socket`, `transcript_dir`, `system_prompt_file`, or
  `model.api_key_file`; config files are slug-named `<id>.json` under
  `--config-root`, and starter template IDs are reserved. API keys remain in
  the Go process and are never returned to the browser; validation/health
  expose only a boolean and non-secret source label. The browser cannot edit
  firewall rules, links, or lab state.

## Important limitations (not vulnerabilities)

- **`fs.*`, `cmd.run`, and `http.fetch` are process-level guardrails, not a
  kernel sandbox.** `cmd.run` runs allowlisted programs as the same OS user as
  the harness, in the workspace directory, without a shell and with a
  sanitized environment. An allowlisted program can still do anything that
  user can do. Run untrusted code or risky tools inside a container/VM and do
  not expose programs whose arguments can escape the workspace intent.
- **Operators and local users are trusted.** Anyone who can edit
  `.rodent/state.json`, the harness config, or the binaries, or who controls
  the harness process environment, can bypass the emulator's intent. State
  files are not signed or tamper-evident.
- **The emulated network is a userspace model.** There are no kernel network
  namespaces, TUN/TAP devices, or OS-enforced VLANs. TCP after the validated
  SYN and tool responses are modeled logically. It is an experiment in policy
  and topology, not a network containment kernel.
- **Model/provider behavior is out of scope.** Prompt injection, model
  mistakes, provider outages, and data handling by third-party model APIs are
  outside this project's control. Review your model provider's terms and
  privacy settings.
- **Live keys and third-party services.** Keep API keys private, use
  Models-only scoped keys, rotate them if exposed, and follow your provider's
  terms. OpenCode Go's free-tier chat models are restricted to OpenCode's own
  app; paid/Go models are required for external harnesses.
- **Windows is unsupported** in `0.1.x` (Unix sockets, `flock`, process
  groups). Use Linux, macOS, WSL, or the container.
- **No hosted dashboard or MCP bridge.** The local workbench is a loopback
  single-user tool, not a remote service, and it adds no admin endpoints to
  `rodentd`. `rodentd` is not a model endpoint, and existing coding harnesses
  cannot be made policy-enforced by pointing them at it.
- **The workbench shares your user's authority.** `fs.*` and `cmd.run`
  adapters launched from the UI run as your OS user, just like the CLI, and
  the local operator can edit model endpoints, tool allowlists, and workspaces
  inside `--workspace-root` — the same authority as editing a config file. Do
  not expose the loopback server to untrusted machines or users. See
  [`docs/WORKBENCH.md`](docs/WORKBENCH.md).

## Adapter security notes

- **Workspace tools**: paths must be relative; traversal, absolute paths,
  symlink escapes, binary reads, and files over the configured size limit are
  rejected. Writes use temp files and rename inside the workspace root.
- **`cmd.run`**: no shell is injected; `program` must exactly match
  `allowed_programs`; NUL bytes are rejected; timeout kills the process group;
  after the main process exits, any remaining process-group descendants are
  killed. Environment is limited to `PATH`, `LANG`, `TZ`, and temporary
  `HOME`/`TMPDIR`/`GOCACHE`/`GOPATH`; inherited secrets are not passed.
- **`http.fetch`**: only GET/POST; host allowlist (exact or `*.domain`, with
  optional port); userinfo rejected; public-IP-only by default with
  DNS-rebinding-guarded dialing; redirects revalidated (max 3); response body
  capped. `allow_private` is an explicit opt-in and should not be enabled for
  untrusted prompts.
- **Synthetic adapter**: no side effects.

## Dependency and release surface

The project has no third-party Go module dependencies. Release archives and
`SHA256SUMS` are produced by the tag-triggered GitHub Actions workflow. Verify
downloads against `SHA256SUMS` before running.

If you find a gap in these statements, please report it privately as above.
