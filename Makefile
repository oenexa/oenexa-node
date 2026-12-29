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

TEST_FLAGS ?= -timeout=180s
BASE_REF   ?=

.PHONY: all build build-cli build-healthcheck build-bench build-all build-linux build-darwin build-windows \
        test test-full test-changed test-stamp test-v test-race test-race-changed test-cover \
        test-submodules fuzz-changed bench bench-suite chaos soak lint vet gosec govulncheck \
        verify verify-changed verify-stamp verify-full stamp-status clean-stamps \
        fmt tidy deadcode docker docker-push run-local run-node testnet-up testnet-down testnet-logs \
        wallet-new wallet-show release release-artifacts clean help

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

build-bench:      ## Build the onx-bench Policy Sec. 21 benchmark binary
	@echo "▶ Building bin/onx-bench$(BIN_EXT) ($(GOOS)/$(GOARCH))…"
	@mkdir -p bin
	CGO_ENABLED=0 GOOS=$(GOOS) GOARCH=$(GOARCH) \
	  go build $(GOFLAGS) -ldflags="-s -w -buildid=" -trimpath -o bin/onx-bench$(BIN_EXT) ./cmd/onx-bench
	@echo "  ✓ bin/onx-bench$(BIN_EXT)"

build-linux:      ## Cross-compile for linux/amd64
	GOOS=linux GOARCH=amd64 $(MAKE) build BINARY=bin/oenexa-node-linux-amd64

build-darwin:     ## Cross-compile for darwin/arm64 (Apple Silicon)
	GOOS=darwin GOARCH=arm64 $(MAKE) build BINARY=bin/oenexa-node-darwin-arm64

build-windows:    ## Cross-compile for windows/amd64
	GOOS=windows GOARCH=amd64 $(MAKE) build BINARY=bin/oenexa-node-windows-amd64.exe

build-all: build-linux build-darwin build-windows  ## Build for all platforms

## ── Testing ──────────────────────────────────────────────────────────────────

test:             ## Run all unit tests (uses Go native test cache)
	@echo "▶ Running tests (Go cached)…"
	go test $(GOFLAGS) $(TEST_FLAGS) ./...

test-full:        ## Run all unit tests uncached (-count=1)
	@echo "▶ Running uncached full unit test suite…"
	go test $(GOFLAGS) -count=1 $(TEST_FLAGS) ./...
	cd deploy/extractions/oenexa-identity && go test $(GOFLAGS) -count=1 -timeout=60s ./...

test-changed:     ## Run tests only for changed packages and reverse dependents
	@echo "▶ Running delta tests for affected packages…"
	bash scripts/delta-check.sh test-changed "$(BASE_REF)" -- $(GOFLAGS) $(TEST_FLAGS)

test-stamp:       ## Test packages with content-addressed task checkpoints (skips finished unchanged packages)
	@echo "▶ Running checkpointed package tests…"
	bash scripts/delta-check.sh stamp-pkgs

fuzz-changed:     ## Run fuzz smoke tests only for affected packages
	@echo "▶ Running delta fuzz smoke tests…"
	bash scripts/delta-check.sh fuzz-changed "$(BASE_REF)"

test-submodules:  ## Run standalone extraction module tests (cached)
	@echo "▶ Running oenexa-identity submodule tests…"
	cd deploy/extractions/oenexa-identity && go test $(GOFLAGS) -timeout=60s ./...

test-v:           ## Run tests with verbose output (cached; set TEST_FLAGS="-count=1 -timeout=180s" to force)
	go test $(GOFLAGS) -v $(TEST_FLAGS) ./...

test-race:        ## Run tests with race detector (requires CGO / gcc)
	go test $(GOFLAGS) -race -timeout=300s ./...

test-race-changed: ## Run race tests only for changed packages and reverse dependents
	bash scripts/delta-check.sh test-changed "$(BASE_REF)" -- $(GOFLAGS) -race -timeout=300s

test-cover:       ## Run tests with HTML coverage report
	@mkdir -p coverage
	go test $(GOFLAGS) -coverprofile=coverage/coverage.out -timeout=180s ./...
	go tool cover -html=coverage/coverage.out -o coverage/coverage.html
	@echo "  ✓ Coverage report: coverage/coverage.html"

bench:            ## Run Go micro & cluster benchmarks (skips unit tests cleanly)
	go test $(GOFLAGS) -run=^$$ -bench=. -benchmem -timeout=120s ./...

