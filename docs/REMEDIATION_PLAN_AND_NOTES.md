# OENEXA Node (`oenexa-node`) — Engineering Remediation Plan & Note

**Repository:** `github.com/oenexa/oenexa` (`go 1.27.4`)  
**Policy Baseline:** ONX Chain Master Blockchain Modernization & Governance Policy (`v2.0`)

---

## 1. Roadmap Overview (3 Phases)

| Phase | Scope | Status |
|:---|:---|:---|
| **Phase 1** | BFT Consensus Safety & Re-Proposal Liveness, WASM `else`/`end` Gas Bypass & Deploy Cost, Merkle Malleability Guard, EIP-1559 `fee.go` Deadlock & Genesis Cap, `StateDB`/`Syncer` Atomicity, Multisig Reentrancy & Owner Dedup, Sovereign Oracle Scaling & Quorum | **Implemented & Tested** |
| **Phase 2** | `internal/mpt` `VerifyProof` Single-Leaf/Exclusion Fix, Unified LevelDB `WriteSync` Atomicity (`statestore.go`), Mempool Cumulative Balance & Nonce Gap Queues, P2P `TopicValidator`s + IPv6 Subnet Caps, Argon2id Backup Derivation & Keystore AEAD AAD | **Planned** |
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
