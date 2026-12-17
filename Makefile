GO ?= go
BIN_DIR ?= bin

.PHONY: build test vet fmt check install clean

build:
	$(GO) build -o $(BIN_DIR)/rodent ./cmd/rodent
	$(GO) build -o $(BIN_DIR)/rodentd ./cmd/rodentd
	$(GO) build -o $(BIN_DIR)/rodent-harness ./cmd/rodent-harness

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

fmt:
	gofmt -w .

check: vet test

install:
	$(GO) install ./cmd/rodent ./cmd/rodentd ./cmd/rodent-harness

clean:
	rm -rf $(BIN_DIR)
