# Operations Guide: oenexa-node

For the complete production operator handbook — covering clean builds, `config.toml`, `systemd`/Docker/Kubernetes deployment, keystores, LevelDB `db backup/restore/verify/reindex`, upgrades, rollback, and monitoring — see [`docs/OPERATOR_GUIDE.md`](docs/OPERATOR_GUIDE.md).

## Health & Metrics Endpoints

- **RPC Liveness (`8545`):** `GET /livez` -> `200 OK` (`alive`)
- **RPC Readiness (`8545`):** `GET /readyz` -> `200 OK` (`ready`) or `503 Service Unavailable`
- **RPC Legacy Health (`8545`):** `GET /healthz` -> `200 OK` (`ok`)
- **Prometheus Metrics (`9090`):** `GET /metrics` (Prometheus exposition format), `GET /healthz`, `GET /livez`
- **Status Telemetry (`8545`):** `GET /api/status` (requires Bearer auth when `rpc.auth_token` is set)
