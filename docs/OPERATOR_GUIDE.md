# OENEXA Node Operator Guide

This guide covers building `oenexa-node` and `oenexa-cli` from a clean checkout, configuration, running locally or in production, key management, backups, monitoring, upgrades, and rollback procedures.

---

## 1. Prerequisites & Clean-Checkout Build

- **Go:** `1.26.11` or newer (matching `go.mod`)
- **Pure-Go Builds (`CGO_ENABLED=0`):** Required binaries build statically with no C compiler required (`GOWORK=off` isolates the build if a parent `go.work` exists).

```bash
export GOWORK=off
go mod verify

CGO_ENABLED=0 go build -mod=readonly -ldflags="-s -w -buildid=" -trimpath -o bin/oenexa-node ./cmd/node
CGO_ENABLED=0 go build -mod=readonly -ldflags="-s -w -buildid=" -trimpath -o bin/oenexa-cli ./cmd/oenexa-cli
CGO_ENABLED=0 go build -mod=readonly -ldflags="-s -w -buildid=" -trimpath -o bin/healthcheck ./cmd/healthcheck
```

Windows PowerShell equivalent:

```powershell
$env:GOWORK = 'off'
$env:CGO_ENABLED = '0'
go build -mod=readonly -ldflags="-s -w -buildid=" -trimpath -o bin/oenexa-node.exe ./cmd/node
go build -mod=readonly -ldflags="-s -w -buildid=" -trimpath -o bin/oenexa-cli.exe ./cmd/oenexa-cli
go build -mod=readonly -ldflags="-s -w -buildid=" -trimpath -o bin/healthcheck.exe ./cmd/healthcheck
```

Equivalent `Makefile` targets: `make build`, `make build-cli`, `make build-healthcheck`, `make build-all`.

---

## 2. Configuration (`config.toml`)

See [`configs/local-dev.toml`](../configs/local-dev.toml), [`configs/docker-devnet.toml`](../configs/docker-devnet.toml), [`configs/testnet.toml`](../configs/testnet.toml), and [`configs/mainnet.toml`](../configs/mainnet.toml).

Key sections (`internal/config/config.go`):

- `[chain]`:
  - `network_id`: `1` (mainnet), `2` (testnet), `1337` (local/docker devnet). Enforced on transaction `ChainID`.
  - `validators`: list of validator hex addresses; non-empty validator sets with remote peers require `validator_public_keys` mapping each remote address to its `1952`-byte hex ML-DSA-65 public key.
- `[node]`:
  - `data_dir`: persistent chain/state/HWM directory (default `~/.onxc`).
  - `keystore_file`: keystore filename or path (default `keystore.json`).
  - `miner_enabled`: `true` for validator block production, `false` for non-validating observer full nodes.
  - `log_level`: structured `log/slog` JSON level (`"debug"`, `"info"`, `"warn"`, `"error"`).
- `[p2p]`:
  - `listen_addr`: defaults to `"0.0.0.0:8765"`. Using `"127.0.0.1:<port>"` restricts binding strictly to loopback and disables LAN mDNS broadcasts.
  - `bootstrap_peers`: libp2p multiaddresses (`/ip4/.../tcp/8765/p2p/<peerID>` or `/dns4/...`).
  - `max_peers`: peer connection target (`50` default).
- `[rpc]`:
  - `enabled`: HTTP JSON-RPC + Rosetta server toggle.
  - `listen_addr`: defaults to safe localhost `"127.0.0.1:8545"`. Place behind TLS reverse proxy before exposing externally.
  - `auth_token`: optional Bearer token (`Authorization: Bearer <token>`). Can also be overridden in production proxies; health endpoints `/healthz`, `/livez`, `/readyz` stay unauthenticated for probes.
  - `cors_origins`: strict origin allowlist; empty defaults to local origins (`http://localhost:3000`, `http://127.0.0.1:3000`) when unauthenticated or denies cross-origin requests when `auth_token` is enabled.
