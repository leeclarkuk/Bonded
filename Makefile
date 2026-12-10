# go from PATH, or the toolchain in ~/.local/go.
GO ?= $(shell command -v go 2>/dev/null || echo $(HOME)/.local/go/bin/go)

.PHONY: build test lint

build:
	$(GO) build -o bin/bonded ./cmd/bonded

test:
	$(GO) test ./...

lint:
	golangci-lint run ./...