bench-suite:      ## Run reproducible Policy Sec. 21 suite and update docs/BENCHMARKS.md
	bash scripts/run-benchmarks.sh

chaos:            ## Run pre-mainnet partition, jitter, rolling-crash & snapshot chaos suite
	bash scripts/run-chaos-soak.sh

soak:             ## Run sustained multi-node chaos & RPC/block soak campaign (override OENEXA_CHAOS_DURATION / OENEXA_SOAK_DURATION)
	OENEXA_CHAOS_DURATION=$${OENEXA_CHAOS_DURATION:-15s} OENEXA_SOAK_DURATION=$${OENEXA_SOAK_DURATION:-15s} bash scripts/run-chaos-soak.sh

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

verify: vet test test-submodules ## Run cached module verification, vet, and test suites
	go mod verify

verify-changed:   ## Run go vet + delta package tests for changed packages only
	go vet $(GOFLAGS) ./...
	bash scripts/delta-check.sh test-changed "$(BASE_REF)" -- $(GOFLAGS) $(TEST_FLAGS)

verify-stamp:     ## Run checkpointed vet, package tests, and mod verify (skips finished tasks)
	bash scripts/delta-check.sh stamp vet go.mod go.sum . -- go vet $(GOFLAGS) ./...
	bash scripts/delta-check.sh stamp vet-submodule deploy/extractions/oenexa-identity -- bash -c 'cd deploy/extractions/oenexa-identity && go vet $(GOFLAGS) ./...'
	bash scripts/delta-check.sh stamp-pkgs
	bash scripts/delta-check.sh stamp mod-verify go.mod go.sum -- go mod verify

verify-full: vet test-full ## Force uncached full verification gate for release builds
	go mod verify
	cd deploy/extractions/oenexa-identity && go mod verify

stamp-status:     ## Show recorded task checkpoints and fingerprints
	bash scripts/delta-check.sh stamp-status

clean-stamps:     ## Clear cached task checkpoints (forces re-run on next stamp target)
	bash scripts/delta-check.sh stamp-clear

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

run-node: build   ## Build and start a local node (miner, testnet config; requires ONXC_TESTNET_PASSWORD or ONXC_PASSWORD)
	@[ -n "$(or $(ONXC_TESTNET_PASSWORD),$(ONXC_PASSWORD))" ] || (echo "Set ONXC_TESTNET_PASSWORD (or ONXC_PASSWORD) env var first" && exit 1)
	@echo "▶ Starting local testnet node (isolated ports 18545/18765/19090)…"
	ONXC_PASSWORD="$(or $(ONXC_TESTNET_PASSWORD),$(ONXC_PASSWORD))" $(BINARY) start \
	  --config configs/testnet.toml \
	  --miner

testnet-up:       ## Start the isolated Docker Compose testnet stack
	@[ -n "$(ONXC_TESTNET_PASSWORD)" ] || (echo "Set ONXC_TESTNET_PASSWORD env var first (isolated from production ONXC_PASSWORD)" && exit 1)
	docker compose -f docker-compose.testnet.yml up -d

testnet-down:     ## Stop the isolated Docker Compose testnet stack
	docker compose -f docker-compose.testnet.yml down

testnet-logs:     ## Tail logs from the isolated Docker Compose testnet stack
	docker compose -f docker-compose.testnet.yml logs -f

## ── Wallet helpers ───────────────────────────────────────────────────────────

wallet-new: build ## Create a new wallet (prompts for password via env ONXC_PASSWORD)
	@[ -n "$(ONXC_PASSWORD)" ] || (echo "Set ONXC_PASSWORD env var first" && exit 1)
	$(BINARY) wallet new --datadir ~/.onxc

wallet-show: build ## Show the address in the default keystore
	$(BINARY) wallet show --datadir ~/.onxc

## ── Release ──────────────────────────────────────────────────────────────────

release-artifacts: ## Cross-compile reproducible release assets + SHA-3-256 digests (+ optional ML-DSA-65 signatures)
	VERSION=$(VERSION) bash scripts/build-release.sh

release: verify-full release-artifacts ## Full release: uncached verify + reproducible signed/checksummed release bundle
	@echo "▶ Release $(VERSION) artifacts:"
	@ls -lh dist/release/

## ── Housekeeping ─────────────────────────────────────────────────────────────

clean:            ## Remove build artefacts
	rm -rf bin/ coverage/ dist/

help:             ## Show this help message
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | \
	  awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-20s\033[0m %s\n", $$1, $$2}'
