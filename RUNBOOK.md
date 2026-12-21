# Operations Runbook: oenexa-node

## Service Overview

- **Service Name:** `oenexa-node`
- **Role:** Layer-1 Post-Quantum Sovereign Blockchain Node (ONXC)
- **Cryptography:** `ML-DSA-65` (FIPS 204), `ML-KEM-768` (FIPS 203), `SHA-3-256` (FIPS 202)
- **JSON-RPC / Rosetta Port:** `8545` (default bind `127.0.0.1:8545` in [`configs/mainnet.toml`](configs/mainnet.toml); configure explicit TLS proxy & `cors_origins` allowlist before public exposure)
- **P2P Port:** `8765` (TCP libp2p GossipSub & direct sync streams)
- **Prometheus Metrics Port:** `9090` (`GET /metrics`, `/healthz`, `/livez`; default loopback bind `127.0.0.1:9090`)

## Quick Diagnostic Commands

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

### Corrupt Store or Failed Upgrade Rollback

1. Stop `oenexa-node` (`systemctl stop oenexa-node` or `docker compose stop oenexa-node`).
2. Restore the previous verified binary or container tag.
3. Restore the latest known-good database snapshot:
   ```bash
   ./bin/oenexa-node db restore --datadir /var/lib/oenexa --from /var/backups/oenexa/latest
   ```
4. Start the node and confirm `GET /readyz` returns HTTP `200`.

For full procedures, see [`docs/OPERATOR_GUIDE.md`](docs/OPERATOR_GUIDE.md) and [`docs/TROUBLESHOOTING_AND_OPERATIONS_MANUAL.md`](docs/TROUBLESHOOTING_AND_OPERATIONS_MANUAL.md).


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
   - Bare-metal / DB restore: `oenexa-node db restore --datadir <dir> --from <backup>` (see [`docs/OPERATOR_GUIDE.md`](docs/OPERATOR_GUIDE.md)).
