# `oenexa-node` (ONX Chain / OENEXA) Release & Pre-Mainnet Checklist

Use this checklist before tagging any release or deploying a validator/node upgrade.

---

## Mainnet genesis preflight

- [ ] Follow the [signed ceremony procedure](MAINNET_GENESIS.md). Verify the independently pinned roster, canonical bytes, all approvals and reserve proofs on separate hosts.
- [ ] Inventory automatic deploy targets and reject unsigned network 1 data. Rehearse a paired backup restore with the correct signer high-water mark.

## 1. Clean-Checkout Verification

Run every command from a clean checkout (`GOWORK=off` isolates from any parent `go.work`):

- [x] **Module integrity & static builds:** (`go mod verify`, `go build ./...`, `GOOS=js GOARCH=wasm` build, and `deploy/extractions/oenexa-identity` verified locally)
  ```bash
  export GOWORK=off CGO_ENABLED=0
  go mod verify
  go build -mod=readonly -ldflags="-s -w -buildid=" -trimpath ./...
  ```
- [x] **Static analysis & security scanners (matching CI Go toolchain):** (`go vet`, `golangci-lint`, `gosec`, and `govulncheck` — 0 issues)
  ```bash
  go vet -mod=readonly ./...
  golangci-lint run ./...
  gosec -exclude-dir=deploy/extractions ./...
  govulncheck ./...
  ```
- [ ] **Unit, integration, BDD, cluster & soak tests:**
  ```bash
  go test -mod=readonly -count=1 -timeout=5m ./...
  (cd deploy/extractions/oenexa-identity && go test -mod=readonly -count=1 ./...)
  OENEXA_CHAOS_DURATION=30s OENEXA_SOAK_DURATION=30s bash scripts/run-chaos-soak.sh
  ```
- [ ] **Race detector (on Linux / cgo-enabled host or CI):**
  ```bash
  CGO_ENABLED=1 go test -mod=readonly -race -count=1 -timeout=5m ./...
  ```
- [ ] **Parser, storage, P2P, RPC, and WASM fuzz smoke runs:**
  ```bash
  go test -mod=readonly -run='^$' -fuzz=FuzzTransactionValidate -fuzztime=5s ./internal/core
  go test -mod=readonly -run='^$' -fuzz=FuzzBinaryBlockDecode -fuzztime=5s ./internal/storage
  go test -mod=readonly -run='^$' -fuzz=FuzzP2PPacketDecode -fuzztime=5s ./internal/p2p
  go test -mod=readonly -run='^$' -fuzz=FuzzJSONRPCDispatch -fuzztime=5s ./internal/rpc
  go test -mod=readonly -run='^$' -fuzz=FuzzWASMInstrumentGas -fuzztime=5s ./internal/vm
  go test -mod=readonly -run='^$' -fuzz=FuzzTransactionGobDecode -fuzztime=5s ./test
  ```
- [x] **SRP Line Count (`< 385` lines):** Confirm no `.go` file is `>= 385` lines (`< 385`).
- [x] **Tracked secret check:** Confirm no `.env` (non-template), `.pem`, `.key`, `keystore.json`, or hardcoded secrets in `deploy/` or `configs/`.

---

## 2. Reproducible Artifacts & Signing

- [x] Dry-run reproducible build verification (`linux/amd64` + `windows/amd64`, bit-for-bit SHA-3-256 verified) and full release OS/arch build target matrix (`linux/amd64`, `linux/arm64`, `darwin/amd64`, `darwin/arm64`, `windows/amd64` on release tag):
  ```bash
  VERSION=vX.Y.Z bash scripts/build-release.sh
  # or full uncached verify + artifact build:
  make release VERSION=vX.Y.Z
  ```
- [ ] Verify `<asset>.sha3sum` and `SHA3SUMS` lowercase SHA-3-256 digests are emitted for every `node-*` and `oenexa-cli-*` binary in `dist/release/`.
- [x] Verified `.sha3sum`, `SHA3SUMS`, and ephemeral ML-DSA-65 `release sign` / `release verify` dry-run locally; repeat for live release assets using air-gapped maintainer keystore (or CI release keystore secrets `RELEASE_KEYSTORE_B64` + `RELEASE_KEYSTORE_PASSWORD` in `.github/workflows/release.yml`):
  ```bash
  oenexa-node release sign --keystore /path/to/maintainer-keystore.json --file dist/release/node-linux-amd64
  oenexa-node release pubkey --keystore /path/to/maintainer-keystore.json
  oenexa-node release verify --file dist/release/node-linux-amd64 --pubkey <hex>
  ```
- [ ] Publish `trusted_release_pubkeys` (`RELEASE_PUBKEY.txt`) in release notes and operator configs (`[upgrade].trusted_release_pubkeys`) when `auto_apply = true` is used.

---

## 3. Rollout & Rollback Plan

- [ ] Back up existing validator `data_dir` (`oenexa-node db backup --datadir <dir> --out <backup>`) and copy `validator_hwm.json` securely.
- [ ] Upgrade observer / non-validator nodes first; verify `/livez`, `/readyz`, `/metrics`, and block sync catch-up.
- [ ] Upgrade validators in rolling fashion preserving `> 2/3` voting power online at all times.
- [ ] Verify identical tip block hash and `StateRoot` across upgraded and non-upgraded nodes.
- [ ] **Rollback Trigger:** Any consensus stall, failed `db verify`, or unexpected state divergence -> halt upgraded nodes, restore previous binary and pre-upgrade DB backup (`oenexa-node db restore`), and restart.

