# OENEXA Node: Engineering, Operations & Troubleshooting Manual

## Executive Summary
This document provides an exhaustive, developer-ready and AI-agent-ready guide to the architecture, upgrade lifecycle, operational procedures, and incident remediation protocols for **`oenexa-node`** (the sovereign Layer-1 Post-Quantum blockchain node) within the Oenexa decentralized ecosystem.

---

## 1. Methodology: How the Node Was Updated

```mermaid
flowchart TD
    A["1. Code & Pipeline Audit"] --> B["2. Zero-Mock Test & Race Verification"]
    B --> C["3. Standalone Compose & Kustomize Standardization"]
    C --> D["4. CI/CD Pipeline Harmonization (ci.yml on ubuntu-latest)"]
    D --> E["5. Origin Synchronization (github.com/oenexa/oenexa-node)"]
    E --> F["6. Security Scanning (gosec + govulncheck + golangci-lint)"]
    F --> G["7. Docker Layer Build & Static Binary Compilation (CGO_ENABLED=0)"]
    G --> H["8. Rolling / Zero-Downtime Container Rollout"]
    H --> I["9. Live Consensus & Readiness Verification (/readyz + Metrics)"]
```

### Step-by-Step Technical Execution

1. **Audit & Codebase Inspection:**
   - Verified Go `1.27.4` module boundaries (`github.com/oenexa/oenexa`), workspace isolation (`GOWORK=off`), dependencies (Cloudflare CIRCL `ML-DSA-65`/`ML-KEM-768`, `go-libp2p`, `goleveldb`, `wazero` WASM runtime), and standalone submodule (`deploy/extractions/oenexa-identity`).
   - Harmonized GitHub Actions into [`.github/workflows/ci.yml`](../.github/workflows/ci.yml) on `ubuntu-latest` for public CI runs (`quality-and-tests`, `build-and-push`, and gated optional `deploy`).

2. **Zero-Mock Test & Quality Gate:**
   - Executed `go test -mod=readonly -count=1 ./...` and CI `CGO_ENABLED=1 go test -mod=readonly -race ./...` covering:
     - Healthcheck client security guards and URL sanitization
     - Post-Quantum `ML-DSA-65` / `ML-KEM-768` transaction signing and verification
     - Dual-Pool Shielded Engine (commitments, nullifiers, fail-closed verifier, double-spend prevention)
     - BFT Consensus Engine, validator quorum, HWM signing persistence, and slashing for equivocation
     - `wazero` WebAssembly VM execution, deterministic fuel metering, and sandbox isolation
     - BDD feature test suite, cluster tests, soak tests, and 6 fuzz smoke targets
   - Zero mock production stubs; real domain types, LevelDB temp stores, and loopback test servers verified.

3. **Standalone Container & Network Configuration:**
   - Kept `docker-compose.yml` 100% standalone (`oenexa-node` builds locally with `driver: bridge` networking; optional profiles for monitoring/explorer).
   - Configured `docker-compose.prod.yml` to deploy `ghcr.io/oenexa/oenexa-node:latest` alongside Caddy TLS edge routing, Prometheus, and Grafana.

4. **CI/CD Harmonization:**
   - Configured [`.github/workflows/ci.yml`](../.github/workflows/ci.yml) on `ubuntu-latest` enforcing `GOWORK=off`, static `CGO_ENABLED=0` builds, `< 385`-line SRP file checks, secret checks, `go vet`, `golangci-lint`, `gosec`, `govulncheck`, race-detector tests, fuzz smoke tests, and multi-arch GHCR image pushes on `main`.
   - Gated automated remote SSH deployments behind explicit repository config (`vars.ENABLE_VPS_DEPLOY == 'true'` and `secrets.SERVER_SSH_KEY`).

5. **Canonical Git Remote:**
   - Canonical GitHub remote: `git@github.com:oenexa/oenexa-node.git` (`https://github.com/oenexa/oenexa-node`).

