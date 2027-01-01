# `oenexa-node` — ONX Chain Full Node

**ONX Chain** (in the **OENEXA** ecosystem) is a sovereign, post-quantum, privacy-preserving Layer-1 blockchain governed by **ONX Protocol** and connected over **ONX Network**. Its native coin is **ONXC** (*Open Network for the Next Generation Coin*), implemented in Go by **`oenexa-node`**.

## Documentation Index

**Network 1 requires a signed genesis manifest.** The stock mainnet template cannot boot without approvals. Read the [ceremony guide](docs/MAINNET_GENESIS.md) and [launch plan](docs/ONXC_PUBLIC_LAUNCH_PLAN.md) before upgrading.

- [Protocol Specification](docs/PROTOCOL.md) — coin parameters, binary formats, EIP-1559 fees, BFT consensus, WASM metering, shielded Turnstile, P2P & sync
- [Architecture Decision Records](docs/adr/) — post-quantum BFT consensus, persistent supply accounting, and fail-closed ZK policy
- [Operator Guide](docs/OPERATOR_GUIDE.md) — build, TOML config, systemd/Docker/K8s packaging, keystores, backups/restore, upgrades & rollback
- [API Reference](docs/API.md) & [`api/v1/openapi.json`](api/v1/openapi.json) — JSON-RPC 2.0, Rosetta v1.4.14, health/readiness probes, Bearer auth
- [Security Policy](docs/SECURITY.md) & [Threat Model](security/threat-model.md) — cryptographic model, defenses, disclosure, pre-mainnet audit scope
- [Release Checklist](docs/RELEASE_CHECKLIST.md) — reproducible build verification, signing, rollout/rollback, and external sign-off gates
- [Audit, Remediation & Full Index](docs/README.md) — [`docs/audit/`](docs/audit/README.md), [`docs/remediation/`](docs/REMEDIATION_PLAN_AND_NOTES.md), benchmarks & operations manuals
- [Changelog](docs/CHANGELOG.md) — unreleased and versioned release history

---

## Core Specifications

| Property             | Value                                                                    | Source                                                                     |
|:---------------------|:-------------------------------------------------------------------------|:---------------------------------------------------------------------------|
| **Native Coin**      | **ONXC** (`Open Network for the Next Generation Coin`)                   | [`internal/core/types.go`](internal/core/types.go)                         |
| **Atomic Unit**      | `1 ONXC = 1,000,000,000 nano-ONXC` (`9` decimals)                        | [`internal/core/types.go`](internal/core/types.go)                         |
| **Hard Supply Cap**  | `100,000,000 ONXC` (`10M` Genesis Premine + `90M` Block Rewards)         | [`internal/core/tokenomics.go`](internal/core/tokenomics.go)               |
| **Block Interval**   | `2` seconds (`RoundTimeout = 4s`, >2/3 BFT finality)                     | [`internal/consensus/engine.go`](internal/consensus/engine.go)             |
| **Halving Schedule** | Initial `45 ONXC/block`, halving every `1,000,000` blocks                | [`internal/core/tokenomics.go`](internal/core/tokenomics.go)               |
| **Chain IDs**        | Mainnet `1`, Testnet `2`, Local/Docker Devnet `1337` (`ValidateForChain`)| [`internal/core/types.go`](internal/core/types.go), [`configs/`](configs/) |
| **Cryptography**     | `ML-DSA-65` (FIPS 204), `ML-KEM-768` (FIPS 203), `SHA-3-256` (FIPS 202)  | [`internal/crypto/`](internal/crypto/), [`internal/shielded/`](internal/shielded/) |
| **Fee Model**        | Dynamic EIP-1559 (`InitialBaseFee = 10`, `MinBaseFee = 1 nano-ONXC/gas`) | [`internal/core/fee.go`](internal/core/fee.go)                             |
| **Privacy Engine**   | Dual-Pool (Transparent + Shielded) with Turnstile + fail-closed verifier | [`internal/shielded/`](internal/shielded/), [`internal/state/`](internal/state/) |
| **Smart Contracts**  | Pure-Go `wazero` WebAssembly runtime (`OenexaVM` deterministic fuel meter)| [`internal/vm/`](internal/vm/)                                             |
| **State Storage**    | `256`-bit Sparse Merkle Trie over LevelDB (`ONXBLK02` atomic batching)   | [`internal/mpt/`](internal/mpt/), [`internal/storage/`](internal/storage/) |
| **APIs**             | JSON-RPC 2.0 (`onxc_*` & `eth_*`), Rosetta v1.4.14, `/readyz`, `/metrics` | [`internal/rpc/`](internal/rpc/), [`internal/rosetta/`](internal/rosetta/) |

