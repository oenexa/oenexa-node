# OENEXA Node Remediation — Phase 2 (MPT, Mempool, P2P & Keystore Security)

> Part of the [Engineering Remediation Plan & Notes](../REMEDIATION_PLAN_AND_NOTES.md).

## 3. Phase 2 Detailed Implementation Notes

### 3.1 SMT Proof Integrity, Persistent Detection & Atomic `StateStore` (`internal/mpt/`, `internal/state/`, `internal/storage/`)
* **`internal/mpt/{mpt.go, mpt_ops.go, mpt_proof_backend.go}`:**
  * Closed the single-leaf all-zero forgery bypass in `VerifyProof` (`if !leafSet { return false }`), blocked stripped compact-leaf sentinels at depth `< trieDepth-1`, rejected absent foreign-leaf aliasing in `collectProof`, and added `ExclusionProof` (`ProveExclusion` / `VerifyExclusionProof`) covering empty tries, empty branch subtrees, and prefix-sharing compact leaves.
  * Validated strict node slice lengths (`leafNodeLen`/`branchNodeLen`) and missing non-zero nodes (`missingNodeErr`), collapsed single-leaf branches on `Delete` (`collapseBranch`) to keep roots canonical and order-independent, persisted `zeroHash` `"t:root"` on final leaf deletion (`dirtyRoot`), validated 32-byte roots in `LoadRoot`, and added `IsPersistent()` + `StageCommit(batch)` / `MarkClean()`.
* **`internal/state/{statedb.go, statedb_vm.go, statedb_commit.go, statedb_snapshot.go}` & `internal/storage/statestore.go`:**
  * Updated `HasPersistentBackend()` and `CommitRoot()` to use `s.trie.IsPersistent()` so in-memory `NewStateDB()` retains dirty accounts across `CommitRoot()`, and tracked `storageBaseRoot` so repeated `CommitRoot()`, `PreviewRoot()`, and `StateStore.SaveState()` compute identical `StorageRoot` hashes.
  * Unified `CommitRoot()` and `StateStore.SaveState()` into single atomic `WriteSync` batches (`StageCommit` + `"a:"`/`"acct:"`/`"code:"`/`"s:*"`), skipping already-persisted nullifiers and pruning orphaned `"s:cm:"` keys on rollback.

### 3.2 Mempool Cumulative Spend, Fast Dedup & Overflow Guards (`internal/mempool/`, `internal/node/`, `internal/rpc/`)
* **`internal/mempool/mempool.go`:** Added `PendingSpend` and `ValidateTxStateForPool` to track cumulative queued sender commitments across nonces (excluding the replaced nonce on RBF), compute `tx.ComputeHash()` locally when `tx.Hash` is zero before pre-validation duplicate lookup, and compute `minRBFGasPrice` safely without `uint64` multiplication wraparound near `math.MaxUint64`.
* **Callers:** Wired `ValidateTxStateForPool` into both P2P tx intake (`internal/node/init_network.go`) and JSON-RPC `tx_send` (`internal/rpc/api_chain.go`).

### 3.3 P2P Safety, GossipSub Validators, PEX & Syncer (`internal/p2p/`, `internal/sync/`, `internal/node/`)
* **`internal/p2p/{node.go, gater.go, reputation.go, streams.go, pubsub_handlers.go}`:** Guarded `NewNode(nil, ...)` before dereferencing `local.PrivateKey`, registered GossipSub `TopicValidator` handlers enforcing size/ban/JSON limits at the relay boundary, extended `banGater` with IPv6 `/48` `subnetKey` diversity grouping, preserved active bans inside `pruneLocked` (evicting only the soonest-expiring ban when saturated), filtered non-public PEX addresses and prevented loopback/RFC1918 dial SSRF when `!loopbackOnly`, rotated `pexLoop` across peers, and changed `ProcessIncomingBlock` `OnBlockReceived` errors to non-one-shot `PenaltyInvalidSignature` while retaining `PenaltyInvalidBlock` for direct hash mismatch.
* **`internal/sync/syncer.go` & `internal/node/init_network.go`:** Rotated `trySync` peers with per-batch failover and anchored `want` strictly to actual `s.engine.Height()` progress (zero height skips), and moved `ObservePeerHeight` in `OnBlockReceived` / `OnVoteValidated` strictly after signature/height-overflow/consensus validation.

### 3.4 Keystore AAD, Wallet Argon2id Backups & CI/Toolchain Security (`internal/keystore/`, `internal/crypto/`, `go.mod`, `Dockerfile`, `internal/consensus/`)
* **`internal/keystore/{keystore.go, keystore_crypto.go}`:** Bounded keystore JSON reads to `1 MiB` (`maxKeystoreFileBytes`), lowered Argon2id limits to `256 MiB` / `time <= 16` / `threads <= 16`, validated `PublicKeySize` and ciphertext length before running Argon2id, and bound keystore headers using AES-GCM AAD (`aad_version = 2`) while preserving decryption of legacy `aad_version = 0` files.
* **`internal/crypto/wallet.go`:** Upgraded `GenerateRecoverableWallet` to `"onx2-..."` Argon2id + HKDF-SHA3-256 backup derivation (`deriveBackupKeySeedV2`) while keeping `RecoverWalletFromBackup` backward-compatible with legacy V1 backups.
* **Toolchain & Static Analysis:** Fixed two `ineffassign` warnings in `internal/consensus/engine_commit.go`, upgraded root/`oenexa-identity` `go.mod` & `Dockerfile` builder to Go `1.27.5` (`golang:1.27.5-alpine3.24`), and bumped `pion/dtls/v3` (`v3.1.16`) and `golang.org/x/net` (`v0.65.0`) to clear all `govulncheck` CVEs.