6. **Container Rollout & Verification:**
   - Multi-stage `scratch` image runs as non-root UID `65532`, loads config + keystore, restores LevelDB chain state, and exposes `/livez`, `/readyz`, `/healthz`, JSON-RPC `:8545`, P2P `:8765`, and Prometheus metrics `:9090`.

---

## 2. Comprehensive Troubleshooting Guide: How to Solve Issues

---

### Issue 1: Node Reports `(unhealthy)` or Connection Refused during Startup

> [!NOTE]
> **Symptom:**
> `docker ps` shows `STATUS: Up 30 seconds (unhealthy)`, or `curl http://127.0.0.1:8545` returns `connect: connection refused`.

#### Root Cause Analysis (RCA)
`oenexa-node` uses LevelDB for persistent chain storage. On startup, `loadChain(genesis, tip)` reads stored blocks from disk to populate the active state in memory. When the blockchain has accumulated over 600,000 blocks, this sequential disk read takes between 15 to 30 seconds. During this window, the HTTP JSON-RPC server is not yet listening. If the healthcheck interval is too aggressive or `start_period` is too short, Docker flags the container as unhealthy prematurely.

#### Resolution Workflow
1. Check the live container logs to confirm the node is actively loading state rather than crashed:
   ```bash
   docker logs --tail 30 oenexa-node
   ```
2. Inspect the Docker healthcheck status:
   ```bash
   docker inspect --format='{{range .State.Health.Log}}{{.Output}}{{end}}' oenexa-node
   ```
3. Allow the startup sequence 30–45 seconds to finish. Once loaded, block proposal and JSON-RPC start automatically.
4. Ensure `docker-compose.prod.yml` has adequate `start_period`:
   ```yaml
   healthcheck:
     test: ["CMD", "/healthcheck"]
     interval: 15s
     timeout: 5s
     retries: 3
     start_period: 30s
   ```

---

### Issue 2: JSON-RPC Returns `Method not found` (Code `-32601`)

> [!WARNING]
> **Symptom:**
> Calling `curl -X POST http://127.0.0.1:8545 -d '{"method":"onxc_blockNumber",...}'` returns:
> `{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"method \"onxc_blockNumber\" not found"}}`

#### Root Cause Analysis (RCA)
Developers accustomed to Ethereum JSON-RPC sometimes guess `onxc_blockNumber` for block height. While `oenexa-node` supports common EVM aliases (`eth_blockNumber`, `eth_getBalance`, `eth_getBlockByNumber`, `eth_sendRawTransaction`), canonical OENEXA methods use `onxc_blockHeight` and `onxc_blockByHeight`. See [`docs/API.md`](API.md) and [`api/v1/openapi.json`](../api/v1/openapi.json).

#### Authoritative Method Reference Table
| Method Alias / Query | Authoritative Oenexa L1 Method | Description |
| :--- | :--- | :--- |
| `eth_blockNumber` | `onxc_blockHeight` | Current canonical chain block height (`uint64`) |
| `eth_getBalance` | `onxc_getBalance` | Account balance (`balance_nano_onxc` & `balance_onxc`) |
| `eth_getBlockByNumber` | `onxc_blockByHeight` | Retrieve block header & transactions by height |
| `eth_getBlockByHash` | `onxc_blockByHash` | Retrieve block header & transactions by 32-byte hash |
| `eth_sendRawTransaction` | `onxc_sendRawTransaction` | Broadcast Gob-encoded signed transaction |
| Chain Telemetry | `onxc_chainInfo` | Chain ID, height, tip hash, peers, mempool, validators |

#### Resolution Workflow
Run the correct method call:
```bash
curl -s -X POST http://127.0.0.1:8545 \
  -H "Content-Type: application/json" \
  -d '{"jsonrpc":"2.0","method":"onxc_blockHeight","params":[],"id":1}'
```

---

