# ─────────────────────────────────────────────────────────────────────────────
# OENEXA (ONXC) — Makefile
# ─────────────────────────────────────────────────────────────────────────────

export GOWORK ?= off

MODULE   := github.com/oenexa/oenexa
VERSION  ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "v1.0.0")
LDFLAGS  := -s -w -buildid= -X $(MODULE)/internal/upgrade.version=$(VERSION)
GOFLAGS  ?= -mod=readonly
BINARY   := bin/oenexa-node
GOOS     ?= $(shell go env GOOS)
GOARCH   ?= $(shell go env GOARCH)
BIN_EXT  := $(if $(filter windows,$(GOOS)),.exe,)

.PHONY: all build build-cli build-healthcheck build-all build-linux build-darwin build-windows \
        test test-v test-race test-cover test-submodules bench lint vet gosec govulncheck verify \
        fmt tidy deadcode docker docker-push run-local run-node testnet-up testnet-down testnet-logs \
        wallet-new wallet-show release clean help

## ── Primary targets ──────────────────────────────────────────────────────────

all: test build build-cli build-healthcheck ## Run tests then build all binaries (default)

build:            ## Build the oenexa-node binary for the current platform
	@echo "▶ Building $(BINARY) ($(GOOS)/$(GOARCH))…"
	@mkdir -p bin
	CGO_ENABLED=0 GOOS=$(GOOS) GOARCH=$(GOARCH) \
	  go build $(GOFLAGS) -ldflags="$(LDFLAGS)" -trimpath -o $(BINARY) ./cmd/node
	@echo "  ✓ $(BINARY)"

build-cli:        ## Build the oenexa-cli binary for the current platform
	@echo "▶ Building bin/oenexa-cli$(BIN_EXT) ($(GOOS)/$(GOARCH))…"
	@mkdir -p bin
	CGO_ENABLED=0 GOOS=$(GOOS) GOARCH=$(GOARCH) \
	  go build $(GOFLAGS) -ldflags="$(LDFLAGS)" -trimpath -o bin/oenexa-cli$(BIN_EXT) ./cmd/oenexa-cli
	@echo "  ✓ bin/oenexa-cli$(BIN_EXT)"

build-healthcheck: ## Build the healthcheck binary for the current platform
	@echo "▶ Building bin/healthcheck$(BIN_EXT) ($(GOOS)/$(GOARCH))…"
	@mkdir -p bin
	CGO_ENABLED=0 GOOS=$(GOOS) GOARCH=$(GOARCH) \
	  go build $(GOFLAGS) -ldflags="-s -w -buildid=" -trimpath -o bin/healthcheck$(BIN_EXT) ./cmd/healthcheck
	@echo "  ✓ bin/healthcheck$(BIN_EXT)"

build-linux:      ## Cross-compile for linux/amd64
	GOOS=linux GOARCH=amd64 $(MAKE) build BINARY=bin/oenexa-node-linux-amd64

build-darwin:     ## Cross-compile for darwin/arm64 (Apple Silicon)
	GOOS=darwin GOARCH=arm64 $(MAKE) build BINARY=bin/oenexa-node-darwin-arm64

build-windows:    ## Cross-compile for windows/amd64
	GOOS=windows GOARCH=amd64 $(MAKE) build BINARY=bin/oenexa-node-windows-amd64.exe

build-all: build-linux build-darwin build-windows  ## Build for all platforms

## ── Testing ──────────────────────────────────────────────────────────────────

test:             ## Run all unit tests
	@echo "▶ Running tests…"
	go test $(GOFLAGS) -count=1 -timeout=180s ./...

test-submodules:  ## Run standalone extraction module tests
	@echo "▶ Running oenexa-identity submodule tests…"
	cd deploy/extractions/oenexa-identity && go test $(GOFLAGS) -count=1 -timeout=60s ./...

test-v:           ## Run tests with verbose output
	go test $(GOFLAGS) -v -count=1 -timeout=180s ./...

test-race:        ## Run tests with race detector (requires CGO / gcc)
	go test $(GOFLAGS) -race -count=1 -timeout=300s ./...

test-cover:       ## Run tests with HTML coverage report
	@mkdir -p coverage
	go test $(GOFLAGS) -coverprofile=coverage/coverage.out -timeout=180s ./...
	go tool cover -html=coverage/coverage.out -o coverage/coverage.html
	@echo "  ✓ Coverage report: coverage/coverage.html"

bench:            ## Run benchmarks
	go test $(GOFLAGS) -bench=. -benchmem -timeout=60s ./...

