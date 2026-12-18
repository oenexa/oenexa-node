# OENEXA Node (`oenexa-node`) — Upgrade Status & Verification Summary

- **Branch:** `feat/ui-core-upgrade` (created from `main` @ `fd19e1c`; untracked `Oenexa Upgrade Prompt.md` preserved intentionally outside git)
- **Verification Date:** 2026-12-18
- **Environment:** `windows/amd64`, `go1.27.5`, `CGO_ENABLED=0`, `GOWORK=off`, `GOSUMDB=sum.golang.org` (`gcc` not installed on this host)

---

## 1. Completed Engineering Work (`feat/ui-core-upgrade`)

1. **`682a19d` — `fix(core): cross-platform wasm stub, persistent supply sum, staking/burn RPCs, rosetta peer IDs`**
   - Added `cmd/onx-wallet-wasm/main_stub.go` (`//go:build !(js && wasm)`) so `go build -mod=readonly -trimpath ./...` succeeds on host OS targets while preserving `GOOS=js GOARCH=wasm` compilation.
   - Implemented `IterPrefix` across `internal/mpt/mpt_proof_backend.go` (`mapBackend`), `internal/storage/statestore.go` (`levelDBBackend`), and `internal/state/statedb_commit.go` (`readOnlyOverlayBackend`), updating `StateDB.TotalTransparentSupply()` and `StateDB.TotalSupply()` (`internal/state/statedb_snapshot.go`) to aggregate committed persistent accounts as well as dirty mutations (regression tested across LevelDB restart in `internal/storage/storage_hardening_test.go`).
   - Added `height > 0` underflow guard in `internal/rpc/api_chain.go`, aligned `onxc_getStakingInfo` `unbonding_period_blocks` with `consensus.DefaultUnbondingDelayBlocks` (`100`), and tracked `cumulativeBurnedFees` for `onxc_getCirculatingSupply`, `onxc_getTotalSupply`, and `onxc_getTokenomics` (`internal/rpc/api.go`, `internal/rpc/api_exec_state.go`, `internal/rpc/rpc_hardening_test.go`).
   - Exposed real sorted libp2p peer IDs via `PeerIDs()` in `internal/p2p/node.go` and `SetPeerIDsFn` in `internal/rosetta/{handler.go,data_network.go}`, wired in `internal/rpc/server.go` and `internal/node/init_network.go` (tested in `internal/rosetta/rosetta_test.go`).

2. **`7676295` — `chore(hardening): secure mainnet defaults, Prometheus rules, Caddy headers, API/ZK docs, and ADRs`**
   - Hardened `configs/mainnet.toml` defaults (`listen_addr = "127.0.0.1:8545"`, `cors_origins = []`, loopback metrics, libp2p `/dns4/.../p2p/...` multiaddr documentation) and included Vite dev origins (`http://localhost:5173`, `http://127.0.0.1:5173`) alongside `:3000` in unauthenticated defaults (`internal/config/config.go`, `internal/node/init_network.go`, `docs/OPERATOR_GUIDE.md`).
   - Fixed `monitoring/prometheus/rules.yaml` (`HighRPCErrorRate` querying real `onxc_rpc_errors_total` metric) and aligned `Caddyfile` security headers (`Permissions-Policy`, `Cross-Origin-Opener-Policy`, `X-Permitted-Cross-Domain-Policies`).
   - Clarified CoinGecko live-feed / fail-closed documentation in `internal/oracle/node.go`, reconciled `docs/API.md`, `docs/ZK_CIRCUIT_AUDIT_SPEC.md`, and `docs/RELEASE_CHECKLIST.md`, synchronized `README.md`, `ARCHITECTURE.md`, `OPERATIONS.md`, `RUNBOOK.md`, `SECURITY.md`, and `CHANGELOG.md`, and added architecture decision records in `docs/adr/0001-pqc-signatures-and-consensus.md`, `docs/adr/0002-persistent-supply-accounting-and-turnstile.md`, and `docs/adr/0003-zk-shielded-fail-closed-until-audit.md`.

---

## 2. Final Verification Results

| Check | Command / Scope | Observed Result |
|:---|:---|:---|
| Cross-platform Go build | `GOWORK=off CGO_ENABLED=0 go build -mod=readonly -trimpath ./...` | **PASS** |
| WASM wallet build | `GOWORK=off GOOS=js GOARCH=wasm go build -mod=readonly -trimpath ./cmd/onx-wallet-wasm` | **PASS** |
| Static analysis (`go vet`) | `GOWORK=off CGO_ENABLED=0 go vet -mod=readonly ./...` | **PASS** |
| Linter (`golangci-lint`) | `GOWORK=off CGO_ENABLED=0 golangci-lint run ./...` | **PASS** (`0 issues`) |
| SAST (`gosec`) | `GOWORK=off CGO_ENABLED=0 gosec -exclude-dir=deploy/extractions ./...` | **PASS** (`166` files, `34,297` lines, `85` `#nosec`, `0` issues) |
| Vulnerability scan | `GOWORK=off CGO_ENABLED=0 govulncheck ./...` | **PASS** (`No vulnerabilities found`) |
| Full Go test suite | `GOWORK=off CGO_ENABLED=0 GOSUMDB=sum.golang.org go test -mod=readonly -count=1 -p 4 -timeout=6m ./...` | **PASS** (all 34 packages with tests passed; `scripts` and `scripts/verify_storage` `[no test files]`) |
| Identity submodule | `cd deploy/extractions/oenexa-identity && go build / go vet / go test -mod=readonly -count=1 ./...` | **PASS** (`1.287s`) |
| `< 385`-line SRP gate | `git ls-files '*.go'` excluding `deploy/extractions/*` | **PASS** (`0` files `>= 385` lines) |
| ZK circuit audit & signed release dry-run | `oenexa-node zk audit` + `./scripts/build-release.sh` dry-run verified at `7676295` | **PASS** (`4` circuits `3041/5353/6019/110970` constraints, `3/3` probes, `report_sha3: 3904bc10...`, bit-for-bit SHA-3-256 `af0c5220...`, ML-DSA-65 verified in `%TEMP%`) |
| Live local devnet smoke test | Ephemeral single-node `oenexa-node` (`127.0.0.1:18545`, `network_id=1337`, `ONXC_PASSWORD` in `%TEMP%`, metrics `127.0.0.1:19090`) | **PASS** (`height=2`, `onxc_getStakingInfo` `unbonding_period_blocks=100`, `onxc_getCirculatingSupply` & `onxc_getTotalSupply` `10000090 ONXC`, Rosetta `/network/status`, Prometheus `onxc_rpc_requests_total`) |

---

## 3. Remaining External / Host-Specific Items

- **Go Race Detector (`-race`):** Not run on this Windows host because `gcc` (`CGO_ENABLED=1`) is unavailable locally; enforced on `ubuntu-latest` in `.github/workflows/ci.yml`.
- **Pre-Mainnet ZK Circuit Activation Gate:** `[zk] enabled = false` remains strictly fail-closed in production until an independent third-party cryptographic audit of `internal/zk` R1CS circuits completes and a verifiable public multi-party trusted setup ceremony produces a signed `ceremony_manifest.json` (`require_audit_manifest = true`).
- **Git Push / Tag / VPS Deployment:** Withheld intentionally until explicit user approval.
