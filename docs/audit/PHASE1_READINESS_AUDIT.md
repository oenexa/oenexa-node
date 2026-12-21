# OENEXA Node (`oenexa-node`) — Phase 1 Production Readiness Audit

**Repository:** `C:\workspace\oenexarepo\oenexa-node`  
**Module:** `github.com/oenexa/oenexa` (`go 1.26.2`)  
**Audited Commit:** `51dd98f` (`main`) + 11 uncommitted modified files (preserved untouched)  
**Audit Date:** 2026-11-30  

> **Audit Scope & Method:** Every tracked non-test source file, configuration, deployment manifest, script, and document in the repository was read in full. Binaries were built and the test/lint suite was executed directly (`GOWORK=off`). Zero source code changes were made.
>
> **Historical Baseline Note:** This Nov 30, 2026 baseline snapshot documents pre-remediation Phase 1 defects that were subsequently addressed across Phases 1–7.10. See [Engineering Remediation Plan & Notes](../REMEDIATION_PLAN_AND_NOTES.md) and [Upgrade Status](./UPGRADE_STATUS.md) for current verification state.

---

## 1. Executive Summary & Repository State

`oenexa-node` implements a Go Layer-1 blockchain prototype (`ONXC`) featuring post-quantum ML-DSA-65 signatures (`cloudflare/circl`), ML-KEM-768 note encryption, SHA-3-256 hashing, a 256-bit Sparse Merkle Trie (`internal/mpt`) over LevelDB (`goleveldb`), a custom BFT consensus engine (`internal/consensus`), a `wazero` WebAssembly VM (`internal/vm`), `libp2p` GossipSub networking (`internal/p2p`), JSON-RPC 2.0 + Rosetta v1.4.14 HTTP APIs (`internal/rpc`, `internal/rosetta`), and several disconnected prototype modules (`internal/oracle`, `internal/rollup`, `internal/contracts`, `internal/consensus/delegation.go`, `internal/core/double_entry_guard.go`, `internal/core/solvency_sum_tree.go`).

**Overall Verdict: NOT PRODUCTION READY.** While unit tests in the main module pass when invoked with `GOWORK=off`, the current codebase has **critical consensus, cryptography/privacy, persistence, VM determinism, networking, and security defects** that prevent safe multi-node consensus, enable unauthenticated theft of shielded funds, risk state divergence/corruption across restarts, and expose nodes to trivial DoS.

### 1.1 Workspace, Uncommitted Changes & Secrets Audit

- **Parent `go.work` Build Breakage:** `C:\workspace\oenexarepo\go.work` does not include `./oenexa-node`. Running `go vet`, `go build`, or `go test` from inside `oenexa-node` without `GOWORK=off` fails immediately.
- **Broken Submodule (`deploy/extractions/oenexa-identity`):** `deploy/extractions/oenexa-identity/go.mod` only declares `module github.com/oenexa/oenexa-identity` (`go 1.22.4`) with no `require`/`replace` for `github.com/oenexa/oenexa`; `go test ./...` inside that directory fails to compile `vc.go:9`.
- **Preserved Uncommitted Changes (11 files on `main`):** `DEPLOYMENT.md`, `configs/mainnet.toml`, `configs/testnet.toml`, `docker-compose.prod.yml`, `docs/TROUBLESHOOTING_AND_OPERATIONS_MANUAL.md`, `internal/config/config.go`, `internal/upgrade/release.go`, `oenexa-run.ps1`, `oenexa-run.sh`, `scaleway-cloud-init.yaml`, `scaleway-deploy.sh` (primarily changing repo URLs from `oenexa/oenexa-node` to `oenexa/oenexa-explore` and image tags). Note: `internal/upgrade/release.go` and `internal/config/config.go` pointing `ReleaseURL` to `oenexa/oenexa-explore` will break release checks if binaries are published under `oenexa/oenexa-node`.
- **Secrets & Keystore Findings (values redacted):**
  1. **Untracked local secret/keystore artifacts on disk (gitignored):**
     - `.env` (contains `ONXC_PASSWORD` [20 chars] and `GRAFANA_PASSWORD` [5 chars])
     - `keystore.json`, `data/local-devnet/keystore.json`, `deploy/k8s/testnet-keys/{node0..3,oenexa-node-0..3}/keystore.json` (verified encrypted JSON: `version=1`, `kdf=argon2id`, `cipher=aes256gcm`)
  2. **Committed plaintext dev/testnet/default passwords in tracked files:**
     - `deploy/k8s/testnet.yaml:59` (`ONXC_PASSWORD` in Kubernetes `Secret`)
     - `deploy/k8s/oenexa-node.yaml:25` (`ONXC_PASSWORD` in Kubernetes `Secret`)
     - `docker-compose.testnet.yml:10,28,46,64` (`ONXC_PASSWORD`)
     - `scripts/generate_testnet_keys.go:27` (hardcoded keystore password)
     - `Makefile:107,112`, `oenexa-run.sh:241`, `oenexa-run.ps1:175`, `scripts/run-local.sh:34`, `scripts/run-local.ps1:41`, `run-local.ps1:12`, `.env.example:10,14`
  3. **Token interpolation into git remote config:** `scaleway-deploy.sh:256-265` and `scaleway-cloud-init.yaml:383-395` clone using `https://${GH_TOKEN}@github.com/...`, which persists the token in plaintext inside `.git/config` on target hosts.
  4. **Git history scan:** No `.env`, `*.pem`, `*.key`, or `keystore.json` files were found in commit history, and no cloud API tokens (`ghp_`, `github_pat_`, `AKIA`, `sk-`, PEM private key headers) were found in tracked files or commit history.

---

## 2. Architecture, Components, Dependencies & How to Run

### 2.1 System Architecture

