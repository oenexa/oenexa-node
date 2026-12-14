# `oenexa-node` (ONX Chain / OENEXA) Release & Pre-Mainnet Checklist

Use this checklist before tagging any release or deploying a validator/node upgrade.

---

## 1. Clean-Checkout Verification

Run every command from a clean checkout (`GOWORK=off` isolates from any parent `go.work`):

- [ ] **Module integrity & static builds:**
  ```bash
  export GOWORK=off CGO_ENABLED=0
  go mod verify
  go build -mod=readonly -ldflags="-s -w -buildid=" -trimpath ./...
  ```
- [ ] **Static analysis & security scanners (matching CI Go toolchain):**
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
- [ ] **SRP Line Count (`< 385` lines):** Confirm no `.go` file is `>= 385` lines (`< 385`).
- [ ] **Tracked secret check:** Confirm no `.env` (non-template), `.pem`, `.key`, `keystore.json`, or hardcoded secrets in `deploy/` or `configs/`.

---

## 2. Reproducible Artifacts & Signing

- [ ] Build target OS/arch binaries with `CGO_ENABLED=0 -trimpath -ldflags="-s -w -buildid= -X github.com/oenexa/oenexa/internal/upgrade.version=<tag>"`.
- [ ] Generate lowercase SHA-3-256 digests (`<asset>.sha3sum`) for every release binary.
- [ ] Sign each release binary using an air-gapped maintainer ML-DSA-65 release key (`upgrade.SignReleaseFile`) to produce `<asset>.sig` matching `"OENEXA-RELEASE-V1:" + sha3sum`.
- [ ] Publish `trusted_release_pubkeys` in release notes and operator configs when `auto_apply = true` is used.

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
   - Independent third-party audit of `internal/zk` R1CS circuits (`ShieldCircuit`, `UnshieldCircuit`, `ShieldedTransferCircuit`, `RollupTxStepCircuit`), MPC trusted setup ceremony, and pinned `verifying_key_sha3` artifacts before setting `[zk] enabled = true` in production (default remains fail-closed `zk.enabled = false`)
   - BFT consensus safety/liveness edge cases (`internal/consensus`), Sparse Merkle Trie edge cases (`internal/mpt`), WASM fuel instrumentation (`internal/vm/metering.go`), and keystore/HWM persistence (`internal/keystore`, `internal/consensus/signer.go`)
   - P2P GossipSub & direct stream anti-DoS/Sybil enforcement (`internal/p2p`, `internal/sync`)
   - Integration review of prototype modules (`internal/rollup`, `internal/oracle`, `internal/contracts/*`) if activated on-chain
2. **Independent Legal & Regulatory Review:**
   - Jurisdictional classification of **ONXC** and genesis allocations (`5M` Treasury / `3M` Liquidity / `2M` Staking Bootstrap)
   - Privacy / shielded-pool compliance requirements for validators, RPC operators, and exchanges
   - Open-source license compliance audit across `go.mod` / container base layers and terms of service for public RPC gateways
