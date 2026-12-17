.DEFAULT_GOAL := help

GO ?= go
GOTOOLCHAIN ?= auto
VERSION_PKG := github.com/futuretea/rancher-mcp-server/pkg/core/version
BINARY := bin/rancher-ops-mcp
VERSION ?= 0.4.0
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || printf unknown)
BUILD_DATE ?= $(shell date -u '+%Y-%m-%dT%H:%M:%SZ')
LDFLAGS := -s -w \
	-X '$(VERSION_PKG).Version=$(VERSION)' \
	-X '$(VERSION_PKG).GitCommit=$(COMMIT)' \
	-X '$(VERSION_PKG).BuildDate=$(BUILD_DATE)'

.PHONY: help
help: ## Show available targets
	@awk 'BEGIN {FS = ":.*##"; printf "Usage:\n  make <target>\n\n"} /^[a-zA-Z0-9_.-]+:.*##/ {printf "  %-18s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

.PHONY: fmt
fmt: ## Format Go sources
	GOTOOLCHAIN=$(GOTOOLCHAIN) $(GO) fmt ./...

.PHONY: fmt-check
fmt-check: ## Fail when Go sources are not formatted
	@test -z "$$(gofmt -l $$(find . -name '*.go' -not -path './vendor/*'))" || \
		(echo "Go sources need formatting:"; gofmt -l $$(find . -name '*.go' -not -path './vendor/*'); exit 1)

.PHONY: vet
vet: ## Run go vet
	GOTOOLCHAIN=$(GOTOOLCHAIN) $(GO) vet ./...

.PHONY: test
test: ## Run unit tests
	GOTOOLCHAIN=$(GOTOOLCHAIN) $(GO) test ./...

.PHONY: race
race: ## Run unit tests with the race detector
	GOTOOLCHAIN=$(GOTOOLCHAIN) $(GO) test -race ./...

.PHONY: check
check: fmt-check vet test race ## Run required quality gates

.PHONY: build
build: ## Build the local binary under bin/
	mkdir -p bin
	CGO_ENABLED=0 GOTOOLCHAIN=$(GOTOOLCHAIN) $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BINARY) ./cmd/rancher-mcp-server

.PHONY: lint
lint: ## Run golangci-lint when installed
	@command -v golangci-lint >/dev/null || (echo "golangci-lint is not installed"; exit 1)
	golangci-lint run

.PHONY: clean
clean: ## Remove local build output
	rm -rf bin coverage.out coverage.html
