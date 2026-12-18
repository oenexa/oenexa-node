# ADR 0003: Fail-Closed Shielded & Rollup ZK Activation Policy

- **Status:** Accepted (Production Activation Blocked Pending External Audit)
- **Scope:** `internal/zk`, `internal/shielded`, `internal/rollup`, `configs/mainnet.toml`

## Context

`oenexa-node` implements `gnark` v0.16.5 Groth16 BN254 R1CS circuits (`shield`, `unshield`, `transfer`, `rollup_tx`), deterministic automated soundness diagnostics (`oenexa-node zk audit`), and multi-party ceremony tooling (`oenexa-node zk mpc`, `attest-audit`, `verify-ceremony`).

## Decision

1. Keep `[zk] enabled = false` as the strict fail-closed default in `configs/mainnet.toml`, `configs/testnet.toml`, and `DefaultConfig()`.
2. Refuse ZK proof acceptance in production unless `[zk] enabled = true`, cryptographic `SHA-3-256` VerifyingKey hashes match pinned artifacts, and multi-party setup + independent audit attestations are verified via `oenexa-node zk mpc verify-ceremony --require-audit`.
3. Preserve transparent ledger and Turnstile safety guarantees independently of ZK pool activation.

## Consequences

- Shielded transactions and optimistic-rollup ZK upgrades cannot accidentally accept unverified or dev-generated ceremony parameters on mainnet.
