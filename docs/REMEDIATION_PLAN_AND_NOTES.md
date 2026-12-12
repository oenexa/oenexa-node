# OENEXA Node (`oenexa-node`) — Engineering Remediation Plan & Note

**Repository:** `github.com/oenexa/oenexa` (`go 1.27.5`)  
**Policy Baseline:** ONX Chain Master Blockchain Modernization & Governance Policy (`v2.0`)

---

## 1. Roadmap Overview (3 Phases)

| Phase | Scope | Status |
|:---|:---|:---|
| **Phase 1** | BFT Consensus Safety & Re-Proposal Liveness, WASM `else`/`end` Gas Bypass & Deploy Cost, Merkle Malleability Guard, EIP-1559 `fee.go` Deadlock & Genesis Cap, `StateDB`/`Syncer` Atomicity, Multisig Reentrancy & Owner Dedup, Sovereign Oracle Scaling & Quorum | **Implemented & Tested** |
| **Phase 2** | `internal/mpt` `VerifyProof` Single-Leaf/Exclusion Fix, Unified LevelDB `WriteSync` Atomicity (`statestore.go`), Mempool Cumulative Balance & Fast Dedup, P2P `TopicValidator`s + IPv6 `/48` Subnet Caps + `Syncer` Rotation, Argon2id Backup Derivation & Keystore AEAD AAD, Go `1.27.5` + `govulncheck` Remediation | **Implemented & Tested** |
| **Phase 3** | Zero-Knowledge Circuit Integration (`internal/shielded` + `Turnstile`), Decentralized/Verified L2 `Rollup` Gas & Forced Inclusion (`internal/rollup`), Rosetta Exact-Integer Construction & `/construction/parse`, Signed-Only Upgrade Enforcements (`internal/upgrade`) | **Planned** |

---

## 2. Phase 1 Detailed Implementation Notes

### 2.1 Consensus Safety & View-Change Liveness (`internal/consensus/`)
* **`engine_votes.go` (`checkPrevoteQuorumLocked`, `checkPrecommitQuorumLocked`):**
  * Prevented casting non-nil `VotePrecommit(hash)` without an already validated matching `e.proposal` (eliminating precommit-without-lock Tendermint safety violations and unreceivable-proposal stalls). When a prevote quorum forms for an unseen/mismatched block hash, validators vote `nil` (`crypto.ZeroHash`) cleanly.
  * Prevented permanent `StepCommit` wedging when replay validation fails during precommit quorum recovery, and run full header/evidence/Merkle validation inside fallback replay.
* **`engine_proposal.go`, `engine_commit.go`, `engine.go`:**
  * Re-proposes validated `e.validBlock` / `e.lockedBlock` (or the validator's own already-signed proposal at `height`) on view-change turns instead of minting conflicting timestamped blocks that violate `LocalSigner` HWM rules.
  * Tracks injected historical `blk.Evidence` keys inside `e.appliedEvidence` during `InjectBlock` and resets transient round/lock state upon external sync commits so restarted nodes agree with continuously running peers.
  * Added `bits.Add64` overflow checks across block burn/tip aggregation.

### 2.2 WASM VM Gas Metering & Deploy Economics (`internal/vm/`, `internal/state/transition_vm.go`)
* **`metering_body.go` (`instrumentFuncBody`):** Fixed control-flow delimiting on `case 0x05:` (`else`) and `case 0x0b:` (`end`) so injected `i64.const <cost>; call $__onxc_gas` prefixes bind to the **actual target branch body** rather than leaking before `else`/`end` (which previously allowed false-if branches and `br`-jumped blocks inside loops to run unmetered).
* **`vm.go` (`VM.Call`):** Automatically injects `ec` into `ctx` via `WithExecCtx` so callers cannot accidentally bypass metering or host storage accounting.
* **`transition_vm.go` (`applyDeploy`):** Charges full intrinsic bytecode deployment gas (`core.GasDeploy + uint64(len(tx.Data))*68`) upfront and grants `_init` strictly `tx.GasLimit - intrinsic`, preventing free deployment calldata refunds and extra unpaid `_init` fuel.

### 2.3 Core Protocol, Merkle & Fee Market Fixes (`internal/core/`)
* **`merkle.go` & `block.go`:** Added `ComputeStrictMerkleRoot` (`0x00`/`0x01` domain-separated hashing with odd-node promotion rather than duplicate-leaf mirroring) plus duplicate-transaction rejection in `Block.ValidateTransactions()` / `NewBlock()`, neutralizing `CVE-2012-2459` block malleability while keeping existing `EmptyMerkleRoot()` and `ComputeMerkleRoot()` commitments backward-compatible for historical chain data.
* **`fee.go` (`NextBaseFee`, `FeeEstimate`):** Fixed under-target idle step stalling at `7` by ensuring `delta >= 1` while `current > MinBaseFee`, guarded `current <= MinBaseFee` against `0 - MinBaseFee` `uint64` underflow, and capped `FeeEstimate` additions cleanly at `math.MaxUint64`.
* **`genesis.go` (`Validate`):** Tightened premine upper bound to `GenesisPremine` (`10,000,000 ONXC`) so `GenesisPremine + 90M emissions <= 100M MaxSupply` always holds, and added `ChainID > 0` and validator address/key sanity checks.

### 2.4 State, Snapshot & Sync Atomicity (`internal/state/`, `internal/sync/`)
* **`block_processor.go` (`ApplyBlock`):** Executes transactions inside a disposable `st.Snapshot()` and applies via `st.Apply(snap)` strictly upon complete block + reward success, using `bits.Add64` for block totals.
* **`transition.go` (`ApplyTransaction`):** Rolls back `execSnap` before returning error if post-execution gas refund encounters `uint64` overflow.
* **`statedb_snapshot.go` (`DB.Apply`):** Copies snapshot fields under `snap.mu.RLock()` before acquiring `s.mu.Lock()`, preventing `AB-BA` deadlocks and ensuring `s.shieldedVerifier` resets deterministically.
* **`sync_apply.go` (`Syncer.ApplyBlocks`):** Defers mutating live `s.st` until disk storage (`PutBlockWithReceipts`, `SaveState`/`CommitAndFlush`, `UpdateTip`) succeeds completely, guaranteeing memory/disk convergence across failed writes.

### 2.5 Multisig Contract & Sovereign Oracle Guards (`internal/contracts/multisig/multisig.go`, `internal/oracle/node.go`)
* **`multisig.go`:** Rejects duplicate owner keys in `InitMultisig`, tracks verified signers by distinct public key bytes rather than index slot, prevents `uint64` nonce wraparound, adds reentrancy lock guarding `DoTransfer`, and fails closed when `ReadState` returns host/DB errors.
* **`oracle/node.go`:** Scales CoinGecko decimal USD quotes cleanly to micro-units (`math.Round(val * 1_000_000)`), rejects non-positive prices (`val <= 0`), enforces homogeneous non-empty `Pair` across `AggregateSignedReports` (and non-conflicting pairs in `AggregateReports`), fails closed on non-positive `maxAge`, and enforces majority quorum `(len(trustedReporters)/2)+1` when `len(trustedReporters) > 1`.

---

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
