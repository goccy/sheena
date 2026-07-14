# sheena developer tasks.
#
# Development-only tools (golangci-lint, gofumpt) live in tools.mod and run via
# `go tool -modfile=tools.mod`, keeping them out of the runtime go.mod graph.

GO ?= go
TOOLS := $(GO) tool -modfile=tools.mod

.PHONY: all build test cover bench lint fmt tidy tools example

all: build test

build:
	$(GO) build ./...

test:
	# Race-test everything except the wasm-backed interpreters (sh/python,
	# sh/js): a wasm engine is ~100x slower under the race detector (minutes per
	# boot) and its timing assumptions break, so they are tested without -race.
	$(GO) test -race $$($(GO) list ./... | grep -vE '/sh/(python|js)$$')
	$(GO) test ./sh/python/ ./sh/js/

cover:
	./scripts/cover.sh 90

# Build and test the agent-framework integration example. It lives in its own
# module (examples/agentframework/go.mod) so the agent-framework and OpenAI SDK
# dependencies stay out of the root module graph.
example:
	$(GO) -C examples/agentframework build ./...
	$(GO) -C examples/agentframework test ./...

bench:
	$(GO) test -run '^$$' -bench . -benchmem ./...

lint:
	$(TOOLS) golangci-lint run ./...

fmt:
	$(TOOLS) gofumpt -w .

tidy:
	$(GO) mod tidy
	$(GO) mod tidy -modfile=tools.mod

# Install / update dev tools recorded in tools.mod.
tools:
	$(GO) get -tool -modfile=tools.mod github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest
	$(GO) get -tool -modfile=tools.mod mvdan.cc/gofumpt@latest