```mermaid
flowchart TB
    CLI["cmd/node & cmd/oenexa-cli"] --> Node["internal/node (Lifecycle Wiring)"]
    Node --> Config["internal/config (TOML)"]
    Node --> Keystore["internal/keystore (Argon2id + AES-256-GCM)"]
    Node --> Consensus["internal/consensus (BFT Engine & Signer)"]
    Node --> Mempool["internal/mempool (Priority Heap)"]
    Node --> State["internal/state (StateDB & Transitions)"]
    Node --> VM["internal/vm (wazero WASM)"]
    Node --> P2P["internal/p2p (libp2p GossipSub + Reputation)"]
    Node --> Sync["internal/sync (IBD / Catch-up)"]
    Node --> RPC["internal/rpc + internal/rosetta (HTTP)"]
    Node --> Metrics["internal/metrics (Prometheus)"]
    Node --> Upgrade["internal/upgrade (GitHub Releases + Scheduler)"]
    State --> MPT["internal/mpt (256-bit SMT)"]
    State --> Shielded["internal/shielded (Notes, Nullifiers, Tree)"]
    Node --> Storage["internal/storage (LevelDB BlockStore & StateStore)"]
    MPT --> Storage

    subgraph Disconnected / Prototype Modules
        Delegation["consensus/delegation.go"]
        Guard["core/double_entry_guard.go"]
        Solvency["core/solvency_sum_tree.go"]
        Turnstile["shielded/turnstile.go"]
        Oracle["internal/oracle"]
        Rollup["internal/rollup"]
        Contracts["internal/contracts/{global,mainnet,multisig}"]
    end
```

### 2.2 Component Inventory

| Component | Package / Path | Responsibility | Wired in `internal/node`? |
|:---|:---|:---|:---|
| Node CLI & Daemon | `cmd/node/main.go`, `internal/node/node.go` | CLI (`start`, `wallet`, `tx`, `query`, `version`) and subsystem orchestration | Yes |
| Light Client CLI | `cmd/oenexa-cli/main.go` | `keygen`, `balance`, `transfer`, `info` | Standalone CLI |
| Ops & Test Binaries | `cmd/healthcheck`, `cmd/loadtest`, `cmd/multisig` | Docker healthprobe, RPC load generator, TinyGo WASM multisig entry | Standalone |
| Core Types & Tokenomics | `internal/core/*` | `Block`, `Transaction`, EIP-1559 `NextBaseFee`, `GenesisConfig`, `BlockReward`, `MerkleTree` | Partial (`double_entry_guard.go`, `solvency_sum_tree.go` unused) |
| Cryptography & Keystore | `internal/crypto/*`, `internal/keystore/*` | ML-DSA-65 (`circl`), SHA-3-256 (`x/crypto/sha3`), Argon2id + AES-256-GCM keystore | Yes |
| BFT Consensus | `internal/consensus/*` | Round-robin proposer, Prevote/Precommit, `LocalSigner`/`KMSSigner`, `ValidatorSet`, `DelegationManager` | Partial (`DelegationManager` & `KMSSigner` unused) |
| World State & Execution | `internal/state/*`, `internal/mpt/*` | `StateDB`, `ApplyTransaction`, `ApplyBlock`, `ApplyBlockParallel`, 256-bit SMT | Partial (`ApplyBlockParallel` unused; `ApplyBlock` only in `syncer`) |
| Privacy / Shielded | `internal/shielded/*` | `Note` (ML-KEM-768 + AES-GCM), `NullifierSet`, `NoteCommitmentTree`, `ViewingKey`, `Turnstile` | Partial (`Turnstile` & ZK verification missing) |
| WASM VM | `internal/vm/*` | `wazero` runtime, 8 `env.onxc_*` host functions | Yes |
| Storage | `internal/storage/*` | LevelDB wrapper (`DB`), `gob` `BlockStore`, flat+SMT `StateStore` | Yes (with critical sync/consistency bugs) |
| Mempool | `internal/mempool/*` | Max-heap by `GasPrice` + `Timestamp`, per-sender array | Yes |
| Networking & Sync | `internal/p2p/*`, `internal/sync/*` | `libp2p` host, mDNS, GossipSub topics, `ReputationManager`, `Syncer` | Yes (broken IBD trigger & safety) |
| APIs & Telemetry | `internal/rpc/*`, `internal/rosetta/*`, `internal/metrics/*` | JSON-RPC 2.0 (`onxc_*`, `eth_*`), `/healthz`, `/api/status`, Rosetta v1.4.14, `/metrics` | Yes |
| Upgrades | `internal/upgrade/*` | GitHub release polling, binary download/replace, `Scheduler` | Partial (`Scheduler` has `totalVoters=1`, no P2P/RPC wiring) |
| L2 / Oracle / Governance | `internal/oracle`, `internal/rollup`, `internal/contracts/*` | CoinGecko price fetcher, mock L2 STARK rollup, phase stubs, mock multisig | No (unused prototypes) |

### 2.3 Direct Dependencies (`go.mod`)

| Dependency | Version | Purpose |
|:---|:---|:---|
| `github.com/cloudflare/circl` | `v1.6.3` | FIPS 204 ML-DSA-65 signing & FIPS 203 ML-KEM-768 KEM |
| `golang.org/x/crypto` | `v0.54.0` | SHA-3-256 (`sha3`) and Argon2id (`argon2`) |
| `github.com/libp2p/go-libp2p` | `v0.50.0` | P2P transport, Noise/TLS, Ed25519 peer ID, mDNS, connmgr |
| `github.com/libp2p/go-libp2p-pubsub` | `v0.17.0` | GossipSub topic pub/sub |
| `github.com/syndtr/goleveldb` | `v1.0.0` | Embedded key-value storage (unmaintained upstream; note sync=false default) |
| `github.com/tetratelabs/wazero` | `v1.11.0` | Pure-Go WebAssembly runtime |
| `github.com/BurntSushi/toml` | `v1.6.0` | TOML config parsing |
| `github.com/spf13/cobra` | `v1.10.2` | CLI command tree in `cmd/node` |
| `github.com/prometheus/client_golang` | `v1.24.1` | Prometheus metrics & `/metrics` HTTP handler |
| `github.com/onsi/ginkgo/v2` & `gomega` | `v2.32.1` / `v1.43.0` | BDD test suite (`test/bdd`) |

### 2.4 How to Build, Test & Run (Observed Results)

Because `C:\workspace\oenexarepo\go.work` exists in the parent directory, `GOWORK=off` is required locally until isolated:

```powershell
$env:GOWORK='off'
go vet ./...
go build -o bin/oenexa-node.exe ./cmd/node
go build -o bin/oenexa-cli.exe ./cmd/oenexa-cli
go build -o bin/healthcheck.exe ./cmd/healthcheck
go test -count=1 -timeout=180s ./...
golangci-lint run ./...
```

