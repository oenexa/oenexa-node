# Changelog: oenexa-node

All notable changes to this project will be documented in this file.
The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]
### Fixed
- Mempool eviction now requires a strictly higher gas price; equal-fee transactions can no longer churn a full pool via timestamp/hash tie-breakers.
- Deferred (too-new) P2P blocks are no longer marked as seen or rewarded, so they can be retried after local catch-up.
- Upgrade votes are keyed by version **and** activation height, and validators may no longer vote for two heights of the same version.
- The production scheduler now enforces the configured governance timelock (default ~48h) and invokes the manager when a scheduled version activates; only a release matching the scheduled version is applied.
- Upgrade downloads retry after transient failures instead of being disabled for the whole process by `sync.Once`.
- Release checksums accept upper/lowercase and optional `0x` prefixes, and a failed checksum-asset fetch now fails closed.
- `release_url = ""` now disables upgrade polling instead of silently using the public release endpoint.
- Missing execution results no longer produce fabricated `status=0x1` transaction receipts.
- Storage fuzz seeds use the real `TxReceipt` fields; integration tests now persist blocks/receipts when verifying RPC receipts.

### Changed
- Upgraded direct dependencies: `circl`, `go-libp2p`, `go-libp2p-pubsub`, `ginkgo/v2`, `gomega`, `prometheus/client_golang`, `wazero`, and `golang.org/x/crypto` (plus their transitive graph). `go-libp2p-pubsub` is pinned to v0.18.0, the newest release compatible with the Go 1.26.2 toolchain.
- Raised the Go toolchain requirement to `go 1.26.11` in the root module and `deploy/extractions/oenexa-identity`, and bumped `gorilla/websocket`, `pion/dtls/v3`, `pion/stun/v3`, and `pion/transport/v4` to clear `govulncheck` advisories. Local `govulncheck ./...` now reports no reachable vulnerabilities, and the Docker builder image is `golang:1.26.11-alpine3.21`.
- Migrated `.golangci.yml` to the golangci-lint v2 schema, which v2.1.6 requires in CI, and fixed the staticcheck findings it then surfaced in `cmd/loadtest`, `internal/config`, `internal/consensus`, `internal/rpc`, and `internal/vm`. `golangci-lint run ./...` now reports 0 issues.
- CI now pins `CGO_ENABLED=0` for build, vet, and security steps and `CGO_ENABLED=1` only for the race-detector step, which needs a C compiler; the self-hosted runner has `gcc`/`libc6-dev` installed. The tracked-secret gate ignores `.env` templates (`.env.example`, `.env.sample`, `.env.template`, `.env.dist`) while still rejecting real `.env` files and key material.

## [1.0.0] - 2026-11-15
### Added
- Enterprise repository template alignment and standardized directory layout.
- Formalized ADR, Security, Deployment, Operations, and Runbook specifications.
- Baseline API contract and CloudEvents schema definitions.