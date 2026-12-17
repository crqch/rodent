GO ?= go
BIN_DIR ?= bin
VERSION ?= 0.1.0-beta.1

CLI_LDFLAGS := -s -w -X github.com/crqch/rodent/internal/cli.Version=$(VERSION)
DAEMON_LDFLAGS := -s -w -X github.com/crqch/rodent/internal/daemon.Version=$(VERSION)
HARNESS_LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: build test vet fmt check install dist clean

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

check: vet test

install:
	$(GO) install -trimpath ./cmd/rodent ./cmd/rodentd ./cmd/rodent-harness

dist:
	./scripts/build-release.sh "$(VERSION)" dist

clean:
	rm -rf $(BIN_DIR) dist
