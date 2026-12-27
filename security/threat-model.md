# Threat Model: oenexa-node

## Assets Protected

1. Validator `ML-DSA-65` private signing keys and signing high-water mark (`validator_hwm.json`).
2. User `ML-DSA-65` wallet keys, `ML-KEM-768` shielded keys, and `Argon2id + AES-256-GCM` keystore files.
3. Canonical LevelDB block/receipt store (`ONXBLK02`) and Sparse Merkle Trie state roots.
4. Network availability and deterministic BFT consensus finality across honest validators (`> 2/3` voting power).

---

## STRIDE Threat Analysis & Controls

- **Spoofing:**
  - Block proposals, BFT votes, and transactions require valid `ML-DSA-65` signatures matching derived `SHA-3-256` addresses; transactions bind `ChainID` via `ValidateForChain`, and BFT votes bind `ChainID` via domain-separated `"OENEXA_VOTE_V1" || ChainID`.
  - Multi-validator block sync and snapshot fast-sync enforce `> 2/3` active validator `CommitVotes` precommit quorum certificates (`VerifyCommitCertificate`) so no single Byzantine validator can forge synced blocks or state snapshots.
  - Authenticated RPC deployments require constant-time Bearer token checks (`Authorization: Bearer <token>`), supporting distinct `auth_token` and `admin_token` scopes.
  - Automated binary upgrades support `trusted_release_pubkeys` `ML-DSA-65` signature verification alongside mandatory SHA-3-256 verification.
- **Tampering:**
  - Block headers encode deterministically (`180` bytes big-endian), link via `PrevHash`, bind `MerkleRoot` and `StateRoot`, and persist atomically under `ONXBLK02` with batch writes and backup manifest checksums (`db verify` / `db backup` / `db restore`).
- **Repudiation:**
  - `PersistentLocalSigner` persists atomic fsynced high-water marks (`validator_hwm.json`) and fails closed on corrupt state; `db backup` preserves HWM and `db restore` enforces `EnsureHWMFloor(tip + 1)` to prevent double-signing on host recovery; conflicting votes produce `EquivocationEvidence` carrying `10%` on-chain slashing.
- **Information Disclosure:**
  - Private keys are zeroized after use (`Wallet.Zeroize()`), keystore exports use `0600` atomic writes, shielded notes encrypt via `ML-KEM-768 + AES-256-GCM`, and `log/slog` JSON logs never emit raw key material.
- **Denial of Service:**
  - RPC enforces request body size limits (`4 MiB`), batch size caps (`100`), HTTP timeouts, per-IP token-bucket rate limiting (`100 RPS`, `250 burst`), per-IP SSE/WebSocket subscriber caps (`16`), and bounded Prometheus metric method labels (unknown methods collapsed to `"unknown"`).
  - Mempool bounds total count (`100,000`), resident memory (`64 MiB`), per-sender queues (`10,000`), and requires `+10%` gas price bumps for same-nonce replacement.
  - P2P enforces `/24` public IPv4 diversity caps, configured `MaxPeers` connection manager caps, incremental frame decoding (`LimitReader`), stream timeouts, reputation penalties/bans, and defers valid future/wrong-round blocks without banning honest peers.
  - `OenexaVM` injects deterministic bytecode fuel metering before executing untrusted WASM modules and bounds its compiled module cache (`MaxCompiledModules = 512`).
- **Elevation of Privilege:**
  - Upgrade scheduler restricts votes to active validators (`SetValidatorChecker`) with governance timelock enforcement; container/systemd units run non-root with dropped Linux capabilities (`drop: ["ALL"]`, `readOnlyRootFilesystem: true`).
