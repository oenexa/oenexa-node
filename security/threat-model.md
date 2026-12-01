# Threat Model: oenexa-node

## Assets Protected

1. Validator `ML-DSA-65` private signing keys and signing high-water mark (`validator_hwm.json`).
2. User `ML-DSA-65` wallet keys, `ML-KEM-768` shielded keys, and `Argon2id + AES-256-GCM` keystore files.
3. Canonical LevelDB block/receipt store (`ONXBLK02`) and Sparse Merkle Trie state roots.
4. Network availability and deterministic BFT consensus finality across honest validators (`> 2/3` voting power).

---

## STRIDE Threat Analysis & Controls

- **Spoofing:**
  - Block proposals, BFT votes, and transactions require valid `ML-DSA-65` signatures matching derived `SHA-3-256` addresses; transactions bind `ChainID` via `ValidateForChain`.
  - Authenticated RPC deployments require constant-time Bearer token checks (`Authorization: Bearer <token>`).
  - Automated binary upgrades support `trusted_release_pubkeys` `ML-DSA-65` signature verification alongside mandatory SHA-3-256 verification.
- **Tampering:**
  - Block headers encode deterministically (`180` bytes big-endian), link via `PrevHash`, bind `MerkleRoot` and `StateRoot`, and persist atomically under `ONXBLK02` with batch writes and backup manifest checksums (`db verify` / `db backup` / `db restore`).
- **Repudiation:**
  - `PersistentLocalSigner` persists atomic high-water marks to detect/prevent double-signing across restarts; conflicting votes produce `EquivocationEvidence` carrying `10%` on-chain slashing.
- **Information Disclosure:**
  - Private keys are zeroized after use (`Wallet.Zeroize()`), keystore exports use `0600` atomic writes, shielded notes encrypt via `ML-KEM-768 + AES-256-GCM`, and `log/slog` JSON logs never emit raw key material.
- **Denial of Service:**
  - RPC enforces request body size limits (`1 MiB`), HTTP timeouts, and per-IP token-bucket rate limiting (`100 RPS`, `250 burst`).
  - Mempool bounds total count (`100,000`), resident memory (`64 MiB`), per-sender queues (`10,000`), and requires `+10%` gas price bumps for same-nonce replacement.
  - P2P enforces `/24` public IPv4 diversity caps, incremental frame decoding (`LimitReader`), stream timeouts, reputation penalties/bans, and defers valid future/wrong-round blocks without banning honest peers.
  - `OenexaVM` injects deterministic bytecode fuel metering before executing untrusted WASM modules.
- **Elevation of Privilege:**
  - Upgrade scheduler restricts votes to active validators (`SetValidatorChecker`) with governance timelock enforcement; container/systemd units run non-root with dropped Linux capabilities (`drop: ["ALL"]`, `readOnlyRootFilesystem: true`).
