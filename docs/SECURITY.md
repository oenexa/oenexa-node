# Security Policy: oenexa-node

## Supported Versions

| Version | Supported |
|:---|:---|
| `1.x` (`feat/production-upgrade` / `main`) | Supported |
| `< 1.0` | Unsupported |

---

## Cryptographic & Security Controls

- **Standard Cryptography Only:** All signatures (`ML-DSA-65` / FIPS 204), encryption (`ML-KEM-768` / FIPS 203 + `AES-256-GCM`), key derivation (`Argon2id`, `HKDF-SHA3-256`), and hashing (`SHA-3-256`) rely on `github.com/cloudflare/circl`, `golang.org/x/crypto`, and Go `crypto/*`. Zero custom primitives.
- **Secret Handling:**
  - Never print, log, or commit private keys, recovery phrases, passwords, or real `.env` files.
  - Passwords and RPC Bearer tokens should be provided via environment variables (`ONXC_PASSWORD`, `ONXC_RPC_TOKEN`) or encrypted orchestrator Secrets (never committed to Git).
  - Keystores are encrypted with `Argon2id` (`Memory = 64 MiB`, `Time = 3`) + `AES-256-GCM`, written atomically via `fsync` + rename (`0600`), and checked on decrypt against bounded KDF limits and public-key derivation.
- **Consensus & Node Hardening:**
  - Persistent validator signing high-water marks (`validator_hwm.json`) fail closed on corruption and block double-signing across restarts; `db backup` preserves HWM and `db restore` enforces `EnsureHWMFloor(tip + 1)` to prevent double-signing on host recovery.
  - Cross-chain replay is prevented on transactions via `ValidateForChain(chainID)` and on BFT votes via domain-separated `"OENEXA_VOTE_V1" || ChainID`.
  - Multi-validator block sync and snapshot fast-sync enforce `> 2/3` active validator `CommitVotes` precommit quorum certificates (`VerifyCommitCertificate`).
  - WASM contract execution uses deterministic bytecode fuel instrumentation (`InstrumentGas`) and bounds compiled module caching (`MaxCompiledModules = 512`).
  - Shielded pool execution (`TxShield`, `TxUnshield`, `TxShieldedTransfer`) fails closed unless an explicit audited verifier is registered via `StateDB.SetShieldedVerifier`.
  - Release upgrades require SHA-3-256 verification and support detached ML-DSA-65 release signatures (`trusted_release_pubkeys`) with governance timelock (`MinActivationDelay`).
  - Edge/RPC hardening: [`configs/mainnet.toml`](../configs/mainnet.toml) defaults RPC & metrics listeners to `127.0.0.1` and empty `cors_origins = []`; [`Caddyfile`](../Caddyfile) enforces HSTS, `X-Frame-Options`, `Permissions-Policy`, `Cross-Origin-Opener-Policy`, and `X-Permitted-Cross-Domain-Policies`.

---

## Pre-Mainnet Audit & Legal Requirements

Before any public mainnet launch:
1. Obtain an **independent third-party cryptography & protocol audit** covering `ML-DSA-65` / `ML-KEM-768` integration, BFT safety/slashing (`internal/consensus`), Sparse Merkle Trie & LevelDB persistence (`internal/mpt`, `internal/storage`), WASM fuel metering (`internal/vm/metering.go`), P2P DoS defenses (`internal/p2p`), and an audited ZK proof circuit verifier for `internal/shielded`.
2. Obtain an **independent legal and regulatory review** covering token classification, genesis distributions, node/RPC privacy obligations, and open-source licensing.

---

## Reporting a Vulnerability

Please report security issues confidentially to the OENEXA Security Team via `security@oenexa.com`. Do **not** open public GitHub issues or pull requests containing exploit payloads or unpatched vulnerability details.
