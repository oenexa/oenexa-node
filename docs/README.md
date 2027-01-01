# `oenexa-node` Documentation Index

Engineering, protocol, operator, security, and audit documentation for **ONX Chain** (`oenexa-node`) arranged by domain:

[Mainnet genesis ceremony](MAINNET_GENESIS.md) covers manifest assembly, approvals, reserve proofs and incompatible storage.

[ONXC public launch plan](ONXC_PUBLIC_LAUNCH_PLAN.md) records the current decision, genesis blocker, testnet criteria and separate approvals for mainnet and market access.

[Node change and release guide](NODE_CHANGE_GUIDE.md) covers RPC contracts, probe checks, testing, canary rollout and rollback.

## Protocol, API & Benchmarks
- [`PROTOCOL.md`](./PROTOCOL.md) — Chain parameters, cryptography, block/tx lifecycle, consensus & state machine
- [`API.md`](./API.md) — JSON-RPC 2.0, Rosetta v1.4.14, WebSocket/SSE streaming & health probes
- [`BENCHMARKS.md`](./BENCHMARKS.md) — Policy Sec. 21 reproducible cluster, storage, and sync benchmark suites

## Operations & Deployment
- [`OPERATOR_GUIDE.md`](./OPERATOR_GUIDE.md) — Build, `config.toml`, wallet/keystore lifecycle, `db` maintenance, upgrades
- [`SCALEWAY_DEPLOYMENT_GUIDE.md`](./SCALEWAY_DEPLOYMENT_GUIDE.md) — Cloud-init, Terraform, firewall & `oenexa-ctl` deployment
- [`TROUBLESHOOTING_AND_OPERATIONS_MANUAL.md`](./TROUBLESHOOTING_AND_OPERATIONS_MANUAL.md) — Diagnostics, failure recovery & operator runbooks
- [`RELEASE_CHECKLIST.md`](./RELEASE_CHECKLIST.md) — Pre-release signing, checksums & deployment checklist

## Security, ZK Circuits & ADRs
- [`ZK_CIRCUIT_AUDIT_SPEC.md`](./ZK_CIRCUIT_AUDIT_SPEC.md) — R1CS circuit audit spec & Groth16 ceremony requirements
- [`adr/`](./adr/0001-pqc-signatures-and-consensus.md) — Architecture Decision Records (`0001`–`0003`)

## Audit & Remediation History
- [`audit/README.md`](./audit/README.md) — Phase 1 readiness baseline & upgrade verification status
- [`REMEDIATION_PLAN_AND_NOTES.md`](./REMEDIATION_PLAN_AND_NOTES.md) — Phases 1–7.10 implementation index & feature notes

## Repository Documents
- [`ARCHITECTURE.md`](ARCHITECTURE.md)
- [`CHANGELOG.md`](CHANGELOG.md)
- [`CONTRIBUTING.md`](CONTRIBUTING.md)
- [`DEVELOPMENT_PLAN.md`](DEVELOPMENT_PLAN.md) — Prioritized steps for lifecycle, benchmarking and developer tooling
- [`ROADMAP.md`](ROADMAP.md)
- [`RUNBOOK.md`](RUNBOOK.md)
- [`SECURITY.md`](SECURITY.md)