**Observed Baseline Results:**
- **Without `GOWORK=off`:** `go vet ./...`, `go build`, and `go test ./...` all **FAIL** (exit code 1) due to `C:\workspace\oenexarepo\go.work`.
- **With `GOWORK=off`:**
  - `go vet ./...` — **PASS** (exit 0).
  - `go build` (`cmd/node`, `cmd/oenexa-cli`, `cmd/healthcheck`, `cmd/loadtest`, `cmd/multisig`, `scripts/generate_testnet_keys.go`, `scripts/verify_storage`) — **PASS** (exit 0).
  - `go test -count=1 -timeout=180s ./...` — **PASS** across all main module packages (`cmd/*`, `internal/*`, `test`, `test/bdd`). Note: `internal/upgrade` prints `testing: warning: no tests to run` / `[no tests to run]` at the end of its run because `upgrade_coverage_test.go:482` spawns the test binary via `reExec(exe, []string{exe, "-test.run=^$"})` on Windows!
  - `go test -race` — **CANNOT RUN** on this host (`gcc` is not installed; `go: -race requires cgo`).
  - `golangci-lint run ./...` (`v1.64.8`) — **PASS** (exit 0).
  - `gosec -fmt=text ./...` — scanned 74 files (14,909 lines, 25 `#nosec` suppressions), 0 issues in main module, **FAIL** (exit 1) due to compile error in `deploy/extractions/oenexa-identity/vc.go:9`.
  - `cd deploy/extractions/oenexa-identity && go test -v ./...` — **FAIL** (`no required module provides package github.com/oenexa/oenexa/internal/crypto`).

**Running Locally (from clean state):**
```powershell
# Note: in this workspace set $env:GOWORK='off' before running scripts that call `go build`
.\scripts\run-local.ps1 -Reset -Password "<strong-local-dev-password>"
```
Or directly:
```powershell
$env:ONXC_PASSWORD="<strong-local-dev-password>"
.\bin\oenexa-node.exe start --config configs/local-dev.toml --miner
```

---

## 3. Coin and Chain Parameters

| Parameter | Value | Source (`file:line`) | Notes / Discrepancies |
|:---|:---|:---|:---|
| Coin Name | `"Open Network for the Next Generation Coin"` | `internal/core/types.go:41` | — |
| Ticker | `"ONXC"` | `internal/core/types.go:42` | — |
| Decimals | `9` (`1 ONXC = 1_000_000_000` nano-ONXC) | `internal/core/types.go:20-21,43` | `double_entry_guard.go:14` comment erroneously says `18 decimals` |
| Hard Supply Cap (`MaxSupply`) | `100_000_000 * OneONXC` (`10^17` nano-ONXC) | `internal/core/types.go:22` | — |
| Genesis Premine | `10_000_000 * OneONXC` (10M ONXC) | `internal/core/tokenomics.go:54` | Split equally across genesis validators (`genesis.go:25-39`); sub-allocations `TreasuryAllocation` (5M), `LiquidityReserve` (3M), `StakingBootstrap` (2M) (`tokenomics.go:57-59`) are metadata constants only |
| Initial Block Reward | `45 * OneONXC` (45 ONXC) | `internal/core/tokenomics.go:52` | Genesis height 0 reward = `0` (`tokenomics.go:79-81`) |
| Halving Interval | `1_000_000` blocks | `internal/core/tokenomics.go:53` | Bitshift `InitialBlockReward >> era`, zero after `era >= 32` (`tokenomics.go:83-86`); exact 32-era emission = `89,999,999.969` ONXC |
| Protocol Version | `1` | `internal/core/types.go:44` | `Transaction.Version` also hardcoded to `1` (`transaction.go:173,207`) |
| Chain ID | `1` | `internal/core/types.go:45` | Not included in `Transaction` struct or signing payload (`transaction.go:82-132`); `config.ChainConfig.NetworkID` is ignored at consensus/genesis |
| Genesis Timestamp | `2025-01-01T00:00:00Z` (UnixNano) | `internal/core/genesis.go:47` | Conflicts with `contracts/mainnet/mainnet.go:33` (`2026-10-01`) |
| Target Block Time | `2s` (`BlockIntervalSec = 2`, `BlockInterval = 2s`) | `internal/core/types.go:49`, `internal/consensus/engine.go:76` | — |
| BFT Round Timeout / Max Drift | `RoundTimeout = 4s`, `MaxFutureBlockDrift = 15s` | `internal/consensus/engine.go:77-78` | — |
| Max Tx Per Block | `10_000` | `internal/consensus/engine.go:79` | Enforced in `buildBlock` (`engine.go:618`), not in `ProcessProposal` |
| Block Gas Limit | `500_000_000` | `internal/core/types.go:35` | — |
| Tx Intrinsic Gas Costs | Transfer `21`, Deploy `5_000 + 68*len`, Call `500 + 16*len`, Shield `50`, Unshield `100`, ShieldedTx `150` | `internal/core/types.go:29-34`, `internal/state/transition.go:426-443` | `TxStake`/`TxUnstake` (`types.go:10-11`) unsupported in `transition.go` |
| Base Fee & EIP-1559 Dynamics | `InitialBaseFee = 10`, `MinBaseFee = 1`, `MinGasPrice = 1`, `MaxBaseFeeChangeDenom = 8` (±12.5%), `TargetGasRatioDenom = 2` (50%) | `internal/core/fee.go:94-106`, `internal/core/types.go:36` | — |
| BFT Quorum & Slashing | `> 2/3` total power (`3*power > 2*totalPower`), Equivocation: `-1` voting power & `-10%` account balance | `internal/consensus/validator.go:68-70`, `internal/consensus/engine.go:436-444` | Uncoordinated local-only mutation! |
| Delegation / Unbonding | `DefaultUnbondingDelayBlocks = 100`, `DefaultCommissionBps = 500` (5%), `MinDelegationAmount = 1_000_000` (0.001 ONXC) | `internal/consensus/delegation.go:118-120` | Conflicts with `rpc/api.go:673` (`43200` blocks) and `contracts/global/global.go:29` (`14 days`) |
| Cryptography & Key Formats | ML-DSA-65 (`pub=1952`, `priv=4032`, `sig=3309`), SHA-3-256 (`addr=32`, `hash=32`), Argon2id (`64 MiB`, `t=3`, `p=4`, `salt=16B`), AES-256-GCM (`iv=12B`) | `internal/crypto/wallet.go:42-45`, `internal/crypto/hash.go:11`, `internal/keystore/keystore.go:78-90` | `HexToAddress` also accepts 20-byte addresses zero-padded on left (`hash.go:75-79`) |
| Mempool Limits | `DefaultMaxSize = 100_000`, `MaxTxDataSize = 1 MiB`, `MaxSenderQueueLen = 10_000` | `internal/mempool/mempool.go:74-76` | No total memory byte limit |
| P2P Limits & Reputation | Topics `/oenexa/{tx,block,vote,syncreq,syncres}/1.0.0`, ConnMgr `50..200`, Msg caps: tx `2 MiB`, block `16 MiB`, vote `64 KiB`, syncreq `16 KiB`, syncres `16 MiB`; Base `100`, Ban `<= 0` for `24h` | `internal/p2p/node.go:25-29,117,402-587`, `internal/p2p/reputation.go:13-25,66` | — |
| Sync Parameters | `SyncInterval = 5s`, `BatchSize = 64`, `maxBatchesPerTick = 8`, `maxSyncRespBlocks = 128` | `internal/sync/syncer.go:36-38,127`, `internal/node/node.go:285` | — |
| WASM VM Limits | `MaxMemoryPages = 256` (16 MiB), `DefaultCallTimeout = 5s`, `maxLogBytes = 4096`, Host gas `10..1000` | `internal/vm/vm.go:17,19`, `internal/vm/host.go:11,22-29` | Wall-clock timeout instead of instruction gas metering |
| RPC & Rosetta Limits | `maxRequestBody = 4 MiB`, `maxBatchSize = 100`, `rateRPS = 10_000`, `rateBurst = 20_000`; Rosetta `v1.4.14`, `blockchain="oenexa"`, `network="mainnet"` | `internal/rpc/server.go:21-22,54-55`, `internal/rosetta/handler.go:91,115-116` | — |
| Default Network Ports & Bindings | P2P `0.0.0.0:8765` (testnet `18765`), RPC `127.0.0.1:8545` (`configs/mainnet.toml`: `0.0.0.0:8545`, testnet `18545`), Metrics `0.0.0.0:9090` (testnet `19090`) | `internal/config/config.go:151-171`, `configs/mainnet.toml:16-38`, `configs/testnet.toml:17-38` | — |

