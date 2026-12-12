# Changelog: oenexa-node

All notable changes to this project will be documented in this file.
The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]
### Added
- Engineering remediation roadmap and Phase 1 note: [`docs/REMEDIATION_PLAN_AND_NOTES.md`](docs/REMEDIATION_PLAN_AND_NOTES.md), plus Phase 1 security regression suites (`remediation_phase1_test.go`) across `core`, `consensus`, `vm`, `contracts/multisig`, `oracle`, and `state`.
- `core.ComputeStrictMerkleRoot` (`0x00`/`0x01` domain-separated hashing with odd-child promotion) and `(Block).ValidateTransactions()` duplicate-transaction rejection.
- Isolated `/opt/oenexa/services/oenexa-node` VPS Compose deployment target in [`.github/workflows/ci.yml`](.github/workflows/ci.yml) and standalone `docker-compose.yml` strictly scoped to node/monitoring services.
- Automated Single Responsibility `< 385`-line Go file gate and standalone Compose/secret/cross-repo checks in [`.github/workflows/ci.yml`](.github/workflows/ci.yml) running on `ubuntu-latest` (with optional VPS SSH deploy gated on `vars.ENABLE_VPS_DEPLOY == 'true'`).
- Synchronized AI agent & developer governance rules across `.cursorrules`, `AGENTS.md`, `CLAUDE.md`, `GEMINI.md`, `.github/copilot-instructions.md`, and `.agents/rules/oenexa-governance-policy.md`.
- Multi-node integration harness (`test/cluster_test.go`) testing 4-validator P2P BFT consensus, genesis-to-tip observer sync, view-change round recovery, crash/DB-restart catch-up, and invalid block/transaction rejection.
- Burst load and sustained pipeline soak suite (`test/soak_load_test.go`) validating concurrent signed tx admission, EIP-1559 fee elasticity, exact supply conservation, DB integrity, and bounded goroutines.
- Parser and network fuzz targets across core, storage (`ONXBLK02`/legacy/receipt), P2P framed JSON streams, JSON-RPC/Rosetta HTTP dispatch, and WASM gas instrumentation.
- Deterministic wallet backup recovery (`GenerateRecoverableWallet` / `RecoverWalletFromBackup` with SHA-3-256 checksums + HKDF-SHA3-256) and `WalletFromSeed`.
- Optional RPC Bearer authentication, `/livez` and `/readyz` Kubernetes probes, indexed `O(1)` transaction/receipt lookups, `db {backup,restore,verify,reindex}` CLI subcommands, structured `log/slog` JSON logging, and detached `ML-DSA-65` `.sig` release verification (`trusted_release_pubkeys`).
- Documentation suite: [`docs/PROTOCOL.md`](docs/PROTOCOL.md), [`docs/OPERATOR_GUIDE.md`](docs/OPERATOR_GUIDE.md), [`docs/API.md`](docs/API.md), and [`docs/RELEASE_CHECKLIST.md`](docs/RELEASE_CHECKLIST.md).

### Fixed
- **Phase 1 Audit Remediations:**
  - *BFT Consensus (`internal/consensus`)*: Prevented casting non-nil precommits without a matching validated proposal lock (`engine_votes.go`), reused owned valid/locked proposals on view-change re-proposals (`engine_commit.go`), prevented `StepCommit` wedging on replay/commit errors, rolled back `e.state` on failed `OnBlockCommitted`, rehydrated `appliedEvidence` and reset transient round state on `InjectBlock` (`engine.go`), added thread-safe locking on `ValidatorSet` (`validator.go`), enforced monotonic block timestamps & `bits.Add64` fee accumulator checks (`engine_proposal.go`).
  - *WASM VM & Deploy Gas (`internal/vm`, `internal/state/transition_vm.go`)*: Fixed `else` (`0x05`) and nested `end` (`0x0b`) basic-block gas boundary placement in `instrumentFuncBody` (`metering_body.go`), auto-attached `ExecutionContext` in `VM.Call` (`vm.go`), and enforced non-refundable intrinsic bytecode gas on `TxDeploy` (`applyDeploy`).
  - *Core & Fee Economics (`internal/core`)*: Fixed EIP-1559 `NextBaseFee` stalling at `7` and `current < MinBaseFee` `uint64` underflow (`fee.go`), capped `FeeEstimate` additions, enforced `GenesisPremine` (`10M`) and `ChainID`/validator validation in `GenesisConfig.Validate()` (`genesis.go`), and blocked duplicate transactions in `NewBlock`/`ValidateBasic` (`block.go`).
  - *State & Sync Atomicity (`internal/state`, `internal/sync`)*: Isolated `ApplyBlock` inside a disposable snapshot (`block_processor.go`), rolled back `execSnap` on gas-refund `uint64` overflow (`transition.go`), eliminated `DB.Apply` `AB-BA` lock inversion and synced `shieldedVerifier` (`statedb_snapshot.go`), and added rollback guards + duplicate-tx checks to `Syncer.ApplyBlocks` (`sync_apply.go`).
  - *Multisig & Sovereign Oracle (`internal/contracts/multisig`, `internal/oracle`)*: Rejected duplicate owner keys in `InitMultisig`, tracked unique signer keys rather than index slots, switched `spentKey` to `SHA-256`, added `KeyLocked` reentrancy guard and fail-closed `ReadState` checks (`multisig.go`); scaled `FetchSovereignPrice` decimal quotes to micro-units (`1e6`), mapped `"ONXC"` to `"usd"`, rejected mixed-pair / non-positive-`maxAge` / sub-quorum `AggregateSignedReports` batches (`oracle/node.go`).
