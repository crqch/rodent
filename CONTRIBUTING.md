# Contributing to rodent

Thanks for experimenting with rodent! This is an early beta; bug reports,
experiment ideas, policy-scenario proposals, docs fixes, and focused pull
requests are all welcome.

Please be respectful and follow the [Code of Conduct](CODE_OF_CONDUCT.md).
For security issues, follow [SECURITY.md](SECURITY.md) instead of opening a
public issue.

## Ways to contribute

- **Try the demo and report rough edges.** No API key is needed:
  ```sh
  make build
  ./bin/rodent reset
  ./bin/rodentd &
  ./bin/rodent-harness run --demo --config experiments/configs/scout-research.json
  ```
- **Propose an experiment**: a new `.net` manifest, harness config, fixture
  workspace, and expected allow/deny outcomes. Add it under `experiments/` and
  describe the scenario in your issue or PR.
- **Improve the terminal agent client or share an integration idea**: see
  [`docs/RUST_AGENT.md`](docs/RUST_AGENT.md); open a Discussion or issue before
  large TUI/API changes. The earlier unreleased browser workbench was removed
  in favor of the Rust client.
- **Fix bugs or improve docs**: keep changes focused and include tests when
  behavior changes.

## Development setup

Requirements: **Go 1.24+** for the emulator/daemon/reference CLI, and a stable
**Rust** toolchain for the terminal client (`rodent-agent`), on a Unix-like OS
(Linux or macOS; Windows is not supported in `0.1.x`). Python 3 and `jq` are
optional helper tools for local inspection; they are not required to build or
test. The Rust workspace pins its stable toolchain in
`rust/rust-toolchain.toml` and crate versions in `rust/Cargo.lock`.

```sh
git clone https://github.com/crqch/rodent.git
cd rodent
make check          # go vet ./... + go test ./... + rust fmt/clippy/test
make build          # bin/rodent, bin/rodentd, bin/rodent-harness
make rust-build     # release rodent-agent binary -> bin/rodent-agent
```

Useful commands:

```sh
make test
make rust-test      # cargo test --manifest-path rust/Cargo.toml --workspace
make rust-clippy    # -D warnings across workspace + all targets
make rust-fmt       # cargo fmt --check
go test ./internal/harness ./internal/engine ./internal/daemon -count=1
make dist           # cross-compiles Go release archives into dist/ (needs tar + sha256sum/shasum)
```

Tests should not require a live model key or network access. Go end-to-end
harness tests use a deterministic fake OpenAI-compatible server and a real
`rodentd` Unix socket. Rust tests use a fake Unix-socket `rodentd`, a fake SSE /
JSON OpenAI-compatible HTTP server, temp workspaces, and ratatui `TestBackend`.
If you run live scenarios locally, never commit `.rodent/` state, transcripts,
API keys, or generated binaries.

## Where things live

| Path | What it does |
|---|---|
| `cmd/rodent`, `internal/cli` | Operator CLI, state lock/load/save, renderers, monitor, reachability |
| `cmd/rodentd`, `internal/daemon` | Unix-socket data-plane API, fresh per-request state, socket lifecycle |
| `internal/policy` | Wire types + Unix-socket client shared by daemon and harness |
| `cmd/rodent-harness`, `internal/harness` | Go reference agent loop, config, transcripts, budgets, scripted demo/key handling, workspace copies |
| `internal/harness/provider` | Go OpenAI-compatible Chat Completions client + scripted demo provider |
| `internal/harness/toolkit` | Go reference adapters: synthetic, `fs.*`, `cmd.run`, `http.fetch` |
| `rust/rodent-agent` | Rust terminal client (`rodent-agent`): ratatui TUI, configless built-in profile, saved sessions/history, optional strict config, direct policy client, streaming provider, adapters, transcripts |
| `internal/engine` | State, DNS, RIB, firewall, packet walk, `Authorize`/`Complete` |
| `internal/manifest`, `internal/model`, `internal/netstack` | Manifest compiler, topology validation, packet codecs/checksums |
| `experiments/` | Scenario configs, demo turns, fixture workspace, guided notes |
| `lab/`, `docs/` | Embedded default manifest, release notes, `docs/RUST_AGENT.md` |

