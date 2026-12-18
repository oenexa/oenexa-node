# `oenexa-node` (ONX Chain / OENEXA) Release & Pre-Mainnet Checklist

Use this checklist before tagging any release or deploying a validator/node upgrade.

---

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

## 4. Mandatory External Sign-Off Before Mainnet Launch

Do **NOT** declare public mainnet readiness until independent third parties complete:

1. **Independent Security & Cryptographic Audit:**
   - Independent third-party audit of `internal/zk` R1CS circuits (`ShieldCircuit`, `UnshieldCircuit`, `ShieldedTransferCircuit`, `RollupTxStepCircuit`), execution of a verifiable multi-party trusted setup ceremony (`oenexa-node zk audit` + `oenexa-node zk mpc` per [`docs/ZK_CIRCUIT_AUDIT_SPEC.md`](ZK_CIRCUIT_AUDIT_SPEC.md)), and verification of signed `ceremony_manifest.json` (`require_audit_manifest = true` + `trusted_audit_pubkeys`) before setting `[zk] enabled = true` in production (default remains fail-closed `zk.enabled = false`)
   - BFT consensus safety/liveness edge cases (`internal/consensus`), Sparse Merkle Trie edge cases (`internal/mpt`), WASM fuel instrumentation (`internal/vm/metering.go`), and keystore/HWM persistence (`internal/keystore`, `internal/consensus/signer.go`)
   - P2P GossipSub & direct stream anti-DoS/Sybil enforcement (`internal/p2p`, `internal/sync`)
   - Integration review of prototype modules (`internal/rollup`, `internal/oracle`, `internal/contracts/*`) if activated on-chain
2. **Independent Legal & Regulatory Review:**
   - Jurisdictional classification of **ONXC** and genesis allocations (`5M` Treasury / `3M` Liquidity / `2M` Staking Bootstrap)
   - Privacy / shielded-pool compliance requirements for validators, RPC operators, and exchanges
   - Open-source license compliance audit across `go.mod` / container base layers and terms of service for public RPC gateways