- `[metrics]`:
  - `enabled`, `listen_addr` (default `"0.0.0.0:9090"` exposing `/metrics`, `/healthz`, `/livez`).
- `[upgrade]`:
  - `release_url`: GitHub/release API endpoint (`""` disables remote polling).
  - `check_interval`: polling interval (`"1h"` default).
  - `auto_apply`: `false` by default (recommended in production unless `trusted_release_pubkeys` is configured).
  - `min_activation_delay`: blocks required after quorum (`86_400` default, ~48h at 2s/block).
  - `trusted_release_pubkeys`: list of hex ML-DSA-65 public keys required to verify `<DownloadURL>.sig` when `auto_apply = true`.

---

## 3. Running a Node

### Start & Stop

```bash
export ONXC_PASSWORD="<strong-keystore-passphrase>"
./bin/oenexa-node start --config configs/local-dev.toml --miner
```

Wait for startup flags:
- `--config <path>`: TOML configuration file
- `--datadir <dir>`: override data directory
- `--keystore <path>`: override keystore path
- `--miner`: enable validator block production
- `--rpc-listen <addr>`, `--p2p-listen <addr>`, `--metrics`, `--metrics-addr <addr>`, `--testnet`

Send `SIGINT` or `SIGTERM` for graceful shutdown. The node stops the JSON-RPC server (`Shutdown`), closes libp2p connections, waits for consensus/sync/metrics/block loops to finish, closes `wazero`, and flushes/closes LevelDB stores cleanly.

### Local Devnet Scripts

- Linux/macOS: `./scripts/run-local.sh --reset`
- Windows PowerShell: `.\scripts\run-local.ps1 -Reset`

---

## 4. Wallet & Key Management

Keep passphrases in environment variables (`ONXC_PASSWORD`, `ONXC_RPC_TOKEN`) rather than CLI `--password` arguments or committed files.

```bash
# Create an encrypted node keystore (Argon2id + AES-256-GCM, 0600 file perms)
ONXC_PASSWORD="<strong-passphrase>" ./bin/oenexa-node wallet new --datadir /var/lib/oenexa

# Display address and keystore path (never prints private key)
./bin/oenexa-node wallet show --datadir /var/lib/oenexa

# Derive / display ML-KEM-768 shielded receiving public key
ONXC_PASSWORD="<strong-passphrase>" ./bin/oenexa-node wallet kem-pubkey --datadir /var/lib/oenexa

# Generate an offline recoverable backup wallet with checksum & optional passphrase
ONXC_PASSWORD="<strong-passphrase>" ./bin/oenexa-cli keygen --backup --keystore wallet.json

# Restore deterministic wallet from backup phrase into an encrypted keystore
ONXC_PASSWORD="<new-strong-passphrase>" ./bin/oenexa-cli recover --phrase "<backup-phrase>" --keystore wallet-restored.json
```

Back up **both** `keystore.json` **and** `validator_hwm.json` (in `data_dir`). Re-starting a validator with a stale or missing `validator_hwm.json` risks double-signing if identical heights were previously signed; migrating a validator to new hardware requires cleanly stopping the old instance first and copying `validator_hwm.json`.

---

## 5. Storage Maintenance (`db` Subcommands)

Always stop the running node before performing offline database maintenance so LevelDB locks do not contend.

```bash
# Create a timestamped checksummed snapshot of blocks + state DBs
./bin/oenexa-node db backup --datadir /var/lib/oenexa --out /var/backups/oenexa/snap-2026-12-01

# Verify ONXBLK02 block integrity, parent links, and tx indexes
./bin/oenexa-node db verify --datadir /var/lib/oenexa

# Rebuild height and transaction/receipt indexes from stored blocks
./bin/oenexa-node db reindex --datadir /var/lib/oenexa

# Restore from verified backup (verifies backup manifest SHA-3-256 digests before swap)
./bin/oenexa-node db restore --datadir /var/lib/oenexa --from /var/backups/oenexa/snap-2026-12-01
```

