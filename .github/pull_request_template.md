## What changed

<!-- A short description of the change and why it is needed. -->

## Checklist

- [ ] `gofmt` is clean, `go vet ./...` passes, and `go test ./...` passes.
- [ ] The change preserves: authorize-before-execute, fail-closed policy/completion behavior, no admin surface in `rodentd`/`internal/policy`, and no secrets in configs/transcripts/logs.
- [ ] Adapter/security changes include allow, deny, and malformed-input tests and document their safety boundary.
- [ ] README / CHANGELOG / release notes updated when behavior, config, CLI, or security posture changes.
- [ ] No API keys, `.rodent/` state, run transcripts, or local binaries are included.

## Testing

<!-- Commands or scenarios run, and their results. Mention whether `--demo` covers it or a fake provider is used. -->

## Security / compatibility notes

<!-- Any effect on policy boundaries, sockets, key handling, config/state compatibility, or existing CLI/JSON output. Write "none" if not applicable. -->
