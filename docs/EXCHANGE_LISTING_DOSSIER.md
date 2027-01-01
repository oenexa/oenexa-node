# ONX Chain (ONXC) — Institutional Cryptocurrency Exchange Listing Technical Dossier

> **Prepared For:** Tier-1 & Institutional Exchange Engineering, Custody, Listing & Security Teams (Binance, Coinbase, Kraken, and Rosetta/JSON-RPC compatible venues)
> **Protocol:** ONX Chain (`oenexa-node`) | **Native Coin:** ONXC | **Version:** `v1.0.0` (Pre-Audit Technical Candidate)
> **Disclosure Notice:** Unavailable external commercial, market, audit, and regulatory items are explicitly marked **`UNAVAILABLE / BLOCKED`** and are never estimated or fabricated.

---

## 1. Project Overview

**OENEXA / ONX Chain** is an independent Layer-1 Proof-of-Stake Byzantine Fault Tolerant (BFT) blockchain engineered from genesis with **NIST-standardized Post-Quantum Cryptography**:
- **Digital Signatures:** NIST FIPS 204 **ML-DSA-65** (Category 3 / 192-bit quantum security; `1952`-byte public keys, `3309`-byte signatures)
- **Key Encapsulation (Shielded Notes):** NIST FIPS 203 **ML-KEM-768**
- **Hashing & State Commitment:** NIST FIPS 202 **SHA-3-256** + Sparse Merkle Trie (SMT)
- **Deterministic Finality:** 2-second target block interval with instant single-slot BFT finality (`>2/3` validator voting power precommit quorum certificate `CommitVotes`).

---

## 2. ONX Chain Architecture

- **Execution Layer:** Deterministic account-based state machine (`internal/state`), Sparse Merkle Trie world state (`internal/mpt`), `wazero` pure-Go metered WASM VM (`internal/vm`).
- **Consensus Layer:** Tendermint-style round-based BFT (`internal/consensus`) with proposer rotation, polka locking/re-proposal liveness, on-chain equivocation slashing evidence, disk-fsynced validator high-water mark (`validator_hwm.json`), and `>2/3` precommit `CommitVotes` certificates.
- **Networking & Sync:** `go-libp2p` GossipSub + Noise/TLS transport + direct block/snapshot sync streams (`internal/p2p`, `internal/sync`) verifying `>2/3` BFT commit certificates in multi-validator networks.
- **Persistence:** Embedded LevelDB (`ONXBLK02` binary block codec with SHA-3-256 integrity checks, atomic state flushes, address tx index `atx:`, receipt index `r:`, streaming checksummed backup/restore).
- **APIs:** JSON-RPC 2.0 (`onxc_*` + `eth_*` aliases), Coinbase Rosetta v1.4.14 Data & Construction APIs, SSE (`/api/events`), WebSocket (`/ws`), Prometheus (`/metrics`).

---

## 3. Native ONXC Specification

| Parameter | Canonical Value | Source Verification |
|:---|:---|:---|
| **Coin Name** | OENEXA Coin | `internal/core/types.go` (`CoinName`) |
| **Ticker / Symbol** | `ONXC` | `internal/core/types.go` (`Ticker`) |
| **Asset Type** | Native Layer-1 Coin (Account Model) | `internal/state` |
| **Decimals** | `9` (`1 ONXC = 1,000,000,000 nano-ONXC`) | `internal/core/types.go` (`OneONXC`) |
| **Hard Maximum Supply** | `100,000,000 ONXC` (`10^17 nano-ONXC`) | `internal/core/types.go` (`MaxSupply`) |
| **Genesis Premine** | `10,000,000 ONXC` (`5M` Treasury + `3M` Liquidity Reserve + `2M` Staking Bootstrap) | `internal/core/tokenomics.go`, `genesis.go` |
| **Initial Block Reward** | `45 ONXC` (`45,000,000,000 nano-ONXC`) | `internal/core/tokenomics.go` |
| **Halving Interval** | Every `1,000,000` blocks (32 eras, right-shift `>> era`) | `internal/core/tokenomics.go` |
| **Exact Max Gross Issuance** | `99,999,999.969 ONXC` (`10M` premine + `89,999,999.969` block rewards; `0.031 ONXC` unmintable integer dust strictly `< 100M`) | `internal/core/tokenomics.go` (`MaxGrossSupplyNanoONXC`) |
| **Transaction Fee Model** | EIP-1559 dynamic `BaseFee` burned permanently + priority tip to block proposer; base transfer gas `21,000` | `internal/core/fees.go`, `internal/state/block_processor.go` |
| **Shielded Pool (`[zk]`)** | **Fail-closed disabled (`enabled = false`)** until external circuit audit & public MPC ceremony | `configs/mainnet.toml`, `internal/node/init_zk.go` |