---

## 6. Deployment Packaging (`systemd`, Docker, Kubernetes)

- **systemd:** Install `configs/oenexa-node.service` to `/etc/systemd/system/oenexa-node.service`, store `ONXC_PASSWORD` in `/etc/oenexa/environment` (`chmod 0600`), run under dedicated unprivileged user `oenexa`.
- **Docker:** `Dockerfile` builds a static `CGO_ENABLED=0` multi-stage scratch-compatible image with `oenexa-node`, `oenexa-cli`, and `healthcheck`. Never commit real `.env` secrets; copy `.env.example` to `.env` on the host only.
- **Kubernetes (`deploy/`):**
  - Base manifests live in `deploy/base/` (`deployment.yaml`, `service.yaml`, `kustomization.yaml`) with overlays in `deploy/overlays/{staging,production}/`.
  - Provide keystore passwords out-of-band before applying:
    ```bash
    kubectl -n oenexa-network create secret generic oenexa-secrets \
      --from-literal=ONXC_PASSWORD='<strong-passphrase>'
    ```
  - Health probes target `/livez` (liveness) and `/readyz` (readiness) on port `8545`.

---

## 7. Observability, Health Checks & Monitoring

- **Structured Logging:** `node.ConfigureLogging(cfg.Node.LogLevel)` configures `log/slog` JSON handlers on `stderr` at `debug`, `info`, `warn`, or `error`.
- **HTTP Health Probes:**
  - `GET /healthz`: `200 ok` on RPC (`:8545`) and metrics (`:9090`)
  - `GET /livez`: `200 alive` (process alive)
  - `GET /readyz`: `200 ready` once consensus engine (`Height() > 0`) and LevelDB stores are open; otherwise `503 not ready`
- **Prometheus Metrics (`:9090/metrics`):**
  - `onxc_chain_height`, `onxc_peer_count`, `onxc_mempool_size`, `onxc_blocks_produced_total`, `onxc_transactions_processed_total`, `onxc_fee_burned_nano_onxc_total`, `onxc_base_fee_nano_onxc`, `onxc_block_production_duration_seconds`, `onxc_rpc_requests_total`, `onxc_rpc_errors_total`, `onxc_consensus_round`, `onxc_latest_block_timestamp_seconds`.

---

## 8. Upgrade & Rollback Procedure

### Safe Upgrade Steps

1. Take an offline backup (`oenexa-node db backup --datadir <dir> --out <backup-dir>`) and confirm `db verify` passes.
2. Verify the new binary SHA-3-256 checksum (`.sha3sum`) and, if maintainer public keys are published, verify the detached `ML-DSA-65` `.sig` artifact before replacement.
3. For rolling binary upgrades, upgrade non-validator observers first, verify `/readyz` and chain height progression (`onxc_chainInfo`), then upgrade validators one by one while keeping `>= 2/3` voting power online.
4. Keep the previous binary (`oenexa-node.old` or previous container tag).

### Rollback Steps

1. Stop the upgraded `oenexa-node` process (`systemctl stop oenexa-node` or roll back Kubernetes/Docker tag).
2. Restore the previous verified binary or container image.
3. If an incompatible schema or corrupt write occurred, restore the pre-upgrade database backup using `oenexa-node db restore --datadir <dir> --from <backup-dir>`.
4. Restart the node and verify `/readyz`, `db verify`, and peer synchronization.

For additional host-specific deployment notes, see [`docs/SCALEWAY_DEPLOYMENT_GUIDE.md`](SCALEWAY_DEPLOYMENT_GUIDE.md) and [`docs/TROUBLESHOOTING_AND_OPERATIONS_MANUAL.md`](TROUBLESHOOTING_AND_OPERATIONS_MANUAL.md).
