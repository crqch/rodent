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
- **Improve the local playground or share an integration idea**: see
  [`docs/PLAYGROUND.md`](docs/PLAYGROUND.md) and
  [`docs/UI_LAYER_PROPOSAL.md`](docs/UI_LAYER_PROPOSAL.md); open a Discussion
  or issue before large UI/API changes.
- **Fix bugs or improve docs**: keep changes focused and include tests when
  behavior changes.

## Development setup

Requirements: **Go 1.24+** on a Unix-like OS (Linux or macOS; Windows is not
supported in `0.1.x`). Python 3 and `jq` are optional helper tools for local
inspection; they are not required to build or test.

```sh
git clone https://github.com/crqch/rodent.git
cd rodent
make check          # go vet ./... && go test ./...
make build          # bin/rodent, bin/rodentd, bin/rodent-harness
```

Useful commands:

```sh
make test
go test ./internal/harness ./internal/engine ./internal/daemon -count=1
make dist           # cross-compiles release archives into dist/ (needs tar + sha256sum/shasum)
```

Tests should not require a live model key or network access. The end-to-end
harness tests use a deterministic fake OpenAI-compatible server and a real
`rodentd` Unix socket. If you run live scenarios locally, never commit `.rodent/`
state, transcripts, API keys, or generated binaries.

## Where things live

| Path | What it does |
|---|---|
| `cmd/rodent`, `internal/cli` | Operator CLI, state lock/load/save, renderers, monitor, reachability |
| `cmd/rodentd`, `internal/daemon` | Unix-socket data-plane API, fresh per-request state, socket lifecycle |
| `internal/policy` | Wire types + Unix-socket client shared by daemon and harness |
| `cmd/rodent-harness`, `internal/harness` | Agent loop, config, transcripts, budgets, demo/key handling, workspace copies |
| `internal/harness/provider` | OpenAI-compatible Chat Completions client + scripted demo provider |
| `internal/harness/toolkit` | Safe adapters: synthetic, `fs.*`, `cmd.run`, `http.fetch` |
| `internal/engine` | State, DNS, RIB, firewall, packet walk, `Authorize`/`Complete` |
| `internal/manifest`, `internal/model`, `internal/netstack` | Manifest compiler, topology validation, packet codecs/checksums |
| `experiments/` | Scenario configs, demo turns, fixture workspace, guided notes |
| `lab/`, `docs/` | Embedded default manifest, release notes, UI proposal |

## Invariants to preserve

Pull requests touching policy, adapters, or the harness must keep these true:

1. **Authorize before execute.** No real adapter side effect may happen before
   `rodentd` returns `allowed: true`; denied calls must never execute.
2. **Fail closed.** Policy/transport/completion failures must not silently
   allow tool execution or skip audit records. If completion fails after an
   adapter ran, record the executed result in the transcript before failing.
3. **No admin surface in the data plane.** Do not add topology, firewall, WAN,
   or state-editing endpoints to `rodentd` or `internal/policy`. Operator
   administration belongs in the local CLI (or a separately scoped local
   admin/UI server, if one is added).
4. **Never expose secrets.** Keys come only from env/key files; never accept
   them in config values, log them, put them in transcripts, or pass them to
   model/tool processes. Key files must reject group/other permissions.
5. **Respect tool boundaries.** Filesystem adapters stay inside the configured
   workspace root (including symlink resolution); `cmd.run` keeps its
   allowlist/no-shell/sanitized-env/timeout/process-group cleanup; `http.fetch`
   keeps host allowlists, private-IP/DNS-rebinding protections, redirect
   validation, and output/body caps.
6. **Limits are real.** Turns, tool calls, tokens, allowance, and wall clock
   must stop a run. Tool calls on the final allowed model turn are refused
   because no turn remains to consume their results.
7. **Keep `rodent trace` compatible.** Existing CLI/JSON trace semantics and
   tests should stay green when changing the engine.

Add regression tests for every bug fix, especially in `internal/engine`,
`internal/daemon`, `internal/harness`, and `internal/harness/toolkit`.

## Coding style and pull requests

- Run `gofmt` on Go files; keep `go vet ./...` and `go test ./...` clean.
- Prefer the Go standard library; avoid adding dependencies without a clear
  reason (the beta currently has none).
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
   `Release` workflow tests, cross-builds Linux/macOS amd64/arm64 archives,
   writes `SHA256SUMS`, and publishes a GitHub prerelease for hyphenated tags.
4. Verify the downloaded archive and checksum, then announce in Discussions.

## Questions and ideas

Use GitHub Discussions for questions, show-and-tell experiments, and UI/API
ideas; use issues for concrete bugs and scoped feature requests. Please keep
shared logs free of secrets and personal data.