---

## 4. Consensus Specification

- **Algorithm:** BFT Proof-of-Stake with deterministic proposer selection (`ProposerForRound(height, round)`).
- **Quorum:** Strictly `> 2/3` of total active voting power (`3f + 1` Byzantine fault tolerance).
- **Cross-Chain Vote Replay Protection:** Domain-separated vote signing payload `"OENEXA_VOTE_V1" || ChainID(8 BE) || Type || Height || Round || BlockHash || Voter`.
- **Slashing & Anti-Equivocation:** Double-signing votes at the same `(height, round, voteType)` produces verifiable `EquivocationEvidence` committed on-chain; local validator signer persists atomic fsynced `validator_hwm.json` before emitting any signature.

---

## 5. Network Identifiers & Mainnet Configuration

| Network | `chain_id` (`chain.network_id`) | Rosetta `network_identifier` | Default P2P Port | Default RPC / Rosetta Port | Config File |
|:---|:---|:---|:---|:---|:---|
| **Mainnet** | `1` (`0x1`) | `{"blockchain":"oenexa","network":"mainnet"}` | `8765/tcp` | `8545/tcp` (loopback default) | [`configs/mainnet.toml`](../configs/mainnet.toml) |
| **Testnet** | `2` (`0x2`) | `{"blockchain":"oenexa","network":"testnet"}` | `18765/tcp` | `18545/tcp` (loopback default) | [`configs/testnet.toml`](../configs/testnet.toml) |

- **Public Mainnet Seed Peer Multiaddrs (`/dns4/.../tcp/8765/p2p/<PeerID>`):** **UNAVAILABLE / BLOCKED** (awaiting production validator infrastructure provisioning; validated by `oenexa-node config validate`).
- **Canonical Mainnet Genesis Block Hash:** **UNAVAILABLE / BLOCKED** (final genesis validator keys and reserve addresses `5M/3M/2M` require an independently approved [genesis ceremony](MAINNET_GENESIS.md) and verified reserve proofs).
- **Planned Public RPC Endpoints:** `https://rpc.oenexa.com`, `https://node.oenexa.com`, `https://chain.oenexa.com` (Caddy TLS proxy configured in `Caddyfile` & `oenexa-infra/caddy/Caddyfile`; live DNS/TLS operational status: **UNAVAILABLE / BLOCKED** until host deployment).

---

## 6. Node Deployment Guide (Exchange Custody / Observer Node)

Exchanges should operate dedicated **non-validating full/archive observer nodes** (`miner_enabled = false`, `pruning_mode = "archive"`, `rpc.auth_token` set, bound to private VPC/loopback):

```bash
# 1. Build reproducible static pure-Go binaries (CGO_ENABLED=0)
export GOWORK=off CGO_ENABLED=0
go build -mod=readonly -trimpath -ldflags="-s -w -buildid=" -o bin/oenexa-node ./cmd/node
go build -mod=readonly -trimpath -ldflags="-s -w -buildid=" -o bin/oenexa-cli ./cmd/oenexa-cli

# 2. Validate configuration before startup
./bin/oenexa-node config validate --config configs/mainnet.toml

# 3. Start observer node (set ONXC_RPC_TOKEN via secret manager)
./bin/oenexa-node start --config configs/mainnet.toml

# 4. Verify liveness & readiness
curl -fsS http://127.0.0.1:8545/livez
curl -fsS http://127.0.0.1:8545/readyz
```
Docker standalone deployment: [`Dockerfile`](../Dockerfile), [`docker-compose.prod.yml`](../docker-compose.prod.yml), [`docs/OPERATOR_GUIDE.md`](OPERATOR_GUIDE.md), [`docs/RUNBOOK.md`](RUNBOOK.md).

---

## 7. RPC API & Coinbase Rosetta v1.4.14 Reference

