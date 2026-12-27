# Operations Runbook: oenexa-node

## Service Overview

- **Service Name:** `oenexa-node`
- **Role:** Layer-1 Post-Quantum Sovereign Blockchain Node (ONXC)
- **Cryptography:** `ML-DSA-65` (FIPS 204), `ML-KEM-768` (FIPS 203), `SHA-3-256` (FIPS 202)
- **JSON-RPC / Rosetta Port:** `8545` (default bind `127.0.0.1:8545` in [`configs/mainnet.toml`](../configs/mainnet.toml); configure explicit TLS proxy & `cors_origins` allowlist before public exposure)
- **P2P Port:** `8765` (TCP libp2p GossipSub & direct sync streams)
- **Prometheus Metrics Port:** `9090` (`GET /metrics`, `/healthz`, `/livez`; default loopback bind `127.0.0.1:9090`)

## Quick Diagnostic Commands

### 0. Pre-Flight Configuration Validation

```bash
./bin/oenexa-node config validate --config configs/mainnet.toml
```
Validates `chain.network_id`, libp2p `/p2p/<PeerID>` multiaddr syntax on `bootstrap_peers` / `static_relays`, TLS cert/key pairing, pruning mode, and the mainnet fail-closed `[zk]` audit manifest gate before starting the node.

### 1. Health & Readiness Probes

```bash
curl -fsS http://127.0.0.1:8545/livez
curl -fsS http://127.0.0.1:8545/readyz
curl -fsS http://127.0.0.1:9090/metrics | grep '^onxc_'
```

### 2. Live JSON-RPC Diagnostics

```bash
# Query current chain info (add -H "Authorization: Bearer ${ONXC_RPC_TOKEN}" if auth_token is configured)
curl -s -X POST http://127.0.0.1:8545 \
  -H "Content-Type: application/json" \
  -d '{"jsonrpc":"2.0","method":"onxc_chainInfo","params":[],"id":1}'

# Query current block height
curl -s -X POST http://127.0.0.1:8545 \
  -H "Content-Type: application/json" \
  -d '{"jsonrpc":"2.0","method":"onxc_blockHeight","params":[],"id":2}'
```

## Incident Remediation Procedures

### Stalled Sync or Lagging Height

1. Verify P2P TCP connectivity on port `8765` and confirm `peer_count > 0` in `onxc_chainInfo`.
2. Stop the node cleanly (`SIGTERM`) and verify database integrity:
   ```bash
   ./bin/oenexa-node db verify --datadir /var/lib/oenexa
   ```
3. If indexes are inconsistent, rebuild them offline:
   ```bash
   ./bin/oenexa-node db reindex --datadir /var/lib/oenexa
   ```

### Corrupt Store, Validator Replacement, or Failed Upgrade Rollback (Anti-Slashing DR)

> **CRITICAL (Validator Anti-Slashing):** Never restart a validator on a restored or replacement host without preserving `validator_hwm.json` at or above the highest previously signed block height.

1. Stop `oenexa-node` (`systemctl stop oenexa-node` or `docker compose stop oenexa-node`) and confirm no duplicate validator process is running on the old host.
2. Restore the previous verified binary or container tag.
3. Restore the latest checksummed database snapshot (verifies SHA-3-256 checksums of **both** `blocks.backup` and `state.backup` before mutating either DB directory, restores `validator_hwm.json.backup` if no local HWM exists, and advances the HWM floor strictly past the restored tip height `tip + 1` via `consensus.EnsureHWMFloor`):
   ```bash
   ./bin/oenexa-node db restore --datadir /var/lib/oenexa --from /var/backups/oenexa/latest
   ./bin/oenexa-node db verify --datadir /var/lib/oenexa
   ```
4. If the old validator had signed heights higher than the backup tip, copy the latest `validator_hwm.json` from the old host (or manually confirm the network height has passed) before starting the validator.
5. Start the node and confirm `GET /readyz` returns HTTP `200` and `onxc_chain_height` advances cleanly.

For full procedures, see [`docs/OPERATOR_GUIDE.md`](OPERATOR_GUIDE.md) and [`docs/TROUBLESHOOTING_AND_OPERATIONS_MANUAL.md`](TROUBLESHOOTING_AND_OPERATIONS_MANUAL.md).


## Service Degradation Triage (`RB-001`)
**Symptoms:** Elevated HTTP `429`/`5xx` on `:8545`, failing `/readyz` (`503`) or `/livez`, or flat `onxc_chain_height` while `onxc_peer_count` drops.

1. **Inspect Service / Container Status:**
   ```bash
   docker ps --filter name=oenexa-node && docker logs oenexa-node --tail=100
   # Or bare-metal systemd:
   systemctl status oenexa-node && journalctl -u oenexa-node -n 100 --no-pager
   ```
2. **Verify Probes & Metrics:**
   ```bash
   curl -fsS http://127.0.0.1:8545/livez
   curl -i http://127.0.0.1:8545/readyz
   curl -fsS http://127.0.0.1:9090/metrics | grep -E 'onxc_chain_height|onxc_peer_count|onxc_mempool_size'
   ```
3. **Restart or Roll Back Safely:**
   - Kubernetes: `kubectl rollout restart deployment/oenexa-node -n oenexa-network`
   - Bare-metal / DB restore: `oenexa-node db restore --datadir <dir> --from <backup>` (see [`docs/OPERATOR_GUIDE.md`](OPERATOR_GUIDE.md)).
