# ADR 0001: Post-Quantum Cryptography & BFT Finality Consensus

- **Status:** Accepted
- **Scope:** `internal/crypto`, `internal/consensus`, `internal/keystore`

## Context

ONX Chain targets long-lived sovereign asset and payment ledgers where Harvest-Now-Decrypt-Later quantum threats weaken elliptic-curve signatures and key exchange.

## Decision

1. Use NIST standardized primitives exclusively via `github.com/cloudflare/circl`, `golang.org/x/crypto`, and Go stdlib `crypto/*`:
   - **Signatures:** `ML-DSA-65` (FIPS 204, Security Category 3)
   - **Key Encapsulation:** `ML-KEM-768` (FIPS 203, Security Category 3)
   - **Symmetric & KDF:** `AES-256-GCM`, `Argon2id` (`64 MiB`), `HKDF-SHA3-256`, `SHA-3-256`
2. Retain `2`-second block targets with `> 2/3` BFT quorum finality and disk-backed `validator_hwm.json` high-water marks so validators cannot equivocate across restarts.
3. Enforce chain-ID domain separation (`ValidateForChain(chainID)`) across mempool, P2P, RPC, sync, and state execution.

## Consequences

- Larger transaction public keys and signatures (`ML-DSA-65`) than ECDSA, offset by single-slot finality and clean PQC upgrade path.
- Cross-platform client signing in `oenexa-explorer` compiles `internal/crypto` + `internal/core` directly to Go WebAssembly (`cmd/onx-wallet-wasm`), alongside a non-WASM stub (`main_stub.go`) so host builds succeed without build failures.
