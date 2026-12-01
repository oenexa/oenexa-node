# API Specification: oenexa-node

`oenexa-node` serves:

- **JSON-RPC 2.0:** `POST /` (`onxc_*`, `eth_*`, `net_*`, `web3_*`)
- **Coinbase Rosetta v1.4.14:** Data & Construction HTTP/JSON routes
- **Operational Probes:** `GET /healthz`, `GET /livez`, `GET /readyz`, `GET /api/status`
- **Prometheus Metrics (port `9090`):** `GET /metrics`, `GET /healthz`, `GET /livez`
- **Auth:** Optional `Authorization: Bearer <rpc.auth_token>` (`subtle.ConstantTimeCompare`)

Full method documentation is maintained in [`docs/API.md`](docs/API.md) and [`api/v1/openapi.json`](api/v1/openapi.json).
