# Fixture workspace

A tiny zero-dependency Go package used by the rodent harness experiments.

`go test ./...` currently fails because `calc.go` subtracts instead of adding.
The harness tool adapters (`fs.read`, `fs.write`, `cmd.run`) are scoped to a
workspace directory; runs using `ephemeral_workspace` copy this directory into
`.rodent/runs/workspaces/<run-id>/workspace` so the fixture stays clean.
