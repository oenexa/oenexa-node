# Operations Guide: oenexa-node

For the complete production operator handbook — covering clean builds, `config.toml`, `systemd`/Docker/Kubernetes deployment, keystores, LevelDB `db backup/restore/verify/reindex`, upgrades, rollback, and monitoring — see [`docs/OPERATOR_GUIDE.md`](docs/OPERATOR_GUIDE.md).

## Health & Metrics Endpoints

- **RPC Liveness (`8545`):** `GET /livez` -> `200 OK` (`alive`)
- **RPC Readiness (`8545`):** `GET /readyz` -> `200 OK` (`ready`) or `503 Service Unavailable`
- **RPC Legacy Health (`8545`):** `GET /healthz` -> `200 OK` (`ok`)
- **Prometheus Metrics (`9090`):** `GET /metrics` (Prometheus exposition format — exposes `onxc_rpc_requests_total`, `onxc_rpc_errors_total`, block/fee/mempool gauges referenced by [`monitoring/prometheus/rules.yaml`](monitoring/prometheus/rules.yaml)), `GET /healthz`, `GET /livez`
- **Status Telemetry (`8545`):** `GET /api/status` (requires Bearer auth when `rpc.auth_token` is set; [`configs/mainnet.toml`](configs/mainnet.toml) defaults to loopback `127.0.0.1:8545` and strict `cors_origins = []`)