- **JSON-RPC 2.0 Reference:** [`docs/API.md`](API.md) and OpenAPI 3.1 schema [`api/v1/openapi.json`](../api/v1/openapi.json).
- **Precision Notice for Exchanges:** Always consume exact integer base units via `balance_nano_str`, `circulating_supply_nano_str`, `amount_nano`, and `fee_nano` (`1 ONXC = 10^9 nano-ONXC`); never use IEEE-754 floating-point values for ledger balances.
- **Rosetta API v1.4.14 (`internal/rosetta`):**
  - Data API: `/network/list`, `/network/status` (includes `sync_status`, `oldest_block_identifier`, non-null `peers`), `/network/options`, `/account/balance`, `/block`, `/block/transaction`, `/mempool`, `/mempool/transaction`.
  - Construction API (Air-Gapped Cold Custody): `/construction/derive` -> `/construction/preprocess` -> `/construction/metadata` -> `/construction/payloads` -> `/construction/parse` -> `/construction/combine` -> `/construction/hash` -> `/construction/submit`.
  - Standard `public_keys` supported on `/construction/metadata` & `/construction/payloads`; Rosetta domain errors return HTTP `500` with structured `Error` objects.
  - **Certification Status:** Internal v1.4.14 conformance test suite passes (`internal/rosetta/conformance_v14_test.go`); **official Coinbase Rosetta CLI validation / Coinbase listing certification has NOT been completed (`UNAVAILABLE / BLOCKED`)**.

---

## 8. Address Format, Transaction Format & Offline Signing Guide

- **Address Format:** `32` bytes (`64` lowercase hexadecimal characters, optional `0x` prefix), computed deterministically as `SHA-3-256(ML-DSA-65 PublicKey[1952 bytes])`. No checksum encoding variant beyond hex length/character validation; zero address (`0x00...00`) is disallowed for genesis allocations and burns.
- **Canonical Wire Format (`ONXTX01`):**
  - `Magic(7B "ONXTX01") || Version(1B) || Type(1B) || ChainID(8B BE) || Nonce(8B BE) || From(32B) || To(32B) || Amount(8B BE) || GasLimit(8B BE) || GasPrice(8B BE) || Timestamp(8B signed BE) || DataLen(4B BE) || Data || PubKeyLen(4B BE) || PubKey || SigLen(4B BE) || Sig || Hash(32B)`.
- **Canonical Signing Payload:** `Version(1B) || Type(1B) || ChainID(8B BE) || Nonce(8B BE) || From(32B) || To(32B) || Amount(8B BE) || GasLimit(8B BE) || GasPrice(8B BE) || Timestamp(8B signed BE) || DataLen(4B BE) || Data || PubKey`.
- **Canonical Tx Hash:** `SHA-3-256(SigningPayload || Signature)`.
- **Offline Signing & Hot/Cold Custody Pattern:**
  1. Hot/online service queries `onxc_getTransactionCount` (nonce) and `onxc_feeEstimate` (or Rosetta `/construction/metadata`).
  2. Cold/air-gapped HSM signs `SigningPayload` using NIST ML-DSA-65 (`github.com/oenexa/oenexa/pkg/sdk` `tx.Sign(kp)` or Rosetta `/construction/combine`). Private keys NEVER touch online hosts and are wiped via `kp.Zeroize()`.
  3. Online broadcaster submits canonical `ONXTX01` hex via `onxc_sendRawTransaction` or Rosetta `/construction/submit`.
- **Cross-Language SDKs & Shared Vectors:**
  - Go SDK: [`pkg/sdk`](../pkg/sdk/README.md) (`github.com/oenexa/oenexa/pkg/sdk`)
  - TypeScript SDK: [`sdk/typescript`](../sdk/typescript/README.md) (`@oenexa/onx-sdk`)
  - Shared byte-for-byte test vectors: [`sdk/test-vectors/tx-vectors.json`](../sdk/test-vectors/tx-vectors.json)

---

## 9. Deposit Monitoring, Withdrawal Processing & Finality Policy

- **Deposit Monitoring:**
  1. Poll sequential finalized blocks via `onxc_blockByHeight` (or Rosetta `/block`) from your local observer node.
  2. For each transaction matching a customer deposit address, verify execution receipt via `onxc_getTransactionReceipt` (`status == "0x1"`) OR call atomic `onxc_verifyPayment`.
  3. **NEVER credit deposits from unconfirmed mempool transactions or reverted receipts (`status == "0x0"`).**
- **Finality & Confirmation Policy:**
  - ONX Chain BFT provides **instant deterministic finality** upon commit (`>2/3` active validator precommit quorum).
  - Recommended exchange confirmation policy: **1–3 finalized blocks (~2–6 seconds)** for standard retail deposits; **10 finalized blocks (~20 seconds)** for high-value institutional settlements to allow secondary observer cross-checks.