## Invariants to preserve

Pull requests touching policy, adapters, or either harness must keep these
true:

1. **Authorize before execute.** No real adapter side effect may happen before
   `rodentd` returns `allowed: true`; denied calls must never execute. This
   applies to `rodent-agent` and Go `rodent-harness` alike.
2. **Fail closed.** Policy/transport/completion failures must not silently
   allow tool execution or skip audit records. If completion fails after an
   adapter ran, record the executed result in the transcript before failing.
   Keep `policy.complete` independent of cancellation so executed adapters are
   audited.
3. **No admin surface in the data plane.** Do not add topology, firewall, WAN,
   or state-editing endpoints to `rodentd` or `internal/policy`. Operator
   administration belongs in the local CLI; the terminal client opens no
   listening socket and adds no admin/run API.
4. **Never expose secrets.** Keys come only from env/key files; never accept
   them in config values, log them, put them in transcripts, or pass them to
   model/tool processes. Key files must reject group/other permissions.
5. **Respect tool boundaries.** Filesystem adapters stay inside the configured
   workspace root (including symlink resolution); `cmd.run` keeps its
   allowlist/no-shell/sanitized-env/timeout/process-group cleanup; `http.fetch`
   keeps host allowlists, private-IP/DNS-rebinding protections, redirect
   validation, and output/body caps. Rust and Go adapters must stay in parity.
6. **Limits are real.** Turns, tool calls, tokens, allowance, and wall clock
   must stop a run. Tool calls on the final allowed model turn are refused
   because no turn remains to consume their results.
7. **Keep `rodent trace` compatible.** Existing CLI/JSON trace semantics and
   tests should stay green when changing the engine.

Add regression tests for every bug fix, especially in `internal/engine`,
`internal/daemon`, `internal/harness`, `internal/harness/toolkit`, and
`rust/rodent-agent/src`.

## Coding style and pull requests

- Run `gofmt` on Go files; keep `go vet ./...` and `go test ./...` clean. For
  Rust, run `cargo fmt --all`, `cargo clippy --workspace --all-targets -- -D
  warnings`, and `cargo test --workspace` from `rust/` (or `make rust-check`).
- Prefer the Go standard library; avoid adding Go module dependencies without a
  clear reason (the beta currently has none). Rust dependencies are pinned in
  `rust/Cargo.lock`; call out new crates in the PR summary.
- Use clear commit messages (e.g. `feat:`, `fix:`, `docs:`, `ci:`), keep
  unrelated changes separate, and update README/CHANGELOG when user-facing
  behavior changes.
- PRs should include: what changed, how it was tested, and any security or
  compatibility impact. Use the pull-request template.
- For new tool adapters or network features, document the safety boundary and
  add tests for allow, deny, and malformed-input paths.

## Release process (maintainers)

1. Update version defaults and `CHANGELOG.md` / `docs/releases/<tag>.md`.
2. Ensure CI on `master` is green (`gofmt`, vet, full tests, build/smoke).
3. Tag `v<version>` (beta tags include `-beta.N`) and push the tag. The
   `Release` workflow tests, builds Linux/macOS amd64/arm64 archives (including
   a native `rodent-agent` binary per platform), writes `SHA256SUMS`, and
   publishes a GitHub prerelease for hyphenated tags.
4. Verify the downloaded archive and checksum, then announce in Discussions.

## Questions and ideas

Use GitHub Discussions for questions, show-and-tell experiments, and UI/API
ideas; use issues for concrete bugs and scoped feature requests. Please keep
shared logs free of secrets and personal data.
