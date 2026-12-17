GO ?= go
CARGO ?= cargo
BIN_DIR ?= bin
VERSION ?= 0.1.0-beta.1

CLI_LDFLAGS := -s -w -X github.com/crqch/rodent/internal/cli.Version=$(VERSION)
DAEMON_LDFLAGS := -s -w -X github.com/crqch/rodent/internal/daemon.Version=$(VERSION)
HARNESS_LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: build test vet fmt check rust-build rust-test rust-fmt rust-clippy rust-check install dist clean

build:
	$(GO) build -trimpath -ldflags "$(CLI_LDFLAGS)" -o $(BIN_DIR)/rodent ./cmd/rodent
	$(GO) build -trimpath -ldflags "$(DAEMON_LDFLAGS)" -o $(BIN_DIR)/rodentd ./cmd/rodentd
	$(GO) build -trimpath -ldflags "$(HARNESS_LDFLAGS)" -o $(BIN_DIR)/rodent-harness ./cmd/rodent-harness

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

fmt:
	gofmt -w .

check: vet test rust-check

rust-build:
	$(CARGO) build --manifest-path rust/Cargo.toml --release -p rodent-agent
	install -d $(BIN_DIR)
	install -m 755 rust/target/release/rodent-agent $(BIN_DIR)/rodent-agent

rust-test:
	$(CARGO) test --manifest-path rust/Cargo.toml --workspace

rust-fmt:
	$(CARGO) fmt --manifest-path rust/Cargo.toml --all -- --check

rust-clippy:
	$(CARGO) clippy --manifest-path rust/Cargo.toml --workspace --all-targets -- -D warnings

rust-check: rust-fmt rust-clippy rust-test

install:
	$(GO) install -trimpath ./cmd/rodent ./cmd/rodentd ./cmd/rodent-harness

dist:
	./scripts/build-release.sh "$(VERSION)" dist

clean:
	rm -rf $(BIN_DIR) dist