---

## 4. Mandatory External Sign-Off & Operational Release Gates

> **Governance Law:** Coding and internal verification agents CANNOT provide external security certification, legal/regulatory approval, or authorize live asset deployment. Any gate missing external sign-off MUST remain **`BLOCKED`** and MUST NEVER be bypassed.

| Release Gate | Owner | Required Evidence | Current Status |
|:---|:---|:---|:---|
| **External Security Audit (L1 Node & Cryptography)** | Independent 3rd-party auditing firm | Signed final report covering BFT consensus, SMT, WASM metering, P2P/sync, RPC/Rosetta, keystore/HWM, and remediation re-test | **BLOCKED** (pending external engagement) |
| **ZK Circuit Audit & Public MPC Ceremony** | Independent ZK auditor + public ceremony participants | Signed `ceremony_manifest.json` + `[zk] require_audit_manifest = true` + `trusted_audit_pubkeys`. Default MUST remain `[zk] enabled = false` | **BLOCKED** (fail-closed default enforced) |
| **Bridge Security Review & Custody Authorization** | Security Architecture Board + 3rd-party bridge auditor | Approved custody model (validator-attested vs MPC/TSS vs light client), smart contract audit of `WrappedONXC.sol`, native L1 escrow audit, relayer ops drill | **BLOCKED** (no live bridge active) |
| **Legal Compliance & Token Classification** | Qualified external legal counsel | Formal legal opinion on ONXC utility/commodity/asset status across target jurisdictions and genesis allocation governance (`5M` Treasury / `3M` Liquidity / `2M` Staking Bootstrap) | **BLOCKED** (no legal opinion on file) |
| **EU MiCA Assessment & Whitepaper Readiness** | Qualified EU regulatory counsel + Product/Compliance | MiCA Title II/III crypto-asset whitepaper notification & legal sign-off matching actual implementation | **BLOCKED** (pending legal & whitepaper sign-off) |
| **Exchange Technical Documentation** | Core Protocol Engineering | Verified [`docs/EXCHANGE_LISTING_DOSSIER.md`](EXCHANGE_LISTING_DOSSIER.md), Rosetta v1.4.14 conformance tests, Go & TypeScript SDKs with shared test vectors | **READY FOR REVIEW** (pending live mainnet RPC/bootstrap coords & external audit report) |
| **Liquidity Authorization** | Treasury / Multi-Sig Governance | Signed governance resolution authorizing allocation of any portion of the `3,000,000 ONXC` genesis liquidity reserve; zero automatic public liquidity deployment | **BLOCKED** (requires explicit authorization) |
| **Mainnet Operational Readiness** | SRE / Validator Operations | Provisioned production seed nodes (`/dns4/.../p2p/<PeerID>`), DNS & TLS for `rpc/node/chain.oenexa.com`, multi-node soak test, alert routing, tested DR backup/restore | **BLOCKED** (pending production hosts, seed PeerIDs, and multi-node soak) |
| **Incident Response Readiness** | Security & On-Call Operations | 24/7 on-call rotation, tested pause/rollback drills, `security@oenexa.com` PGP key published, emergency validator coordination channel | **BLOCKED** (pending operational staffing & dry-run drill) |

### Detailed Audit Scope Required Before Unblocking

1. **Independent Security & Cryptographic Audit:**
   - Independent third-party audit of `internal/zk` R1CS circuits (`ShieldCircuit`, `UnshieldCircuit`, `ShieldedTransferCircuit`, `RollupTxStepCircuit`), execution of a verifiable multi-party trusted setup ceremony (`oenexa-node zk audit` + `oenexa-node zk mpc` per [`docs/ZK_CIRCUIT_AUDIT_SPEC.md`](ZK_CIRCUIT_AUDIT_SPEC.md)), and verification of signed `ceremony_manifest.json` (`require_audit_manifest = true` + `trusted_audit_pubkeys`) before setting `[zk] enabled = true` in production (default remains fail-closed `zk.enabled = false`)
   - BFT consensus safety/liveness edge cases (`internal/consensus`), Sparse Merkle Trie edge cases (`internal/mpt`), WASM fuel instrumentation (`internal/vm/metering.go`), and keystore/HWM persistence (`internal/keystore`, `internal/consensus/signer.go`)
   - P2P GossipSub & direct stream anti-DoS/Sybil enforcement (`internal/p2p`, `internal/sync`)
   - Smart contracts (`oenexa-contracts`: `WrappedONXC.sol`, `OenexaLiquidityPool.sol`, `OenexaMpcVault.sol`, `OenexaProofOfReserves.sol`, `OenexaSolvencyCircuitBreaker.sol`) using Foundry fuzz/invariant suites and Slither
   - Integration review of prototype modules (`internal/rollup`, `internal/oracle`, `internal/contracts/*`) if activated on-chain
2. **Independent Legal & Regulatory Review:**
   - Jurisdictional classification of **ONXC** and genesis allocations (`5M` Treasury / `3M` Liquidity / `2M` Staking Bootstrap)
   - EU MiCA compliance & whitepaper validation
   - Privacy / shielded-pool compliance requirements for validators, RPC operators, and exchanges
   - Open-source license compliance audit across `go.mod` / container base layers and terms of service for public RPC gateways