---

## 4. Feature Status Matrix

| Feature | Status | Evidence (`file:line`) |
|:---|:---|:---|
| ML-DSA-65 Keygen, Sign, Verify & SHA-3-256 | **Working** (minor edge issues) | Uses `cloudflare/circl/sign/mldsa/mldsa65` (`crypto/wallet.go:56-98`, `crypto/signing.go:12-32`). `walletFromKeys` ignores marshal errors (`wallet.go:65-66`). |
| Encrypted Keystore (Argon2id + AES-256-GCM) | **Partial** | Works on disk (`keystore/keystore.go`), but lacks `f.Sync()` before rename, lacks AAD over `address`/`public_key`, does not verify `privKey` matches `public_key` on `Decrypt`, and has no mnemonic/seed backup/recovery. |
| Transaction Signing & Replay Protection | **Partial** | Monotonic per-account `Nonce` enforced in `state/transition.go:80-86`, **but** `ChainID` is absent from `Transaction` and `signingPayload()` (`core/transaction.go:82-132`), enabling cross-network replay. |
| EIP-1559 Base Fee & Burn | **Working** | `core/fee.go:118-168`, `state/transition.go:58-60,145-152`, `consensus/engine.go:343-346,662` calculate and burn base fee properly. |
| Tokenomics & Supply Reporting | **Partial** | `BlockReward`/`TotalEmissionAt` work (`core/tokenomics.go`), **but** `CirculatingSupply` omits burned fees (`tokenomics.go:123-125`), and `StateDB.TotalSupply()` only sums dirty accounts (`statedb.go:381-400`). |
| Genesis Initialization | **Broken** | `GenesisConfig.Build()` computes `genesisStateRoot()` (`SHA3(sorted k\|\|bal)`, `core/genesis.go:87`), which mismatches `StateDB.CommitRoot()` (SMT root). Also `node.go:132` treats `storedTip == 0` as fresh DB, wiping state on restart if height is still 0. |
| BFT Consensus (Single- & Multi-Node) | **Broken** | `ProcessProposal` skips validator sig check when remote `proposer.PublicKey` is empty (`node.go:195-204`, `engine.go:285`), ignores `blk.Hash` & `GasLimit` & `Version`, persists speculative `snap.CommitRoot()` to LevelDB (`engine.go:364`), mixes votes across rounds (`engine.go:418-431`), lacks Tendermint polka locking, mutates `e.state`/`validatorSet` locally on equivocation (`engine.go:434-448`), and `LocalSigner` high-water mark is in-memory only (`signer.go:35-49`). |
| Staking & Delegation (`TxStake`/`TxUnstake`) | **Stubbed / Disconnected** | `TxStake`/`TxUnstake` defined in `core/types.go:10-11` but rejected as `"unknown tx type"` in `state/transition.go:101-123`. `DelegationManager` (`consensus/delegation.go`) is purely in-memory, double-mints rewards if used, and is unwired in `node.go`. |
| Dual-Pool Shielded Privacy (`TxShield`/`TxUnshield`/`TxShieldedTransfer`) | **Broken (Critical)** | `applyUnshield` and `applyShieldedTransfer` (`state/transition.go:370-419`) perform **zero ZK proof or commitment membership verification**, letting any user drain `shieldedPool` with random 32-byte nullifiers. `cmd/node/main.go:274` puts plaintext `note.Serialize()` on-chain, and `StateDB` never persists `shieldedPool`/`nullifiers`/`commitmentTree` to LevelDB. |
| Persistent Storage & Crash Recovery | **Broken** | `StateDB.CommitRoot()` clears `s.dirty` (`statedb.go:255-258`) before `node.blockLoop` calls `StateStore.SaveState()` (`node.go:418`), leaving `"a:"` stale after block 1; `CommitRoot()` (`"acct:"`) and `SaveState()` (`"a:"`) use different prefixes; block + tip + state writes are non-atomic (`node.go:414-418`, `statestore.go:154-165`); no migrations, reindex, or backup/restore exist. |
| Parallel Block Execution | **Broken / Unused** | `state/parallel_processor.go:126-145` has non-deterministic gas-limit failure under concurrent goroutines; never called by `consensus.Engine`. |
| WASM Smart Contracts (`OenexaVM`) | **Partial / Broken for Consensus** | Compiles/runs WASM via `wazero`, **but** has no instruction-level gas metering (relies on 5s wall-clock timeout -> non-deterministic across machines, `vm.go:19`), does not reload deployed WASM modules from disk/state on restart (`vm.go:26`), truncates `onxc_caller()` to 8 bytes (`host.go:172-176`), and leaves `Account.StorageRoot` always zero. |
| P2P Discovery, Gossip & DoS Defense | **Broken / Partial** | Only mDNS (LAN) + static bootstrap peers (default `config.go:154-155` aren't valid multiaddrs). `handleBlockSub` marks `seenBlocks` before validation (`p2p/node.go:496`), enabling block censorship; `handleSyncReqSub` amplifies `SyncRes` across global pubsub; `ReputationManager` bans aren't enforced at libp2p connection gating. |
| Chain Sync / IBD | **Broken** | `Syncer.ObservePeerHeight` is never called (`sync/syncer.go:76`), so IBD never triggers. `node.go:311` passes only local `wallet.PublicKey` to `Syncer`, rejecting multi-validator blocks. `OnBlockReceived` calls `syncer.ApplyBlocks` immediately, bypassing BFT precommit quorum (`node.go:268-270`). |
| Mempool | **Partial** | Priority heap works for single-nonce tests, **but** no total byte cap (100 GB RAM OOM risk), evicts honest txs before checking sender queue cap (`mempool.go:127-147`), no `(From, Nonce)` ordering or RBF, no balance/nonce/baseFee checks, `O(N^2)` lock contention under flood. |
| JSON-RPC 2.0 & Rosetta v1.4.14 | **Partial** | Basic queries & `sendRawTransaction` work, **but** no auth, permissive default CORS (`*`) & `10_000` RPS rate limit, `0.0.0.0` binding in `configs/mainnet.toml:27`, fabricated receipts (`GasUsed=GasLimit`, `Status="0x1"`, `api.go:556-558`), false telemetry in `quantum_telemetry.go:24-27`, Rosetta hardcodes `minGasPrice` and ignores historical `BlockIdentifier`, `blockByHash`/`getTransactionReceipt` do `O(N)` RAM scans. |
| CLI (`cmd/node` & `cmd/oenexa-cli`) | **Partial** | `cmd/node` wallet/query/tx work for basic transfers, **but** `oenexa-cli transfer` takes raw private key on CLI args (`oenexa-cli/main.go:45`), `float64` precision loss on amounts (`174-179`), no keystore support in `oenexa-cli`, no backup/mnemonic recovery. |
| Auto-Upgrade & Governance | **Partial / Unsafe** | Release check/download works, **but** skips SHA-3 verification when `.sha3sum` is absent (`downloader.go:79`, `manager.go:136`), lacks cryptographic release signatures, `reExec` conflicts with open DB locks on Windows (`applier.go:53`), `Scheduler` has `totalVoters=1` & unauthenticated `Veto`/`AddProposal` (`scheduler.go:112,128`). |
| Ledger Guard & Proof of Solvency | **Broken / Unused** | `core/double_entry_guard.go` unused; `core/solvency_sum_tree.go` doubles sum on odd nodes (`L107`), omits proof length/root-sum checks in `VerifySolvencyProof` (`L187-205`), and lacks length delimiters in hashes (`L50-66`). |
| Oracle, L2 Rollup, Multisig Contracts | **Stubbed** | `oracle.SubmitTransaction` returns `nil` (`oracle/node.go:166-172`), `FetchESGScore` errors (`L162`), `AggregateReports` skips sig verification (`L129-157`). `rollup` uses `mockSTARKProof` (`sequencer.go:150`, `l1_bridge.go:67`). `contracts/multisig` uses mock hooks & lacks replay nonces (`multisig.go:100,142-160`). |
| Build, CI, Packaging & Docs | **Broken / Out of Sync** | `go.work` conflict; `oenexa-identity` broken `go.mod`; CI runs only `go vet` + `go test` (no race, lint, fuzz, gosec, govulncheck, secret scan); `Dockerfile` unpinned base tags; `deploy/base/deployment.yaml`, `ARCHITECTURE.md`, `API.md`, `OPERATIONS.md`, `RUNBOOK.md`, `openapi.json`, `rules.yaml` contain broken templates and non-existent endpoints/metrics. |

---

## 5. Bugs & Security Risks (Ranked)

### Critical

1. **Unauthenticated Shielded Pool Drain (`internal/state/transition.go:370-419`, `cmd/node/main.go:318-331`)**  
   `applyUnshield` and `applyShieldedTransfer` never verify a zero-knowledge proof, note commitment inclusion in `NoteCommitmentTree`, or spending key ownership—only `len(tx.Data) >= 32` and nullifier uniqueness. Any attacker can submit `TxUnshield` with random 32 bytes and withdraw the entire `shieldedPool` balance.
2. **BFT Validator Signature Bypass & Consensus Split (`internal/node/node.go:195-205,262-272`, `internal/consensus/engine.go:285-289,364,418-448,514-543`, `internal/sync/syncer.go:169`)**  
   - `node.go` initializes remote validators with `PublicKey: nil`, causing `ProcessProposal` (`if len(proposer.PublicKey) > 0`) to skip block signature verification for every remote validator.
   - `OnBlockReceived` invokes `syncer.ApplyBlocks(blk)` immediately after `ProcessProposal`, committing blocks to `n.st` and `BlockStore` without waiting for BFT precommit quorum, while `Syncer` uses local `wallet.PublicKey` (`node.go:311`) and rejects all remote validators' blocks.
   - `ProcessProposal` calls `snap.CommitRoot()` on speculative proposals (`engine.go:364`), flushing uncommitted state into LevelDB before quorum (`statedb.go:255-264`).
   - `ProcessVote` indexes `prevotes`/`precommits` by `[hash][voterHex]` without enforcing `v.Round == e.round`, mixing votes across rounds; `slashValidatorLocked` mutates `e.state` and `e.validatorSet` locally in gossip arrival order, causing instant state-root divergence.
   - `LocalSigner` high-water marks (`signer.go:41-48`) are in-memory only; node restarts erase anti-slashing state.
3. **Storage State Corruption / Stale Accounts & Non-Atomic Persistence (`internal/state/statedb.go:255-264`, `internal/storage/statestore.go:114-213`, `internal/node/node.go:132-169,412-419`)**  
   - `CommitRoot()` clears `s.dirty` when `backend != nil`, so subsequent `StateStore.SaveState(n.st)` sees 0 dirty accounts and never updates flat `"a:"` records. On restart, `LoadState()` hydrates stale `"a:"` data back into `dirty`, shadowing newer trie state.
   - `shieldedPool`, `nullifiers`, and `commitmentTree` are never persisted in `SaveState`/`LoadState`.
   - `genesisCfg.Build()` uses `genesisStateRoot()` instead of the SMT root, and `node.go:132` wipes/re-initializes genesis if `storedTip == 0` on restart.
   - `PutBlock`, `UpdateTip`, and `SaveState` execute across two separate LevelDB instances without `Sync: true` or atomic coordination, risking partial writes on crash; `Engine.commit` drops blocks silently if `commitCh` (buffer 64) fills.
4. **Non-Deterministic WASM Execution & Missing Contract Persistence (`internal/vm/vm.go:19,26,110-152`, `internal/vm/host.go`, `internal/state/transition.go:239-254`)**  
   - `OenexaVM` charges gas only on host calls, not WASM instructions. Compute loops hit the 5-second wall-clock timeout, causing fast vs. slow validators to diverge on `StateRoot`.
   - Compiled modules live only in `VM.modules` RAM; after node restart, `TxCall` to any previously deployed contract fails (`"contract isn't deployed"`).
   - `applyDeploy` ignores `_init` errors (`transition.go:252`).
5. **Block Hash Verification Missing in Consensus & P2P Block-Censorship Attack (`internal/p2p/node.go:482-496`, `internal/consensus/engine.go:267-380`)**  
   - `Block.ComputeHash()` does not cover `Block.Signature`. `handleBlockSub` calls `markSeenBlock(block.Hash)` **before** `OnBlockReceived` validates the signature/proposal, allowing any peer to broadcast a garbage-signed block header with the real block's `Hash` and cause honest nodes to drop the valid block forever.
   - `Engine.ProcessProposal` never checks `blk.Hash == blk.ComputeHash()`, `blk.Header.Version`, or `blk.Header.GasLimit == core.BlockGasLimit`.
6. **Cross-Chain / Cross-Network Transaction Replay (`internal/core/transaction.go:82-132`)**  
   `ChainID` is omitted from `Transaction` and `signingPayload()`. Any transaction signed for local devnet (`1337`) or testnet (`2`) is cryptographically valid on mainnet (`1`).

### High

7. **Broken Merkle Solvency Sum Tree Math & Proof Bypass (`internal/core/solvency_sum_tree.go:50-66,105-110,187-207`)**  
   Odd layers double the solitary leaf sum (`Root.Sum > actual liabilities`), hashes lack field delimiters (`HashLiabilityLeaf`, `HashSumNodes`), and `VerifySolvencyProof` omits `len(IsLeft) == len(Siblings)` (panic!) and never verifies `currSum.Cmp(root.Sum) == 0`.
8. **Mempool OOM Bomb, Free Eviction Attack & Nonce Ordering Defect (`internal/mempool/mempool.go:103-169`)**  
   - Up to 100,000 × 1 MiB txs = ~100 GB RAM with no byte cap.
   - `Add()` runs `O(N)` eviction of honest transactions *before* checking `len(bySender) >= MaxSenderQueueLen` (`L127-147`).
   - `Add(nil)` panics (`L105`); `Pending()` ignores `(From, Nonce)` ordering and lacks RBF, balance, or base-fee checks.
9. **P2P Sync Amplification DoS, Dead IBD & Eclipse Weaknesses (`internal/p2p/node.go:186,270-277,545-603`, `internal/p2p/reputation.go:93-102`, `internal/sync/syncer.go:76,115-151,155-271`)**  
   - `SyncReq` causes every node to broadcast up to 128 blocks (`16 MiB`) over global GossipSub (`SyncResTopic`) with no per-peer stream or rate limit.
   - `ObservePeerHeight` is never called (IBD dead); default seed addresses (`config.go:154-155`) are invalid libp2p multiaddrs; only mDNS works without manual multiaddrs; `ReputationManager` bans do not enforce libp2p connection gating and leak memory unboundedly; `Syncer` skips `StateRoot` check if `ZeroHash`, omits `BaseFee`/`Timestamp` validation, and doesn't purge mempool.
10. **Unauthenticated Public RPC, Permissive Rate Limits & Fabricated Telemetry/Receipts (`internal/rpc/server.go:54-55,117-118`, `internal/rpc/api.go:144,161,297,556-558`, `internal/rpc/quantum_telemetry.go:24-27`, `configs/mainnet.toml:27-28`)**  
    - `configs/mainnet.toml` binds RPC to `0.0.0.0:8545` with `cors_origins = ["*"]`, no authentication, and `10_000` RPS per IP (ineffective against ML-DSA-65 verification CPU DoS on `sendRawTransaction`).
    - `getTransactionReceipt` fabricates `GasUsed: tx.GasLimit` and `Status: "0x1"`; `blockByHash`/`getTransactionReceipt` perform `O(N)` scans over in-memory `Engine.chain` (unbounded memory growth).
    - `quantum_telemetry.go` falsely reports NIST Level 5 / Dilithium-5 / Falcon-512 / SPHINCS+.
11. **Insecure Auto-Upgrade Verification (`internal/upgrade/release.go:95-106`, `downloader.go:51,79`, `manager.go:136`, `scheduler.go:112-160`)**  
    Missing `.sha3sum` causes checksum verification to be silently skipped (`Checksum == ""`); there is no maintainer signature verification over releases; `Download` has no HTTP timeout or size cap; `Scheduler.Veto` is unauthenticated and `AddProposal` does not restrict proposers to `ValidatorSet`.
12. **Mocked L2 Rollup & Multisig Contracts (`internal/rollup/sequencer.go:150`, `l1_bridge.go:67`, `internal/contracts/multisig/multisig.go:100,142-160`)**  
    `verifySTARK` only checks 3 SHA-3 hashes (forgable state roots); `multisig` uses mock host hooks and omits nonce/contract/chainID from signed messages (infinite signature replay).
13. **Plaintext Secrets in CLI/Scripts/K8s (`cmd/oenexa-cli/main.go:45`, `deploy/k8s/*.yaml`, `docker-compose.testnet.yml`, `scaleway-*`)**  
    `oenexa-cli transfer` takes raw hex private key as a CLI argument; K8s/Docker testnet manifests commit hardcoded passwords; Scaleway scripts put `GH_TOKEN` in clone URLs.

### Medium

14. **Keystore Integrity & Recovery Gaps (`internal/keystore/keystore.go:71-258`)** — Missing `f.Sync()`, no AEAD AAD binding `address`/`public_key`, no check that decrypted `privKey` derives `public_key`, no mnemonic/seed backup/recovery.
15. **VM Host Gaps (`internal/vm/context.go:40`, `internal/vm/host.go:157,162-177`)** — Integer overflow risk in `ec.GasUsed + amount > ec.GasLimit`, `onxc_caller()` returns only 8 bytes of 32-byte address, `onxc_log` writes directly to `stdout`.
16. **Parallel Block Processor Determinism (`internal/state/parallel_processor.go:126-145`)** — Goroutine gas-reservation race causes non-deterministic `block gas limit exceeded` errors; `ExecutionContext` mutations lack barrier guarantees for contract interactions if enabled.
17. **Core Serialization & Edge Validation (`internal/core/block.go:46-50`, `transaction.go:120-126,172-201`)** — Negative timestamps collide with `0` in `BlockHeader.Encode()` and `signingPayload()`; `BasicValidate()` fails to validate `tx.Type` range or upper bound on `len(tx.Data)` (`signingPayload` silently caps `u32Len` at `MaxUint32`); `TxInfo.Timestamp` returns block timestamp instead of tx timestamp (`rpc/api.go:409`).
18. **Rosetta Specification & Precision Gaps (`internal/rosetta/handler.go:115-116,220,269,290,531,615`)** — Hardcoded `"mainnet"`, fake peer IDs, broken `HistoricalBalanceLookup`, `MinGasPrice` instead of `BaseFee`, zero-filled dummy public key when omitted, missing zero-sum check in `preprocess`.
19. **Non-Deterministic / Imprecise CLI & Oracle Conversions (`cmd/oenexa-cli/main.go:174`, `internal/oracle/node.go:113`)** — `float64` multiplication/truncation loses precision on ONXC balances/prices; `chainInfo` underflows `height - 1` if `height == 0` (`rpc/api.go:144`).
20. **Broken Build/Deploy/Docs Synchronization** — Parent `go.work` conflict; unpinned `Dockerfile` base images & `amd64`-only hardcoding; `deploy/base/deployment.yaml` and `monitoring/prometheus/rules.yaml` invalid; `deploy/extractions/oenexa-identity` fails `go test`; docs (`ARCHITECTURE.md`, `API.md`, `OPERATIONS.md`, `RUNBOOK.md`) reference non-existent Kafka/REST/gRPC/Vault/metrics/RPC methods and contain broken PowerShell template strings.

### Low

21. **Ignored Errors & Dead Variables** — `crypto/wallet.go:65-66` (`MarshalBinary`), `shielded/note.go:142-145,189-190` (`Encapsulate`/`NewCipher`/`NewGCM`), `consensus/vote.go:63` (`Verify`), `consensus/engine.go:466,532`, `node/node.go:501,506`, `rpc/server.go:188,298`, `rpc/api.go:444`.
22. **Unbounded Growth of `seenTxs`/`seenBlocks` Sweeps & In-Memory `Engine.chain`** — Random map iteration eviction (`p2p/node.go:343,374`) and `Engine.chain` holding all blocks forever in RAM (`engine.go:106`).
23. **Node Shutdown & Test Quality Gaps** — `node.Start` has no `sync.WaitGroup` tracking goroutines on shutdown (`node.go:338-388`); `TestNode_WithMiner` (`node_test.go:49`) asserts no block height gain; `upgrade_coverage_test.go:482` spawns `upgrade.test.exe` without waiting, emitting `[no tests to run]`; empty `docs/{api,architecture,operations}` and `tests/{unit,integration,e2e}` directories.

---

## 6. Prioritized Phase 2 Plan & Acceptance Criteria

> **Compatibility & Approval Gate:** Items marked **[NEEDS APPROVAL]** alter consensus rules, genesis/state roots, transaction/block formats, or chain/tokenomics semantics and will NOT be applied until explicitly approved by you.

| Order | Task | Scope & Key Actions | Acceptance Criteria | Approval Required? |
|:---:|:---|:---|:---|:---:|
| **0** | **Branch & Clean Prep** | Create new feature branch from `main`, preserve the 11 uncommitted changes safely (ask whether to keep `oenexa-explore` vs `oenexa-node` URLs), remove/quarantine test artifacts cleanly. | New branch checked out; existing uncommitted diffs preserved verbatim; `git status` clean of unintended edits. | Confirm handling of 11 dirty files |
| **1** | **Reproducible Build & Dependencies** | Handle `go.work` isolation (or CI/Makefile `GOWORK=off`), fix or remove broken `deploy/extractions/oenexa-identity`, pin Docker base digests (`golang:1.26.2-alpine`, `distroless`/`scratch`), support multi-arch builds, add `golangci-lint` config & `govulncheck`/secret scan in CI. | Clean checkout builds `oenexa-node`, `oenexa-cli`, `healthcheck` deterministically with `-trimpath` and passes `go vet`, `golangci-lint`, `gosec`, `govulncheck`, and secret scan. | No |
| **2** | **Consensus, Core & Ledger** | Add `ChainID` to `Transaction` + `signingPayload()`; enforce strict tx validation (`Type`, `Data` cap, positive `Timestamp`); canonicalize `BlockHeader` encoding & validate `blk.Hash`, `Version`, `GasLimit`; store validator `PublicKey`s in consensus state/genesis; fix genesis `StateRoot` to match SMT; fix `ProcessProposal` (read-only dry-run, no DB writes before commit); enforce round-matched BFT voting + Tendermint locking + persistent high-water mark for `LocalSigner`; remove uncoordinated local slashing in favor of deterministic equivocation evidence tx/block inclusion; fix or disable/quarantine broken `TxStake`/`TxUnstake`/`DelegationManager`, `ApplyBlockParallel`, `SolvencySumTree`, and **either implement real ZK spend verification or disable `TxUnshield`/`TxShieldedTransfer` until audited ZK circuit is integrated**. | Multi-validator BFT converges deterministically across nodes, restarts, partitions, and view changes; zero replay across chain IDs; zero state-root divergence; supply conservation (`GenesisPremine + Emission - BurnedFees == Transparent + Shielded`) holds at every block; no unverified unshield possible. | **YES** (`Transaction` format / `ChainID`, Genesis `StateRoot`, Shielded verification/gating, Slashing & Staking rules, `SolvencySumTree` hash format) |
| **3** | **Storage & Crash Recovery** | Unify state persistence (`StateDB` + `StateStore`) under a single prefix and atomic LevelDB `Batch` (`Sync: true` on commits); persist `shieldedPool`, `nullifiers`, `commitmentTree`, receipts, tx index, and validator/signer HWM atomically with block + tip; replace `gob` with deterministic bounded canonical binary encoding; fix `storedTip == 0` genesis marker check; add schema versioning, migrations, corruption detection, `reindex`, and `backup`/`restore` commands; bound in-memory `Engine.chain` cache. | Simulated crash tests (`kill -9` mid-commit) recover cleanly with matching `StateRoot`; `reindex` rebuilds state/indexes from blocks; `backup`/`restore` verified end-to-end; `verify_storage` passes on live DB. | **YES** (if switching on-disk block serialization from `gob` to canonical binary) |
| **4** | **P2P Networking & Sync** | Fix `handleBlockSub` so `seenBlocks` is marked only *after* validation; move `SyncReq`/`SyncRes` off global pubsub onto rate-limited direct libp2p request/response streams; wire `ObservePeerHeight` + multi-validator signature verification in `Syncer`; remove `OnBlockReceived` bypassing BFT commit; add Kademlia DHT / peer exchange + subnet diversity / eclipse protections; enforce `ReputationManager` bans via libp2p `ConnectionGater` and bound peer-score map; fix default multiaddr seeds. | Nodes sync cleanly from genesis across 4+ nodes; forged-signature blocks do not censor real blocks; `SyncReq` flood does not amplify across mesh; banned/malicious peers disconnected and refused. | No (wire protocol version bump if moving sync off pubsub) |
| **5** | **Mempool & Fees** | Enforce global byte cap (`MaxMempoolBytes`); check sender queue limits & state nonce/balance/`BaseFee` *before* eviction; order per-sender nonces properly (`(From, Nonce)` queue + fee priority across executable tips); implement safe RBF bump rules; fix `O(N^2)` heap rebuilds. | Flood/DoS tests stay bounded within memory/CPU limits; out-of-order nonces do not stall blocks; RBF replaces strictly higher fee txs. | No |
| **6** | **VM Determinism & Persistence** | Add deterministic instruction/gas metering in `wazero` (remove reliance on wall-clock timeout for consensus); persist contract bytecode in `StateDB`/storage and reload modules on startup; implement proper 32-byte `onxc_caller()` ABI; fix `UseGas` overflow & `Account.StorageRoot`; replace mock `contracts/multisig` hooks or mark experimental. | Deterministic identical gas/outputs across fast & slow hosts; contract calls work after node restart; fuzzing & OOG/loop tests pass without panics. | **YES** (VM gas schedule & `onxc_caller` ABI) |
| **7** | **Wallet, Keys, CLI & Auth** | Add `f.Sync()` + AEAD AAD + pubkey-privkey consistency check in `keystore.Decrypt`; add BIP-39-style / post-quantum deterministic seed backup & restore + test vectors; remove CLI raw private key arg from `oenexa-cli` (use encrypted keystore + stdin/env prompt); replace `float64` parsing with exact fixed-point `nano-ONXC` decimal parsing. | Signed test vectors pass deterministically; keystore backup/restore verified; `oenexa-cli` never accepts keys in argv. | **YES** (if adding keystore v2 format / seed derivation format) |
| **8** | **API, RPC & Operations** | Add opt-in/default auth (Bearer/HMAC or mTLS for sensitive/admin endpoints), safe defaults (`127.0.0.1` RPC & metrics, explicit CORS allowlist, sensible per-IP rate limits), real stored receipts & indexed `O(1)` block/tx lookups, truthful `quantum_telemetry` & `/api/status` network reporting, accurate Rosetta historical queries & fees; add structured JSON logging (`slog`), `sync.WaitGroup` graceful shutdown, `/readyz` + `/livez`, signed release verification in `upgrade`, fixed Docker/K8s/systemd manifests & alerts. | Authenticated & rate-limited RPC tested; receipts reflect real `GasUsed`/`Status`; graceful shutdown exits cleanly with zero leaked goroutines/DB locks; Docker & multi-node local testnet run healthy. | No (unless RPC wire schemas change) |
| **9** | **Testing, Fuzzing, Soak & Docs** | Add race-enabled CI (Linux runner); build multi-node local cluster test suite (sync, partitions, view-change, restarts, invalid blocks/txs); expand fuzz targets (`gob`/binary decode, RPC JSON, Rosetta, P2P messages, WASM); run load & soak tests; rewrite/align `README.md`, protocol spec, operator guide, API reference (`openapi.json`), `SECURITY.md`, `CHANGELOG.md`, release checklist; clean dead stubs/docs. | All unit, race, multi-node, fuzz, load, and soak tests pass; every documented CLI/RPC/ops command verified against live output. | No |

---

*End of Phase 1 Audit. Awaiting explicit approval on the Phase 2 plan and compatibility-affecting items before making any code or branch changes.*