### Issue 3: Git Bare Repository Clones Fail with "Nonexistent Ref" or "Master has no commits"

> [!NOTE]
> **Symptom:**
> On the VPS, running `git status` or `git pull` in a repository checked out from a bare repository returns:
> `fatal: your current branch 'master' does not have any commits yet`
> or `warning: remote HEAD refers to nonexistent ref`.

#### Root Cause Analysis (RCA)
Older versions of Git initialize bare repositories with the default branch set to `refs/heads/master`. When modern client repositories push to `main`, the bare repository receives the branch, but its internal `HEAD` symlink remains pointed at the empty `master` ref.

#### Resolution Workflow
On the server, point `HEAD` to `refs/heads/main`:
```bash
cd /opt/oenexa/repos/<repo-name>.git
git symbolic-ref HEAD refs/heads/main
```

---

### Issue 4: Docker Network Collisions with `oenexa-net`

> [!WARNING]
> **Symptom:**
> Running `docker compose up` returns:
> `network oenexa-net was found but has different configuration` or `cannot create network oenexa-net: already exists`.

#### Root Cause Analysis (RCA)
If one Compose file declares `oenexa-net` with `driver: bridge` and another does the same without referencing the existing network, Docker Compose tries to create conflicting network subnets.

#### Resolution Workflow
Use bridge networking (`driver: bridge`) for standalone single-repo deployments (`docker-compose.yml` / `docker-compose.prod.yml`), or attach containers to a pre-created shared network only when integrating into a multi-service host proxy stack:
```bash
docker network create oenexa-net || true
```

---

### Issue 5: LevelDB Lock Contention During Offline Maintenance

> [!IMPORTANT]
> **Symptom:**
> Running `oenexa-node db backup` / `db verify` / `db reindex` fails with `resource temporarily unavailable` or LevelDB `LOCK` contention.

#### Root Cause Analysis (RCA)
LevelDB holds an exclusive filesystem lock on `<datadir>/blocks` and `<datadir>/state` while the node daemon is running.

#### Resolution Workflow
Stop the running node process (`systemctl stop oenexa-node` or `docker compose stop oenexa-node`) before running offline `oenexa-node db` maintenance commands, then restart once verification finishes.

---

### Issue 6: Shielded Transaction Rejected (`ErrShieldedPoolDisabled`)

> [!NOTE]
> **Symptom:**
> Submitting `TxUnshield` or `TxShieldedTransfer` returns `shielded pool disabled`.

#### Root Cause Analysis (RCA)
`StateDB` fails closed when no production zero-knowledge circuit verifier has been attached via `SetShieldedVerifier`.

#### Resolution Workflow
Verify turnstile telemetry via `onxc_getTurnstileStatus` and `onxc_getQuantumSecurityReport`, and attach a vetted `ShieldedVerifier` only when an audited ZK proof verifier is deployed.

---

## 3. Standard Developer Verification Checklist

Every developer and AI agent modifying `oenexa-node` must complete this verification checklist before landing commits:

- [ ] **Toolchain & Tests:** Run with `GOWORK=off`: `go build -mod=readonly ./...`, `go vet -mod=readonly ./...`, `golangci-lint run ./...`, `gosec -exclude-dir=deploy/extractions ./...`, `govulncheck ./...`, `go test -mod=readonly -count=1 ./...` (plus `-race` on CGO-enabled Linux/CI).
- [ ] **SRP Line Count (`< 385`):** All `.go` source and test files must remain strictly under `385` lines.
- [ ] **Clean Root & Secrets:** Zero `.env` / private keys / hardcoded passwords or cross-repo relative paths (`../oenexa-*`).
- [ ] **Multi-stage Dockerfile:** Keep builder dependencies separated from the production runtime image (`scratch`).
- [ ] **Zero-Downtime / Safe Rollout:** Verify `/livez`, `/readyz`, and `onxc_chainInfo` / `onxc_blockHeight` progression after restart or rollout.
