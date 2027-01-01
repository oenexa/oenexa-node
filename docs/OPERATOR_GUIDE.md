# `oenexa-node` Operator Guide (ONX Chain / OENEXA)

This guide covers building `oenexa-node` and `oenexa-cli` for **ONX Chain** from a clean checkout, configuration across **ONX Network**, running locally or in production, key management, backups, snapshot sync, pruning, monitoring, upgrades, and rollback procedures.

---

## 1. Prerequisites & Clean-Checkout Build

- **Go:** `1.27.5` or newer (matching `go.mod`)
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

See [`configs/local-dev.toml`](../configs/local-dev.toml), [`configs/docker-devnet.toml`](../configs/docker-devnet.toml), [`configs/testnet.toml`](../configs/testnet.toml), [`configs/docker-testnet.toml`](../configs/docker-testnet.toml), [`deploy/k8s/testnet-config.toml`](../deploy/k8s/testnet-config.toml), and [`configs/mainnet.toml`](../configs/mainnet.toml).

Testnet configurations (`network_id = 2`) are strictly isolated from production mainnet by `oenexa-node config validate` (distinct `data_dir`, isolated `/oenexa-testnet` DHT prefix, non-colliding ports `18545/18765/19090`, bounded `max_peers <= 50`, `pruned` storage with `retain_blocks > 0`, and `auto_apply = false`), plus container CPU/RAM/PID limits in [`docker-compose.testnet.yml`](../docker-compose.testnet.yml) and `ResourceQuota`/`LimitRange`/`NetworkPolicy` isolation in [`deploy/k8s/testnet.yaml`](../deploy/k8s/testnet.yaml).

Key sections (`internal/config/config.go`):

- `[chain]`:
  - `network_id`: `1` (mainnet), `2` (testnet), `1337` (local/docker devnet). Enforced on transaction `ChainID`.
  - Network 1 requires `genesis_manifest`, `genesis_digest` and `genesis_signers`. Follow the [ceremony guide](MAINNET_GENESIS.md). A successful configuration parse alone does not verify approvals. Never reuse unsigned network 1 databases.
  - For other networks, `validators`: list of validator hex addresses; non-empty validator sets with remote peers require `validator_public_keys` mapping each remote address to its `1952`-byte hex ML-DSA-65 public key.
- `[node]`:
  - `data_dir`: persistent chain/state/HWM directory (default `~/.onxc`).
  - `keystore_file`: keystore filename or path (default `keystore.json`).
  - `miner_enabled`: `true` for validator block production, `false` for non-validating observer full nodes.
  - `log_level`: structured `log/slog` JSON level (`"debug"`, `"info"`, `"warn"`, `"error"`).
- `[p2p]`:
  - `listen_addr`: defaults to `"0.0.0.0:8765"`. Using `"127.0.0.1:<port>"` restricts binding strictly to loopback and disables LAN mDNS broadcasts.
  - `external_addr`: optional public IP, `host:port`, or multiaddr advertised via libp2p `AddrsFactory` on public nodes.
  - `enable_nat`: enables UPnP `NATPortMap`, `EnableNATService`, and hole punching on non-loopback nodes.
  - `static_relays`: optional relay peer multiaddrs (`/ip4/.../tcp/.../p2p/<peerID>`) for AutoRelay behind symmetric NATs.
  - `bootstrap_peers`: libp2p multiaddresses (`/ip4/.../tcp/8765/p2p/<peerID>` or `/dns4/...`).
  - `enable_dht`, `dht_mode`, `dht_protocol_prefix`, `dht_rendezvous`: optional ONX Network Kademlia XOR DHT routing (`enable_dht = false` default; `dht_mode` in `"auto"|"server"|"client"|"auto_server"`, protocol prefix `"/oenexa"` serving `<prefix>/dht/1.0.0`, chain-scoped rendezvous).
  - `max_peers`: peer connection target (`25` default).
- `[storage]`:
  - `blocks_dir`, `state_dir`: LevelDB directories (default `"blocks"`, `"state"`).
  - `pruning_mode`: `"archive"` (default, retains full history) or `"pruned"` (deletes historical block bodies/tx indexes beyond `retain_blocks` while preserving height `0` genesis). Also invokable offline via `oenexa-node db prune --retain <blocks>`.
  - `retain_blocks`: number of recent blocks preserved in `"pruned"` mode (`10_000` default).
  - `fast_sync_min_gap`: minimum block height lag from genesis allowing verified state-snapshot catch-up over `/oenexa/snapshot/1.0.0` (`256` default).
