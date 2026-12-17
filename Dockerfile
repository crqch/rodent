# syntax=docker/dockerfile:1
# Experimental beta image. The final image ships the Go reference binaries
# and the Rust rodent-agent terminal client, and keeps the Go toolchain so the
# builder/reviewer demo scenarios (cmd.run "go test ./...") work offline
# without an API key.

FROM rust:1-bookworm AS rust-build

WORKDIR /src/rust

COPY rust/Cargo.toml rust/Cargo.lock ./
COPY rust/rodent-agent/Cargo.toml rodent-agent/Cargo.toml
COPY rust/rodent-agent/src rodent-agent/src

RUN cargo build --release --locked -p rodent-agent \
 && mkdir -p /out \
 && cp target/release/rodent-agent /out/rodent-agent

FROM golang:1.24-bookworm AS build

WORKDIR /src
COPY . .

ARG VERSION=0.1.0-beta.2

RUN CGO_ENABLED=0 go build -trimpath \
      -ldflags "-s -w -X github.com/crqch/rodent/internal/cli.Version=${VERSION}" \
      -o /out/rodent ./cmd/rodent \
 && CGO_ENABLED=0 go build -trimpath \
      -ldflags "-s -w -X github.com/crqch/rodent/internal/daemon.Version=${VERSION}" \
      -o /out/rodentd ./cmd/rodentd \
 && CGO_ENABLED=0 go build -trimpath \
      -ldflags "-s -w -X main.version=${VERSION}" \
      -o /out/rodent-harness ./cmd/rodent-harness

FROM golang:1.24-bookworm

RUN useradd --create-home --shell /bin/bash rodent
COPY --from=rust-build /out/rodent-agent /usr/local/bin/
COPY --from=build /out/rodent /out/rodentd /out/rodent-harness /usr/local/bin/
COPY --chown=rodent:rodent --from=rust-build /out/rodent-agent /home/rodent/lab/
COPY --chown=rodent:rodent --from=build /out/rodent /out/rodentd /out/rodent-harness /home/rodent/lab/
COPY --chown=rodent:rodent LICENSE README.md CHANGELOG.md SECURITY.md CONTRIBUTING.md CODE_OF_CONDUCT.md Dockerfile .dockerignore /home/rodent/lab/
COPY --chown=rodent:rodent docs /home/rodent/lab/docs
COPY --chown=rodent:rodent experiments /home/rodent/lab/experiments
COPY --chown=rodent:rodent .devcontainer /home/rodent/lab/.devcontainer

USER rodent
WORKDIR /home/rodent/lab
ENV PATH="/usr/local/go/bin:${PATH}"

CMD ["bash"]
