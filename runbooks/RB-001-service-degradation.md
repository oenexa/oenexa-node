# RB-001: Mitigating Service Degradation on oenexa-node

## Symptoms

- Elevated HTTP `429` / `5xx` error rates or slow JSON-RPC responses on `:8545`.
- Failing Kubernetes `/readyz` (`503 not ready`) or `/livez` probes.
- Falling behind peers (`onxc_chain_height` flat while `onxc_peer_count` drops).

## Immediate Triage Steps

1. **Verify Pod or Service Status:**
   ```bash
   kubectl get pods -n oenexa-network -l app=oenexa-node
   ```
   Or for bare-metal `systemd`:
   ```bash
   systemctl status oenexa-node
   journalctl -u oenexa-node -n 100 --no-pager
   ```
2. **Inspect Probes & Metrics:**
   ```bash
   curl -fsS http://127.0.0.1:8545/livez
   curl -i http://127.0.0.1:8545/readyz
   curl -fsS http://127.0.0.1:9090/metrics | grep -E 'onxc_chain_height|onxc_peer_count|onxc_mempool_size'
   ```
3. **Inspect Resource Pressure & Logs:**
   ```bash
   kubectl top pods -n oenexa-network -l app=oenexa-node
   ```
4. **Restart or Roll Back Safely:**
   ```bash
   kubectl rollout restart deployment/oenexa-node -n oenexa-network
   ```
   If degradation began after an upgrade, stop the node, restore the previous binary and pre-upgrade database backup (`oenexa-node db restore --datadir <dir> --from <backup>`), and start again. See [`docs/OPERATOR_GUIDE.md`](../docs/OPERATOR_GUIDE.md).