- `[rpc]`:
  - `enabled`: HTTP/HTTPS JSON-RPC + Rosetta server toggle.
  - `listen_addr`: defaults to safe localhost `"127.0.0.1:8545"`. Place behind TLS reverse proxy or configure `tls_cert_file` / `tls_key_file` for native TLS 1.3.
  - `auth_token`: optional Bearer token (`Authorization: Bearer <token>`). Check [probe compatibility](NODE_CHANGE_GUIDE.md) before upgrading. Health endpoints `/healthz`, `/livez`, `/readyz` stay unauthenticated for probes.
  - `admin_token` / `admin_methods`: optional separate Bearer token protecting administrative diagnostics (`onxc_getQuantumSecurityReport`, `onxc_getConsensusStatus`, or custom allowlists).
  - `tls_cert_file` / `tls_key_file`: optional PEM certificate and key paths for native TLS 1.3 serving.
  - `cors_origins`: strict origin allowlist; empty defaults to local origins (`http://localhost:3000`, `http://127.0.0.1:3000`, `http://localhost:5173`, `http://127.0.0.1:5173`) when unauthenticated or denies cross-origin requests when `auth_token` is enabled.
- `[kms]`:
  - `enabled`, `endpoint`, `key_uri`, `auth_token`, `tls_ca_cert`, `tls_cert`, `tls_key`, `timeout`: optional HTTPS/mTLS Cloud KMS / HSM validator signing (`OpenPersistentKMSSigner` with disk-persisted `validator_hwm.json` guard).
- `[zk]`:
  - `enabled`: toggles the Groth16 BN254 shielded circuit verifier (`false` fail-closed default -> `ErrShieldedPoolDisabled`).
  - `verifying_key_dir`: directory containing `shield.vk`, `unshield.vk`, and `transfer.vk` (required when `enabled = true`).
  - `verifying_key_sha3`: optional lowercase `64`-char SHA-3-256 pin computed over the canonical `.vk` bundle; node startup fails closed on any mismatch.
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

# Generate NON-PRODUCTION devnet Groth16 proving/verifying keys (not for mainnet)
./bin/oenexa-node zk setup-dev --out /var/lib/oenexa/zk-keys

# Verify VerifyingKey integrity and print canonical SHA-3-256 fingerprint pin
./bin/oenexa-node zk verify-keys --dir /var/lib/oenexa/zk-keys

# Execute ZK Groth16 shield and unshield over JSON-RPC (fetches onxc_getShieldedWitness)
ONXC_PASSWORD="<strong-passphrase>" ./bin/oenexa-node wallet shield --zk-dir /var/lib/oenexa/zk-keys --amount 1000000000
ONXC_PASSWORD="<strong-passphrase>" ./bin/oenexa-node wallet unshield --zk-dir /var/lib/oenexa/zk-keys --rho 0x<rho> --rcm 0x<rcm> --to 0x<recipient> --amount 1000000000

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

## Deployment Models & Continuous Delivery

- **Docker Compose:** [`docker-compose.yml`](../docker-compose.yml) (local/devnet standalone + optional monitoring) and [`docker-compose.prod.yml`](../docker-compose.prod.yml) (hardened production stack with Caddy TLS, Prometheus, Grafana).
- **Kubernetes (`deploy/`):** Base manifests ([`deploy/base/kustomization.yaml`](../deploy/base/kustomization.yaml)), staging ([`deploy/overlays/staging/kustomization.yaml`](../deploy/overlays/staging/kustomization.yaml)), and production ([`deploy/overlays/production/kustomization.yaml`](../deploy/overlays/production/kustomization.yaml)).
- **Bare-Metal `systemd` / Scaleway Cloud:** [`configs/oenexa-node.service`](../configs/oenexa-node.service), [`scaleway-cloud-init.yaml`](../scaleway-cloud-init.yaml), [`scaleway-deploy.sh`](../scaleway-deploy.sh) (details in [`SCALEWAY_DEPLOYMENT_GUIDE.md`](SCALEWAY_DEPLOYMENT_GUIDE.md)).
- **CI/CD:** Pushes to `main` run [`.github/workflows/ci.yml`](../.github/workflows/ci.yml) (`CGO_ENABLED=0` static build, `go vet`, `golangci-lint`, `gosec`, `govulncheck`, `go test -race`, fuzz smoke, SRP `< 385`-line check) and publish multi-arch `ghcr.io/oenexa/oenexa-node` images from [`Dockerfile`](../Dockerfile).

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