## ── Code quality & Security ──────────────────────────────────────────────────

lint:             ## Run golangci-lint (must be installed)
	@command -v golangci-lint > /dev/null 2>&1 || \
	  (echo "golangci-lint not found — install from https://golangci-lint.run/usage/install/" && exit 1)
	golangci-lint run ./...

vet:              ## Run go vet
	go vet $(GOFLAGS) ./...

gosec:            ## Run gosec security scanner (must be installed)
	@command -v gosec > /dev/null 2>&1 || \
	  (echo "gosec not found — install from https://github.com/securego/gosec" && exit 1)
	gosec -exclude-dir=deploy/extractions ./...
	cd deploy/extractions/oenexa-identity && gosec ./...

govulncheck:      ## Run govulncheck vulnerability scanner (must be installed)
	@command -v govulncheck > /dev/null 2>&1 || \
	  (echo "govulncheck not found — install with: go install golang.org/x/vuln/cmd/govulncheck@latest" && exit 1)
	govulncheck ./...

verify: vet test test-submodules ## Run module verification, vet, and all test suites
	go mod verify

fmt:              ## Format all Go source files
	gofmt -w .
	goimports -w . 2>/dev/null || true

tidy:             ## Tidy go.mod / go.sum
	go mod tidy

deadcode:         ## Report unreachable functions (requires golang.org/x/tools/cmd/deadcode)
	@command -v deadcode > /dev/null 2>&1 || go install golang.org/x/tools/cmd/deadcode@latest
	deadcode -test ./...

## ── Docker ───────────────────────────────────────────────────────────────────

docker:           ## Build the Docker image
	@echo "▶ Building Docker image oenexa-node:$(VERSION)…"
	docker build \
	  --build-arg VERSION=$(VERSION) \
	  --tag oenexa-node:$(VERSION) \
	  --tag oenexa-node:latest \
	  .

docker-push:      ## Push Docker image to registry (set REGISTRY env var)
	@[ -n "$(REGISTRY)" ] || (echo "REGISTRY is not set" && exit 1)
	docker tag oenexa-node:$(VERSION) $(REGISTRY)/oenexa-node:$(VERSION)
	docker tag oenexa-node:latest     $(REGISTRY)/oenexa-node:latest
	docker push $(REGISTRY)/oenexa-node:$(VERSION)
	docker push $(REGISTRY)/oenexa-node:latest

## ── Local node ───────────────────────────────────────────────────────────────

run-local: build build-cli ## Build and start a local standalone devnet node (requires ONXC_PASSWORD)
	@[ -n "$(ONXC_PASSWORD)" ] || (echo "Set ONXC_PASSWORD env var first" && exit 1)
	@echo "▶ Starting local standalone devnet node…"
	$(BINARY) start \
	  --config configs/local-dev.toml

run-node: build   ## Build and start a local node (miner, testnet config; requires ONXC_PASSWORD)
	@[ -n "$(ONXC_PASSWORD)" ] || (echo "Set ONXC_PASSWORD env var first" && exit 1)
	@echo "▶ Starting local testnet node…"
	$(BINARY) start \
	  --config configs/testnet.toml \
	  --miner \
	  --rpc-listen 127.0.0.1:8545 \
	  --metrics \
	  --metrics-addr 127.0.0.1:9090

testnet-up:       ## Start the Docker Compose testnet stack
	@cp -n configs/mainnet.toml data/config.toml 2>/dev/null || true
	docker compose up -d

testnet-down:     ## Stop the Docker Compose testnet stack
	docker compose down

testnet-logs:     ## Tail logs from the Docker Compose stack
	docker compose logs -f

## ── Wallet helpers ───────────────────────────────────────────────────────────

wallet-new: build ## Create a new wallet (prompts for password via env ONXC_PASSWORD)
	@[ -n "$(ONXC_PASSWORD)" ] || (echo "Set ONXC_PASSWORD env var first" && exit 1)
	$(BINARY) wallet new --datadir ~/.onxc

wallet-show: build ## Show the address in the default keystore
	$(BINARY) wallet show --datadir ~/.onxc

## ── Release ──────────────────────────────────────────────────────────────────

release: verify build-all ## Full release: verify + test + cross-compile all platforms
	@echo "▶ Release $(VERSION) artifacts:"
	@ls -lh bin/

## ── Housekeeping ─────────────────────────────────────────────────────────────

clean:            ## Remove build artefacts
	rm -rf bin/ coverage/

help:             ## Show this help message
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | \
	  awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-20s\033[0m %s\n", $$1, $$2}'