- Mempool eviction now requires a strictly higher gas price; equal-fee transactions can no longer churn a full pool via timestamp/hash tie-breakers. Dual min/max heaps enforce `O(log N)` eviction and `64 MiB` memory bounds.
- Chain ID replay protection (`ValidateForChain`) is now enforced end-to-end across RPC, P2P gossip, mempool admission, consensus proposals, and block sync.
- Deferred (too-new) or valid wrong-round P2P validator blocks no longer trigger false reputation bans, and non-validator observer nodes no longer cast/broadcast unauthorized BFT votes (`castVoteLocked`).
- Local loopback P2P nodes (`127.0.0.1`) bind strictly to loopback without multicast LAN mDNS cross-contamination, prioritize loopback multiaddrs, and close mDNS handles cleanly on shutdown.
- `Node.Start` / `Node.shutdown` now stop the HTTP RPC server and wait on tracked background goroutines (`sync.WaitGroup`) before closing VM and LevelDB handles.
- Upgrade downloads enforce HTTP client timeouts, `256 MiB` binary size limits, mandatory SHA-3-256 checksums (`ErrMissingChecksum`), validator-only proposal authorization (`SetValidatorChecker`), configured quorum count (`len(validators)`), governance timelocks, and retry recovery after transient failures.
- State persistence preserves WASM contract bytecode and `StorageRoot` across node restarts (`StateDB.MarkCommitted` synchronization) and executes WASM with deterministic bytecode fuel metering (`InstrumentGas`).
- Shielded pool verification fails closed unless an explicit verifier is configured; CLI fixed-point parser (`parseONXCToNano`) eliminates `float64` precision loss; Kubernetes manifests no longer embed plaintext `Secret` credentials or wildcard CORS.
- Missing execution results no longer produce fabricated `status=0x1` transaction receipts.
- Storage fuzz seeds use real `TxReceipt` fields; integration tests persist blocks and receipts when verifying RPC receipts.

### Changed
- Decomposed all 26 oversized Go source and test files (`cmd/node`, `cmd/oenexa-cli`, `internal/{consensus,mempool,mpt,node,p2p,rosetta,rpc,shielded,state,storage,sync,upgrade,vm}`, and `test/`) into cohesive single-responsibility files strictly under `385` lines.
- Replaced broken `oenexa/oenexa-explore` release/clone/image URLs with canonical `oenexa/oenexa-node` (`ghcr.io/oenexa/oenexa-node`), decoupled `docker-compose.yml` from `../oenexa-explorer` (`--profile explorer`), removed hardcoded `devpassword`/`testnet-password`/`admin` defaults and inline `GH_TOKEN` git remote credentials, fixed Prometheus alert YAML syntax, and refreshed repository operational/troubleshooting docs.
- Upgraded direct dependencies: `circl`, `go-libp2p`, `go-libp2p-pubsub`, `ginkgo/v2`, `gomega`, `prometheus/client_golang`, `wazero`, and `golang.org/x/crypto` (plus their transitive graph). `go-libp2p-pubsub` is pinned to `v0.18.0`.
- Raised the Go toolchain requirement to `go 1.27.4` in the root module and `deploy/extractions/oenexa-identity` (matching the builder image `golang:1.27.4-alpine3.23`), and updated transitive dependencies to clear `govulncheck` advisories.
- Migrated `.golangci.yml` to golangci-lint v2 and fixed staticcheck/gosec findings across `cmd/` and `internal/`.
- Hardened `.github/workflows/ci.yml` with `CGO_ENABLED=0` builds/vet/security scans, `CGO_ENABLED=1 -race` tests, fuzz smoke runs, `gosec`, `govulncheck`, and tracked-secret gates.

## [1.0.0] - 2026-11-15
### Added
- Baseline OENEXA Layer-1 node architecture, post-quantum cryptography, BFT consensus, Sparse Merkle Trie storage, WASM VM, JSON-RPC 2.0, Rosetta v1.4.14, and deployment manifests.