- **Withdrawal Processing:**
  - Maintain per-hot-wallet monotonic nonce tracking reconciled against `onxc_getTransactionCount`.
  - Set `gas_price >= base_fee + standard_tip` (`onxc_feeEstimate`).
  - Broadcast idempotently; do NOT auto-retry `onxc_sendRawTransaction` with a new nonce/timestamp without first verifying prior `tx_hash` finality (`WaitForFinality`).

---

## 10. Network Upgrade Policy, Tokenomics & Supply Verification

- **Upgrades:** Coordinated via `internal/upgrade` signed ML-DSA-65 release binaries (`SHA3SUMS` + `.sig`), rolling observer-first upgrades maintaining `>2/3` validator quorum online.
- **Reproducible Supply Verification:**
  - Run `onxc_getCirculatingSupply`, `onxc_getTotalSupply`, and `onxc_getTokenomics` on any synced node.
  - Verified mathematically & via property tests (`internal/core/tokenomics_property_test.go`):
    - Era `0` (blocks `1..1,000,000`): `45 ONXC/block` -> `45,000,000 ONXC`
    - Era `1` (blocks `1,000,001..2,000,000`): `22.5 ONXC/block` -> `22,500,000 ONXC`
    - ...
    - Era `31`: `0.000000020 ONXC/block` (`20 nano-ONXC`) -> `20,000 ONXC`
    - Era `>= 32`: `0 ONXC/block`
    - Cumulative gross cap = `10,000,000 + 89,999,999.969 = 99,999,999.969 ONXC <= 100,000,000 ONXC` minus cumulative EIP-1559 burned fees.
  - Note: The `3,000,000 ONXC` Liquidity Reserve is **included inside** the `10,000,000 ONXC` Genesis Premine (`5M` Treasury + `3M` Liquidity + `2M` Staking Bootstrap = `10M`, zero double allocation).

---

## 11. Explorer, Security, Audit Evidence & Incident Response

- **Blockchain Explorer:** `oenexa-explorer` (React 19 stateless SPA querying canonical node RPC directly; displays finalized blocks, receipts, address history via `onxc_getAddressTransactions`, supply/Turnstile Proof-of-Reserves, and stale-head telemetry warnings). Planned public URL: `https://explorer.oenexa.com` (live public deployment status: **UNAVAILABLE / BLOCKED**).
- **Security Documentation:** [`SECURITY.md`](SECURITY.md), [`security/threat-model.md`](../security/threat-model.md), [`docs/CROSS_CHAIN_BRIDGE_ARCHITECTURE.md`](CROSS_CHAIN_BRIDGE_ARCHITECTURE.md).
- **Internal Verification Evidence:** `go mod verify`, `go vet`, `golangci-lint`, `gosec`, `govulncheck`, unit/integration/property/fuzz suites, and reproducible `CGO_ENABLED=0` static builds (internal verification ONLY — **NOT an independent audit**).
- **Independent External Security Audit Report:** **UNAVAILABLE / BLOCKED** (must be completed and attached prior to live exchange listing).
- **Incident Response:** [`docs/RUNBOOK.md`](RUNBOOK.md) & [`SECURITY.md`](SECURITY.md); Security Disclosure Contact: `security@oenexa.com` (PGP key publication & 24/7 on-call escalation rotation: **UNAVAILABLE / BLOCKED** until mainnet operations launch).

---

## 12. Commercial, Market & Regulatory Disclosures (Explicitly Unavailable)

The following non-technical listing questionnaire fields are **NOT available from source code and MUST NOT be fabricated**:

- **Live Trading Volume / Market Capitalization / Circulating Holder Count:** `UNAVAILABLE` (pre-mainnet / no public trading active)
- **Legal Opinion / MiCA Whitepaper Notification / Jurisdictional Regulatory Approvals:** `BLOCKED / UNAVAILABLE`
- **External Penetration Test & Smart Contract Audit Certificates:** `BLOCKED / UNAVAILABLE`
- **Exchange Partnerships / Market Maker Agreements:** `UNAVAILABLE`
- **Canonical Public Repositories:**
  - Node & SDKs: `https://github.com/oenexa/oenexa-node` (`ghcr.io/oenexa/oenexa-node`)
  - Explorer: `oenexa-explorer`
  - Smart Contracts (EVM): `oenexa-contracts`
  - AMM / Liquidity Engine: `oenexa-liquidity`