---

## Quick Start

### 1. Reproducible Pure-Go Build (`CGO_ENABLED=0`)

Linux / macOS:
```bash
export GOWORK=off
export CGO_ENABLED=0
go build -mod=readonly -ldflags="-s -w -buildid=" -trimpath -o bin/oenexa-node ./cmd/node
go build -mod=readonly -ldflags="-s -w -buildid=" -trimpath -o bin/oenexa-cli ./cmd/oenexa-cli
go build -mod=readonly -ldflags="-s -w -buildid=" -trimpath -o bin/healthcheck ./cmd/healthcheck
```

Windows PowerShell:
```powershell
$env:GOWORK='off'
$env:CGO_ENABLED='0'
go build -mod=readonly -ldflags="-s -w -buildid=" -trimpath -o bin/oenexa-node.exe ./cmd/node
go build -mod=readonly -ldflags="-s -w -buildid=" -trimpath -o bin/oenexa-cli.exe ./cmd/oenexa-cli
go build -mod=readonly -ldflags="-s -w -buildid=" -trimpath -o bin/healthcheck.exe ./cmd/healthcheck
```

### 2. Run Local Devnet

```bash
# Linux / macOS
./scripts/run-local.sh --reset

# Windows PowerShell
.\scripts\run-local.ps1 -Reset
```

### 3. Run Verification Suite

```bash
export GOWORK=off
go vet -mod=readonly ./...
go test -mod=readonly -count=1 -timeout 180s ./...
(cd deploy/extractions/oenexa-identity && go test -mod=readonly -count=1 ./...)
```

---

## Repository Layout

- `cmd/node`: Full node & validator CLI (`oenexa-node start`, `wallet`, `db`, `tx`, `query`, `version`)
- `cmd/oenexa-cli`: Lightweight client CLI (`keygen`, `recover`, `balance`, `transfer`, `info`)
- `cmd/healthcheck`, `cmd/loadtest`, `cmd/multisig`: Container healthprobe, RPC load generator, WASM multisig entry
- `internal/core`: Blocks, transactions (`ValidateForChain`), EIP-1559 fees, genesis, ONXC tokenomics, solvency proofs
- `internal/crypto`, `internal/keystore`: `ML-DSA-65`, `SHA-3-256`, HKDF recovery, and `Argon2id` + `AES-256-GCM` keystores
- `internal/consensus`: BFT consensus engine, `PersistentLocalSigner` HWM protection, validator set, 10% equivocation slashing
- `internal/mempool`: Dual-heap priority mempool (`64 MiB` byte cap, `100,000` tx cap, 10% RBF, sequential nonce ordering)
- `internal/state`, `internal/mpt`, `internal/storage`: State execution, 256-bit SMT, `ONXBLK02` atomic batches, backup/restore/verify/reindex
- `internal/shielded`: Confidential `ML-KEM-768` notes, nullifier set, `NoteCommitmentTree`, Turnstile guard
- `internal/vm`: `OenexaVM` WASM runtime with deterministic bytecode loop/block gas instrumentation
- `internal/p2p`, `internal/sync`, `internal/upgrade`: `libp2p` GossipSub, `/24` Sybil gater, `/oenexa/sync/1.0.0`, SHA-3-256 + ML-DSA-65 upgrades
- `internal/rpc`, `internal/rosetta`, `internal/metrics`: JSON-RPC 2.0 (Bearer auth & rate limiting), Rosetta v1.4.14, Prometheus `/metrics`
- `internal/oracle`, `internal/rollup`: Signed ML-DSA-65 price oracle aggregator and verified L2 rollup sequencer/bridge
- `test/`: Multi-node cluster sync/partition/restart tests, burst load & sustained soak tests, BDD suite, fuzz targets
- `configs/`, `deploy/`, `scripts/`: Network TOML configs, systemd/Kubernetes/Docker manifests, local launchers
