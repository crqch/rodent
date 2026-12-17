GO ?= go
BIN ?= bin/rodent

.PHONY: build test vet fmt check install clean

build:
	$(GO) build -o $(BIN) ./cmd/rodent

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

fmt:
	gofmt -w .

check: vet test

install:
	$(GO) install ./cmd/rodent

clean:
	rm -rf bin
