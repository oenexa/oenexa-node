# OENEXA Node (`oenexa-node`) — Engineering Remediation Plan & Note

**Repository:** `github.com/oenexa/oenexa` (`go 1.27.5`)  
**Policy Baseline:** ONX Chain Master Blockchain Modernization & Governance Policy (`v2.0`)

---

## 1. Roadmap Overview (Phases 1–7)

| Phase | Scope | Verified Checkpoint | Status |
|:---|:---|:---|:---|
| **Phase 1** | BFT Consensus Safety & Re-Proposal Liveness, WASM `else`/`end` Gas Bypass & Deploy Cost, Merkle Malleability Guard, EIP-1559 `fee.go` Deadlock & Genesis Cap, `StateDB`/`Syncer` Atomicity, Multisig Reentrancy & Owner Dedup, Sovereign Oracle Scaling & Quorum | `6e3ba51` (locked) | **Implemented & Verified** |
| **Phase 2** | `internal/mpt` `VerifyProof` Single-Leaf/Exclusion Fix, Unified LevelDB `WriteSync` Atomicity (`statestore.go`), Mempool Cumulative Balance & Fast Dedup, P2P `TopicValidator`s + IPv6 `/48` Subnet Caps + `Syncer` Rotation, Argon2id Backup Derivation & Keystore AEAD AAD, Go `1.27.5` + `govulncheck` Remediation | `01aa3c5` (locked) | **Implemented & Verified** |
| **Phase 3** | Shielded Witness/Value-Binding Verifier & Asymmetric Disclosure + Turnstile Overflow Guard (`internal/shielded`, `internal/state`), Rollup Fee Settlement/Strict Nonce/Queue Retention + Forced Inclusion/Challenge Window (`internal/rollup`), Rosetta Exact-64-Bit Integer Construction, Zero-Sum Validation & `/construction/parse` (`internal/rosetta`), Signed-Only/HTTPS Upgrades, Timelock Wraparound Fix & Clean Pre-Apply Shutdown (`internal/upgrade`, `internal/node`) | `8157761` (locked) | **Implemented & Verified** |
| **Tooling & CI** | Incremental Delta Package Testing (`scripts/delta-check.sh`), Content-Addressed Task Stamps, Docs-Only Fast Path, CI Tool & Buildx GHA Caching | `b451cf0` (locked) | **Implemented & Verified** |
| **Phase 4** | Exact-Once Validator Slashing & Jail Skipping (`SlashOnce`, `ProposerForRound`), `DelegationManager` Block/Sync/RPC Integration (`ApplyCommittedBlock`, `initRPC`), Epoch Voting-Power Rebalancing (`RebalanceEpoch`), Durable Consensus State Persistence (`"vset:state"`) | `f046f3e` (locked) | **Implemented & Verified** |
| **Phase 5** | Deterministic WASM (`f32`/`f64`/SIMD rejection + `MaxStorageWritesPerCall`), P2P WAN `ExternalAddr`/NAT/AutoNAT/HolePunching/StaticRelays, Persistent `OpenPersistentKMSSigner` + HTTPS/mTLS Client, Native RPC TLS 1.3 & Admin Scope | `a72c1b9` (locked) | **Implemented & Verified** |
| **Phase 6** | Fast Verifiable State Snapshot Sync (`/oenexa/snapshot/1.0.0`), LevelDB Block Pruning (`archive` vs. `pruned`), Category-A ONX Chain / ONX Protocol / ONX Network Documentation & CLI Alignment | `aea2eaa` (locked) | **Implemented & Verified** |
| **Phase 7.1** | Reproducible Multi-Node Benchmark Suite (`internal/benchmark`, `cmd/onx-bench`, `scripts/run-benchmarks.sh`, `docs/BENCHMARKS.md`, consensus/storage/cluster benchmarks per Policy Sec. 21) | `4aa1323` (locked) | **Implemented & Verified** |
| **Phase 7.2** | Optional Kademlia DHT Peer Routing (native ONX Network Kademlia XOR k-buckets + `/oenexa/dht/1.0.0` iterative `FIND_NODE` / `routing.PeerRouting`, zero-CVE `govulncheck`) | `2395805` (locked) | **Implemented & Verified** |
| **Phase 7.3** | Rollup Fraud-Proof `ChallengeBatchWithProof` Verification (`internal/mpt` SMT witnesses + shared `executeL2Transfer` replay + fail-closed legacy `ChallengeBatch`) | `8f9cf3c` (locked) | **Implemented & Verified** |
| **Phase 7.4** | Library-Backed Groth16 BN254 `ZKCircuitVerifier` & Rollup State Verifier (`internal/zk`, `internal/shielded`, `internal/state`, `internal/rollup`, `internal/node`, `internal/mempool`) | `728ba5c` (locked) | **Implemented & Verified (Fail-Closed Default Pending Audit/Ceremony)** |
| **Phase 7.5** | Shielded Witness RPC (`onxc_getShieldedWitness`), Proving-Key Bundle Persistence & `zk` / `wallet` Groth16 CLI Workflows (`internal/shielded`, `internal/zk`, `internal/rpc`, `cmd/node`) | `4352616` (locked) | **Implemented & Verified** |
| **Phase 7.6** | Multi-Network `ChainID` Auto-Discovery Across CLI/Loadtest Senders & `oenexa-cli` Security/Witness Parity (`cmd/node`, `cmd/oenexa-cli`, `cmd/loadtest`) | `470729c` (prior) | **Implemented & Verified** |
| **Phase 7.7** | Real-Time WebSocket (`/ws` `newHeads`/`eth_subscribe`) & SSE (`/api/events`) Block Streaming (`internal/rpc`, `internal/sync`, `internal/node`) | `470729c` (prior) | **Implemented & Verified** |
| **Phase 7.8** | Reproducible Signed Release Artifacts (`.sha3sum`, `SHA3SUMS`, ML-DSA-65 `.sig` CLI & tag CI/CD pipeline in `internal/upgrade`, `cmd/node`, `scripts/build-release.sh`, `.github/workflows/release.yml`) | `e801f75` (locked) | **Implemented & Verified** |
| **Phase 7.9** | Multi-Region Validator Chaos, Split-Brain Safety, `>1/3` Round Catch-Up, Snapshot Pruning Integrity, P2P Firewall & Soak Campaigns (`internal/consensus`, `internal/p2p`, `internal/storage`, `internal/sync`, `test/`, `scripts/run-chaos-soak.sh`) | `d7ff755` (locked) | **Implemented & Tested** |
| **Phase 7.10** | ZK R1CS Audit Diagnostics, Multi-Party Groth16 Setup Ceremony Engine (`mpcsetup`), Signed Audit Manifest & Node Startup Gate (`internal/zk`, `internal/config`, `internal/node`, `cmd/node`, `docs/ZK_CIRCUIT_AUDIT_SPEC.md`) | Current Sprint | **Tooling Implemented; External Audit/Ceremony Gate Open** |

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

---

## 4. Phase 3 Detailed Implementation Notes

### 4.1 Shielded Proof Bundles, Asymmetric Disclosure & Turnstile Guards (`internal/shielded/`, `internal/state/`)
* **`internal/shielded/{proof.go, turnstile.go, note.go, tree.go, viewingkey.go}` & `internal/state/shielded_verifier.go`:**
  * Added structured `ONXZK1` binary witness codecs (`EncodeShieldData`/`DecodeShieldData`, `EncodeUnshieldData`/`DecodeUnshieldData`, `EncodeTransferData`/`DecodeTransferData`) and `state.NewStrictShieldedVerifier(zkHook)` verifying note commitment bindings, `VerifyWitness` inclusion against `CommitmentTreeRoot()`, unique non-zero nullifiers, amount conservation (`witness.Value == tx.Amount`), and optional external SNARK/STARK `ZKCircuitVerifier` hooks (preserving `nil` default fail-closed mode).
  * Added ML-DSA-65 signed `AsymmetricPaymentProof` (`CreateAsymmetricPaymentProof` / `VerifyAsymmetricPaymentProof`) bound to opened `(Rho, Rcm, RecipientPK, Value)` so viewing-key holders cannot fabricate disclosure proofs; updated `VerifyPaymentProof` to use `subtle.ConstantTimeCompare` and non-zero checks.
  * Guarded `Turnstile.Shield`, `Turnstile.Unshield`, and `Turnstile.VerifyInvariant` with `bits.Add64` overflow checks, handled `aes.NewCipher`/`cipher.NewGCM` errors explicitly in `note.go`, zeroed shared secrets, and fixed `uint64` index bounds checks in `tree.go`.

### 4.2 Rollup Gas Settlement, Strict Nonces, Overflow Queue & L1 Bridge (`internal/rollup/`)
* **`internal/rollup/sequencer.go`:** Enforced strict sequential L2 nonces (`tx.Nonce == sender.Nonce`, ordering consecutive ready nonces cleanly across out-of-order arrivals), implemented checked `bits.Mul64(tx.GasLimit, tx.GasPrice)` gas deduction and optional `SetFeeCollector` payout, isolated batch execution inside a disposable `l2State.Snapshot()` committed only after batch signing succeeds, and preserved unexecuted future-nonce and `MaxBatchTxs` overflow transactions cleanly in `s.mempool`.
* **`internal/rollup/{l1_bridge.go, forced_inclusion.go}`:** Added permissionless `ForceTransaction` censorship protection (`SetForcedInclusionWindow`, rejecting non-compliant sequencer batches past deadline), duplicate `batch.Hash()` replay rejection, and configurable dispute/finality windows (`SetChallengeWindow`, `AdvanceL1Block`, `ChallengeBatch`, `FinalizedRoot`).

### 4.3 Rosetta Precision, Bilateral Zero-Sum & `/construction/parse` (`internal/rosetta/`)
* **`internal/rosetta/{handler.go, construction_api.go, construction_parse.go}`:** Replaced `float64` JSON decoding in `readBody` and `/construction/payloads` with `json.Decoder.UseNumber()` and exact 64-bit integer parsers (`parseMetadataUint64`, `parseMetadataInt64`), preserving values `> 2^53` (including high nonces and nanosecond timestamps).
* Implemented `validateTransferOperations` using exact `math/big.Int` sum checks (`sum == 0`, strict `ONXC` 9-decimal currency checks, sender/pubkey address consistency) across `/construction/preprocess` and `/construction/payloads`, checked `bits.Mul64` in `/construction/metadata`, and registered `POST /construction/parse` (validating unsigned/signed transactions and emitting zero-sum bilateral operations + signers).

### 4.4 Binary Upgrade HTTPS, Timelock Overflow & Pre-Apply Shutdown (`internal/upgrade/`, `internal/node/`)
* **`internal/upgrade/{release.go, downloader.go, manager.go, scheduler.go}`:** Added `validateUpgradeURL` & `newSecureHTTPClient` enforcing HTTPS for all non-loopback release/download/signature endpoints (and blocking HTTPS-to-HTTP redirects), added `RequireSignedReleases` policy enforcement, fixed `uint64` timelock wraparound in `Scheduler.AddProposal` (`p.TargetHeight < s.currentHeight || p.TargetHeight - s.currentHeight < s.minActivationDelay`), guarded nil proposals, and added `PreApplyHook`.
* **`internal/node/{node.go, init_network.go}`:** Wired `PreApplyHook: n.closeForUpgrade` and `RequireSignedReleases: n.cfg.Upgrade.AutoApply` so RPC, P2P, WASM VM, and LevelDB databases close without `WaitGroup` self-deadlock immediately before binary replacement/re-exec.

---

## 5. Incremental Verification & Task-Deduplication Controls

Completed phases are locked at the verified commits above and do not require manual re-testing unless their source packages or transitive dependencies change:

* **Dependency-Aware Delta Runner (`scripts/delta-check.sh`):**
  * `changed-pkgs [base-ref]` computes modified Go package directories plus all transitive reverse dependents via `go list`, automatically expanding to `./...` only when root build/lint/workflow files (`go.mod`, `go.sum`, `Makefile`, `.golangci.yml`, `.github/workflows/*`, `scripts/delta-check.sh`) change.
  * `test-changed` and `fuzz-changed` execute tests and fuzz targets strictly for affected packages (plus `deploy/extractions/oenexa-identity` only when touched).
  * `stamp <task> <scopes...> -- <cmd...>` and `stamp-pkgs` record SHA-256 content-addressed fingerprints in `.cache/stamps/` (git-ignored under `.cache/`), skipping already-finished unchanged tasks with `[cached/skipped]`. Set `DELTA_FORCE=1` (or run `clean-stamps`) to force re-execution.
* **Local Workflow (`Makefile`):**
  * `make test`, `make test-submodules`, and `make verify` now retain Go's native build/test cache instead of forcing `-count=1` on unchanged packages.
  * `make test-changed`, `make test-race-changed`, `make fuzz-changed`, `make test-stamp`, and `make verify-stamp` run only unverified/affected tasks locally; `make test-full`, `make verify-full`, and `make release` remain explicit uncached full gates.
* **CI/CD Optimization (`.github/workflows/ci.yml`):**
  * **Docs-Only Fast Path:** Commits/PRs changing only `*.md` / `docs/**` still verify line ceiling (`< 385` lines) and secret/cross-repo checks while skipping redundant Go builds, scanners, race/fuzz tests, Docker image builds, and VPS redeploys (keeping required `quality-and-tests` status green).
  * **Tool & Docker Layer Caching:** Caches `golangci-lint`, `gosec`, and `govulncheck` binaries + `~/.cache/golangci-lint` via `actions/cache@v4`, and enables GitHub Actions Buildx layer caching (`type=gha`) in `build-and-push`.
  * **Scoped PR Verification vs. Full Branch Gates:** Pull requests run `-race` tests and fuzz targets scoped via `delta-check.sh`, while pushes to `main`/`develop` and `workflow_dispatch` preserve the full uncached `-race` and fuzz smoke suites.

---

## 6. Phase 4 Detailed Implementation Notes (Validator Durability, Staking Sync & Epochs)

* **`internal/consensus/{validator.go, validator_state.go, vote.go, engine.go, engine_commit.go, engine_proposal.go, engine_votes.go}`:**
  * Exported canonical `EvidenceKey` in `vote.go` and implemented idempotent `ValidatorSet.SlashOnce` (plus `ExportState`/`RestoreState`) so equivocating validators are slashed exact-once across live commits, `Syncer` catch-up, `Engine.InjectBlock` re-hydration, and node reboots without resetting power to genesis defaults.
  * Updated `ProposerForRound`, `produceBlock`, `ProcessProposal`, and `castVoteLocked` to skip/exclude jailed zero-power validators (`VotingPower == 0`) deterministically when active validators remain.
  * Added `RebalanceEpoch(dm, DefaultStakePerVote)` deriving deterministic voting power from `basePower + floor(delegated / 1000 ONXC) - slashedCount`.
* **`internal/consensus/{delegation.go, delegation_sync.go, delegation_rewards.go}`:**
  * Added height-idempotent `DelegationManager.ApplyCommittedBlock` (synchronizing succeeded `TxStake`, `TxUnstake`, and `blk.Evidence` proportional slashing into pools and triggering `RebalanceEpoch` every `DefaultEpochBlocks = 100` blocks) plus `ExportState`/`RestoreState`.
  * Unified proportional slashing in `SlashValidatorDelegations` through `slashDelegationsLocked`.
* **`internal/storage/consensus_store.go`, `internal/sync/{syncer.go, sync_apply.go}`, & `internal/node/{node.go, init_consensus.go, init_network.go}`:**
  * Added `StateStore.SaveConsensusSnapshot` / `LoadConsensusSnapshot` under dedicated key `"vset:state"` (leaving MPT trie roots untouched and 100% compatible with existing blocks).
  * Extracted `initConsensus` into `internal/node/init_consensus.go`, restoring `ValidatorSet` and `DelegationManager` at startup, replaying any unapplied persisted chain blocks, persisting snapshots on live `OnBlockCommitted` and `Syncer.ApplyBlocks`, and wiring `api.SetDelegationManager(n.delegationMgr)` in `initRPC`.

---

## 7. Phase 5 Detailed Implementation Notes (Deterministic WASM, WAN P2P, Persistent KMS & RPC TLS)

* **`internal/vm/{vm.go, context.go, host.go, metering.go, metering_determinism.go, metering_body.go, metering_sections.go}`:**
  * Disabled `CoreFeatureSIMD` and `CoreFeatureNonTrappingFloatToIntConversion` in `NewVM`'s `wazero` runtime config and added bytecode determinism checks (`validateTypeSectionDeterminism`, `validateImportSectionDeterminism`, `validateGlobalSectionDeterminism`, body opcode/local/blocktype checks) rejecting all `f32`/`f64`/`v128` types, constants, arithmetic, conversions, and saturating truncations before compilation.
  * Added per-call distinct storage write tracking (`ExecutionContext.RecordStorageWrite` bounded by `MaxStorageWritesPerCall = 1024`, `ErrStorageQuotaExceeded`) inside `hostSet`.
* **`internal/config/config.go` & `internal/p2p/{node.go, wan_options.go}` & `internal/node/init_network.go`:**
  * Added `P2PConfig.{EnableNAT, StaticRelays}`, `RPCConfig.{TLSCertFile, TLSKeyFile, AdminToken, AdminMethods}`, and `KMSConfig` TOML configuration sections.
  * Implemented `NewNodeWithOptions` (`buildWANLibp2pOptions`, `parseExternalMultiaddr`) wiring `libp2p.AddrsFactory` for `ExternalAddr` advertisements plus `NATPortMap`, `EnableNATService`, `EnableHolePunching`, and `EnableAutoRelayWithStaticRelays` for non-loopback nodes.
* **`internal/consensus/{signer.go, kms_client.go}` & `internal/node/init_consensus.go`:**
  * Added `OpenPersistentKMSSigner` (pairing remote signing with disk-fsynced `validator_hwm.json` anti-slashing state) and `NewHTTPKMSSignerFn` supporting HTTPS/mTLS client certificates, custom CA roots, Bearer auth, and non-loopback HTTP rejection.
* **`internal/rpc/{types.go, server.go, server_security.go, server_handlers.go}`:**
  * Extracted HTTP security headers, CORS, Bearer auth, rate-limiting, native TLS (`SetTLS` + TLS 1.3 `ListenAndServeTLS`), and admin-method Bearer scoping (`SetAdminAuth`, `CodeUnauthorized = -32001` across single and batch requests) into `server_security.go`.

---

## 8. Phase 6 Detailed Implementation Notes

### 8.1 Verifiable Fast State Snapshot Sync (`internal/state`, `internal/storage`, `internal/p2p`, `internal/sync`, `internal/node`)
- **Problem:** Fresh or far-behind nodes had to replay full block history from height `0` or lag on block-by-block catch-up, while pre-populating raw contract storage leaves directly on the internal trie before `PreviewRoot()` could drop cached trie updates during overlay simulation.
- **Remediation:** Added `rawTrieLeaves` plus `ImportRawTrieLeaf` and `ForEachRawTrieLeaf` in `StateDB` (`internal/state/statedb.go`, `internal/state/statedb_commit.go`, `internal/state/statedb_snapshot.go`) and flushed them inside `StateStore.SaveState` (`internal/storage/statestore.go`) before `StageCommit`. Implemented `StateSnapshotBundle`, `ExportStateSnapshot`, `collectNonAccountTrieLeaves`, `VerifyStateSnapshotBundle`, and `ApplyVerifiedStateSnapshot` in `internal/storage/snapshot_sync.go` so snapshot accounts and storage trie leaves verify against the anchored block `StateRoot` and header hash before committing state.
- **P2P & Sync Integration:** Added `/oenexa/snapshot/1.0.0` (`SnapshotStreamProtocol`, `SetSnapshotResponder`, `handleSnapshotStream`, `RequestSnapshot`) in `internal/p2p/node.go` and `internal/p2p/streams.go`, and wired `SetFastSyncMinGap`, `trySnapshotCatchup`, `SyncFromSnapshot`, and `ApplySnapshotBundle` in `internal/sync/syncer.go`, `internal/sync/sync_snapshot.go`, and `internal/node/init_network.go`.
- **Verification:** Covered by `TestPhase6_StateSnapshotExportVerifyAndTamperRejection` (`internal/storage/remediation_phase6_test.go`), `TestPhase6_SnapshotStreamResponderAndClient` (`internal/p2p/remediation_phase6_test.go`), and `TestPhase6_FastSnapshotCatchupAndTamperRejection` (`internal/sync/remediation_phase6_test.go`).

### 8.2 Configurable LevelDB Block & Receipt Pruning (`internal/config`, `internal/storage`, `internal/node`, `cmd/node`)
- **Remediation:** Added `StorageConfig.{PruningMode, RetainBlocks, FastSyncMinGap}` in `internal/config/config.go` (defaulting to `"archive"`, `10_000`, `256`), `(*DB).Compact()` in `internal/storage/db.go`, and `PrunedBelow()` / `PruneOldBlocks(retainBlocks)` in `internal/storage/pruning.go` preserving genesis height `0` and `[tipH+1-retainBlocks .. tipH]`. Updated `VerifyChainIntegrity` (`internal/storage/blockchain.go`) for pruned databases, added periodic pruning inside `blockLoop` when `pruning_mode == "pruned"` plus `PruneNodeData` in `internal/node/{node,maintenance}.go`, and exposed `oenexa-node db prune --retain` in `cmd/node/db_cmd.go`.
- **Verification:** Covered by `TestPhase6_BlockPruningPreservesGenesisAndChainIntegrity` (`internal/storage/remediation_phase6_test.go`).

### 8.3 Category-A ONX Chain Documentation & CLI Alignment (`README.md`, `docs/*`, `cmd/*`)
- **Remediation:** Standardized user-facing presentation terminology (`ONX Chain`, `ONX Protocol`, `ONX Network`, `ONXC`, `oenexa-node` under parent `OENEXA`) across `README.md`, `docs/{PROTOCOL.md, OPERATOR_GUIDE.md, API.md, RELEASE_CHECKLIST.md}`, `cmd/node/main.go`, and `cmd/oenexa-cli/main.go`, and documented Phase 5/6 configuration keys without altering consensus/wire identifiers or chain IDs.

---

## 9. Phase 7.1 Detailed Implementation Notes — Reproducible Benchmark Suite (Policy Sec. 21)

### 9.1 Multi-Node Cluster & Consensus Benchmarks (`internal/consensus`, `internal/benchmark`, `test`)
- **Consensus Control Helper (`internal/consensus/engine.go`):** Added `(e *Engine) Step(ctx context.Context)` cleanly invoking `produceBlock(ctx)` so benchmarks drive deterministic BFT rounds without `2s` ticker polling jitter or mutating global `blockInterval` under `-race`.
- **Execution, Cluster Finality & Propagation (`internal/benchmark/{spec.go, metrics.go, cpu_unix.go, cpu_windows.go, cluster_node.go, suite_cluster.go}`):** Implemented an end-to-end N-validator libp2p GossipSub BFT harness with persistent LevelDB stores measuring:
  - Sequential (`ApplyBlock`) vs. Parallel (`ApplyBlockParallel`) execution TPS across >=30ms timed windows,
  - Multi-validator pipeline TPS, tx finality latency (`avg`/`p50`/`p95`/`max`), BFT finality latency, GossipSub block propagation latency, and pure-execution vs. consensus/ML-DSA-65/disk overhead percentage,
  - OS-native process CPU time (`syscall.Getrusage` on Unix, `GetProcessTimes` on Windows), Go `runtime.MemStats` heap/allocs, goroutine deltas, and P2P wire bandwidth (`gob` blocks/txs + JSON votes).
- **Package `testing.B` Suites:** Added `internal/consensus/bench_test.go` (`BenchmarkBFT_ConsensusFinality_4Validators`, `BenchmarkBFT_VoteSignAndVerify`), `internal/storage/bench_storage_test.go` (`BenchmarkStorage_ArchiveWriteAndStartup`, `BenchmarkStorage_SnapshotExportVerify`), and `test/bench_cluster_test.go` (`BenchmarkCluster_MultiNodePolicySuite`).

### 9.2 State/Snapshot Sync, LevelDB Growth/Pruning & Policy Report CLI (`cmd/onx-bench`, `scripts/run-benchmarks.sh`, `docs/BENCHMARKS.md`)
- **Sync, Growth & Startup (`internal/benchmark/{suite_storage_sync.go, sync_observers.go}`):** Measured `/oenexa/sync/1.0.0` block-by-block IBD vs. `/oenexa/snapshot/1.0.0` verifiable snapshot sync, archive LevelDB write throughput & per-block disk growth vs. `PruneOldBlocks` + `Compact`, and cold restart recovery (`Open`, `LoadState`, `VerifyChainIntegrity`).
- **Report CLI & Automation (`internal/benchmark/report.go`, `cmd/onx-bench/main.go`, `Makefile`, `scripts/run-benchmarks.sh`):** Added `onx-bench` CLI flags (`-validators`, `-blocks`, `-txs`, `-accounts`, `-retain`, `-net-delay`, `-net-profile`, `-quick`, `-baseline`, `-out-json`, `-out-md`), Policy Section 21 Markdown/JSON rendering with baseline vs. updated comparison deltas, and generated real observed results in [`docs/BENCHMARKS.md`](BENCHMARKS.md).
- **Verification:** Covered by `internal/benchmark/benchmark_test.go` and `cmd/onx-bench/main_test.go`.

---

## 10. Phase 7.2 Detailed Implementation Notes — Optional Kademlia DHT Peer Routing (`internal/p2p`, `internal/config`, `internal/node`)

- **Isolated Kademlia DHT Service (`internal/p2p/{dht.go, dht_table.go, dht_stream.go}`, `internal/p2p/wan_options.go`, `internal/p2p/node.go`):**
  - Replaced external `go-libp2p-kad-dht` (which triggers unpatched upstream `GO-2024-3218`) with a zero-CVE pure-Go Kademlia XOR routing table (`kademliaTable`, SHA-256 domain-separated `computeKadID`, `dhtK=16` k-buckets, LRU eviction resistance, bounded rendezvous records) implementing libp2p's native `routing.PeerRouting` (`FindPeer`) via `/oenexa/dht/1.0.0` (`libp2p.Routing`).
  - Enforced security boundaries: configurable protocol prefix (default `"/oenexa"` -> `"/oenexa/dht/1.0.0"`), chain-scoped discovery rendezvous (`"oenexa-chain-<id>"`), strict libp2p Noise `RemotePeer()` binding on announcements (preventing caller-spoofed ID poisoning), `DHTModeClient` server-stream rejection, WAN private/loopback address filtering (`isValidIPMultiaddr`), and `ReputationManager.IsBanned` routing/dial enforcement.
  - Wired clean lifecycle management (`startDHT`, `TriggerDHTDiscovery`, `DiscoverDHTPeers`, `DHTRoutingTableSize`, `FindPeer`, `closeDHT`) avoiding `WaitGroup` races and leaking zero goroutines on shutdown.
- **Configuration & Node Wiring (`internal/config/config.go`, `internal/node/init_network.go`, `internal/node/node.go`, `configs/*.toml`, `docs/OPERATOR_GUIDE.md`):**
  - Added `[p2p]` options `enable_dht`, `dht_mode`, `dht_protocol_prefix`, and `dht_rendezvous` (defaulting to `enable_dht = false`, `dht_mode = "auto"`, `dht_protocol_prefix = "/oenexa"`), and triggered one-shot DHT discovery upon successful bootstrap peer connections.
- **Verification:** Covered by `TestPhase7_ParseDHTModeAndInvalidOption`, `TestPhase7_KademliaDHTBootnodePeerDiscoveryAndFindPeer`, `TestPhase7_DHTChainIsolationAndBanFiltering` (`internal/p2p/remediation_phase7_test.go`), `TestLoad_P2PDHTOptions` (`internal/config/config_test.go`), and `TestPhase7_NodeDHTIntegrationStartAndShutdown` (`internal/node/remediation_phase7_test.go`).

---

## 11. Phase 7.3 Detailed Implementation Notes — Rollup Fraud-Proof `ChallengeBatchWithProof` (`internal/mpt`, `internal/state`, `internal/rollup`)

- **Authenticated SMT Witness Extraction & Replay Trie (`internal/mpt/mpt_witness.go`, `internal/state/statedb_snapshot.go`):**
  - Added `(*Trie).CollectWitnessNodes(addrs...)` and `mpt.NewWitnessTrie(root, nodes)` constructing content-addressed SHA-3-256 partial Sparse Merkle Tries anchored at `batch.PreRoot` without full state history, plus `(*DB).AccountCommitment` and `(*DB).CollectTrieWitnessNodes` in `internal/state/statedb_snapshot.go`.
- **Fail-Closed Disputes & Shared Deterministic Transition Replay (`internal/rollup/{batch.go, execution.go, sequencer.go, forced_inclusion.go, fraud_proof.go}`):**
  - Bound `Batch.FeeCollector` into `Batch.SigningPayload()` and `Batch.Hash()`, and extracted a single shared deterministic L2 transition executor (`executeL2Transfer`) reused by both `Sequencer.BuildBatch()` and `L1Bridge`.
  - Converted legacy unverified `L1Bridge.ChallengeBatch(batchID, reason)` to fail closed (rejecting string-only rollback attempts cleanly) and added `BuildFraudProof` + `L1Bridge.ChallengeBatchWithProof(proof *FraudProof)`.
  - `ChallengeBatchWithProof` enforces challenge window/finalization checks, authenticates all touched pre-accounts against `target.PreRoot` via `NewWitnessTrie` + `EncodeAccountHash` (rejecting missing, duplicate, tampered, or non-zero absent account witnesses), replays `target.Transactions` deterministically with `target.FeeCollector`, verifies computed post-state root updates, and rolls back (`rollbackFromBatchLocked`) **only** when invalid tx execution or `PostRoot` fraud is proven. Honest valid batches reject challenges cleanly.
- **Verification:** Covered by `TestPhase3_BridgeForcedInclusionAndChallengeWindow` (`internal/rollup/remediation_phase3_test.go`) and `TestPhase7_ValidHonestBatchRejectsFraudProofAndFeeCollectorBound`, `TestPhase7_PostRootFraudAndCascadeRollback`, `TestPhase7_ExecutionFraudInsufficientFundsAndBadNonce`, `TestPhase7_WitnessForgeryAndFinalizedWindowRejection` (`internal/rollup/remediation_phase7_test.go`).

---

## 12. Phase 7.4 Detailed Implementation Notes — Library-Backed Groth16 BN254 Circuits (`internal/zk`, `internal/state`, `internal/rollup`, `internal/node`)

- **Shared Field & Key-Pinning Codec (`internal/zk/codec.go`):**
  - Uses audited Consensys `gnark v0.16.5` (BN254 Groth16, MiMC-BN254 domain-separated & arity-prefixed hashes `TagOwner`, `TagShieldCM`, `TagNullifier`, `TagShieldBind`, `TagUnshieldBind`, `TagTransferBind`, `TagL2Leaf`, `TagL2AddrSlot`, `TagL2Tx`, `TagL2Merkle`), canonical `WriteTo`/`ReadFrom` subgroup-validated proof/key decoding, lossless 2×128-bit digest/address limb splitting, and strict `< Fr.Modulus()` validation (`Bytes32ToCanonicalFr`) blocking modular-aliasing nullifier double-spends (`nf + r`).
- **Shielded Pool Groth16 Circuits & Fail-Closed Node Wiring (`internal/zk/{shielded_circuits.go, shielded_service.go, shielded_verifier.go}`, `internal/config/config.go`, `internal/node/init_zk.go`, `internal/mempool/mempool.go`, `internal/rpc/{types.go, quantum_telemetry.go}`):**
  - Implemented `ShieldCircuit`, `UnshieldCircuit`, and `ShieldedTransferCircuit` proving note commitment openings, spending authorization, nullifier determinism, 64-bit `uint64` range checks, private hidden-amount conservation (`InValue == OutValue` for `TxShieldedTransfer`), and public `(TreeRoot, Recipient, Sender, ChainID)` bindings, exported via `zk.NewShieldedZKVerifier` into `state.NewStrictShieldedVerifier`.
  - Added `[zk]` configuration (`enabled = false` default, `verifying_key_dir`, `verifying_key_sha3`) and `Node.initZK()` verifying `.vk` bundles against optional SHA-3-256 pins on startup while remaining **fail-closed (`ErrShieldedPoolDisabled`)** when unconfigured. Wired mempool pre-admission proof validation in `mempool.ValidateTxState` and exposed `shielded_proof_system` telemetry in `onxc_getQuantumSecurityReport`.
- **Rollup Validity Groth16 Verifier & `ZKSequencer` (`internal/zk/{rollup_tree.go, rollup_circuit.go, rollup_service.go, rollup_batch.go}`, `internal/rollup/{zk_sequencer.go, sequencer.go}`):**
  - Implemented `ZKStateTree` (depth-24 MiMC Sparse Merkle Tree) and `RollupTxStepCircuit` verifying step-by-step `PreRoot -> PostRoot` Merkle transitions, in-circuit deterministic account slot derivation, sequential nonce increments, 64-bit overflow-safe debit/credit accounting, self-transfer safety, `FeeCollector` settlement, and public `TxCommitment` binding encoded in `"ONXRB1"` batch proofs.
  - Added `rollup.NewGroth16STARKVerifier` (compatible with `NewProductionL1Bridge`), `rollup.ZKSequencer`, and `(Sequencer).SetProofGenerator` without altering existing `ChallengeBatchWithProof` optimistic fraud-proof behavior.
- **Verification:** Covered by `TestZK_ShieldedGroth16LifecycleAndTamperResistance`, `TestZK_RollupGroth16LifecycleAndFraudRejection` (`internal/zk/zk_test.go`), `TestPhase7_ShieldedGroth16StateTransitionLifecycle` (`internal/state/remediation_phase7_test.go`), `TestPhase7_ProductionZKSequencerAndL1BridgeGroth16Verification` (`internal/rollup/remediation_phase7_test.go`), `TestPhase7_MempoolShieldedZKAdmissionAndFailClosed` (`internal/mempool/remediation_phase7_test.go`), `TestPhase7_NodeZKConfigFailClosedAndPinnedStartup` (`internal/node/remediation_phase7_test.go`), and `TestLoad_ZKOptionsAndDefaultFailClosed` (`internal/config/config_test.go`).

---

## 13. Phase 7.5 Detailed Implementation Notes — Shielded Witness RPC & CLI Workflows (`internal/shielded`, `internal/zk`, `internal/rpc`, `cmd/node`)

- **Commitment Lookup & Proving-Key Persistence (`internal/shielded/tree.go`, `internal/zk/{codec.go, shielded_keys.go}`):**
  - Added `(NoteCommitmentTree).FindCommitment(cm)` for commitment-to-leaf-index lookup, plus subgroup-checked `MarshalProvingKey`/`UnmarshalProvingKey` (`64 MiB` cap), `(ShieldedKeys).SaveBundleDir`, and `LoadShieldedKeys` (enforcing SHA-3-256 VerifyingKey pinning alongside `.pk` loading).
- **Shielded Merkle Witness RPC (`internal/rpc/{api.go, api_chain.go}`, `api/v1/openapi.json`, `docs/API.md`):**
  - Added `onxc_getShieldedWitness` accepting either a `uint32` leaf index or a 32-byte commitment hex and returning `{ leaf_index, commitment, tree_root, tree_leaf_count, merkle_path, verified }`, failing closed on unknown commitments or out-of-range indexes.
- **CLI Ceremony Inspection & Groth16 Wallet Commands (`cmd/node/{main.go, zk_cmd.go, wallet_cmd.go, wallet_zk_helpers.go}`):**
  - Added `oenexa-node zk verify-keys --dir ... [--sha3 ...]` and `oenexa-node zk setup-dev --out ... [--include-rollup]` (printing non-production development warnings and ready-to-use `[zk]` TOML snippets).
  - Upgraded `wallet shield` and `wallet unshield` with `--zk-dir`, `--zk-sha3`, `--rho`, `--rcm`, and `--leaf-index` (auto-fetching Merkle paths via `onxc_getShieldedWitness`) plus new `wallet shielded-transfer`, preserving legacy behavior when `--zk-dir` is omitted.
- **Verification:** Covered by `TestTree_FindCommitment` (`internal/shielded/tree_turnstile_test.go`), `LoadShieldedKeys`/`SaveBundleDir` tests in `internal/zk/zk_test.go`, `TestPhase7_RPCShieldedWitnessAndProofTelemetry` (`internal/rpc/remediation_phase7_test.go`), and `TestPhase7_CLIZKSetupVerifyAndWalletShieldUnshieldFlow` (`cmd/node/remediation_phase7_test.go`).

---

## 14. Phase 7.6 Detailed Implementation Notes — Multi-Network `ChainID` & `oenexa-cli` Parity (`cmd/node`, `cmd/oenexa-cli`, `cmd/loadtest`)

- **Dynamic Non-Mainnet `ChainID` Resolution (`cmd/node/{tx_query_cmd.go, wallet_cmd.go}`, `cmd/oenexa-cli/transfer_rpc.go`, `cmd/loadtest/main.go`):**
  - Replaced hardcoded mainnet `core.ChainID` (`1`) in `oenexa-node tx send`, legacy `wallet {shield,unshield}`, `oenexa-cli transfer`, and `loadtest` with `onxc_chainInfo` discovery (`resolveActiveChainID`, `resolveChainID`, `fetchChainID`) and `--chain-id` override on `oenexa-cli transfer`, enabling seamless testnet (`2`) and devnet (`1337`) signing while falling back cleanly to `core.ChainID`.
- **`oenexa-cli` Quantum/ZK Security & Witness Inspection (`cmd/oenexa-cli/main.go`):**
  - Added `oenexa-cli security` (`onxc_getQuantumSecurityReport`) and `oenexa-cli witness <idx|cmHex>` (`onxc_getShieldedWitness`), and updated `oenexa-cli info` labels to Category-A `ONX Chain` terminology.
- **Verification:** Covered by `TestPhase7_CLITxSendDynamicChainID` (`cmd/node/remediation_phase7_test.go`), `TestCLI_DynamicChainIDSecurityAndWitness` (`cmd/oenexa-cli/cli_test.go`), and `TestFetchChainID_DevnetAndFallback` (`cmd/loadtest/loadtest_test.go`).

---

## 15. Phase 7.7 Detailed Implementation Notes — Real-Time WebSocket & SSE Block Streaming (`internal/rpc`, `internal/sync`, `internal/node`)

- **Bounded Non-Blocking Event Broker & Dual Stream Endpoints (`internal/rpc/stream.go`, `internal/rpc/server.go`):**
  - Added bounded subscriber management (`maxStreamSubscribers = 128`, non-blocking `32`-slot channels) so slow/stalled clients drop frames safely without blocking consensus commits.
  - Added `GET /api/events` (`text/event-stream` SSE with `http.NewResponseController` deadline clearing and `15s` keepalive heartbeats) and `GET /ws` (RFC 6455 WebSocket via `gorilla/websocket` supporting both native `newHead` frames and `eth_subscribe` / `onxc_subscribe` `["newHeads"]`), enforcing Bearer auth and origin allowlist validation (`checkWSOrigin`) against CSWSH.
  - Wired `Server.PublishBlock` from both `Node.blockLoop` (`internal/node/node.go`) and `Syncer.ApplyBlocks` (`internal/sync/{syncer.go, sync_apply.go}`, `internal/node/init_network.go`), and documented `/api/events` and `/ws` in `api/v1/openapi.json` and `docs/API.md`.
- **Verification:** Covered by `TestRPC_SSEStreamReceivesInitialAndPublishedBlocks`, `TestRPC_WebSocketNewHeadsAndETHSubscribeFlow`, and `TestRPC_StreamSecurityOriginAndBearerAuth` (`internal/rpc/stream_test.go`).

---

## 16. Phase 7.8 Detailed Implementation Notes — Reproducible Signed Release Pipeline (`internal/upgrade`, `cmd/node`, `scripts/build-release.sh`, `.github/workflows/release.yml`)

- **Upgrade Asset & Checksum Parity (`internal/upgrade/{release.go, downloader.go, manager.go, release_ops.go}`):**
  - Extended `Release` with optional explicit `SignatureURL`, aligned `selectReleaseAssets` to prefer canonical `node-<os>-<arch>` while supporting branded `oenexa-node-<os>-<arch>` aliases, and updated `normalizeChecksum` to accept both bare `<hex>` and multi-column `SHA3SUMS` lines.
  - Added `WriteChecksumFile`, `VerifyFileChecksum`, `SignReleaseAsset`, `VerifyReleaseAsset`, and `ParseReleasePubKeys` enforcing constant-time SHA-3-256 verification and strict `3,309`-byte ML-DSA-65 detached signature checks.
- **Maintainer & Operator CLI (`cmd/node/{release_cmd.go, main.go}`):**
  - Added `oenexa-node release {checksum,sign,verify,pubkey}` using encrypted Argon2id + AES-256-GCM maintainer keystores (zeroizing decrypted secrets immediately via `defer w.Zeroize()`) and fallback loading of `[upgrade].trusted_release_pubkeys` from `--config`.
- **Reproducible Cross-Platform Build & Tag Release CI/CD (`scripts/build-release.sh`, `Makefile`, `.github/workflows/release.yml`):**
  - Cross-compiles deterministic static (`CGO_ENABLED=0 -trimpath -ldflags="-s -w -buildid="`) binaries for `linux/amd64`, `linux/arm64`, `darwin/amd64`, `darwin/arm64`, and `windows/amd64`, verifies `linux/amd64` bit-for-bit SHA-3-256 reproducibility, writes `.sha3sum` + `SHA3SUMS`, optionally signs/verifies via ML-DSA-65 maintainer keystore, and publishes release bundles + build provenance on `v*` tag pushes.
- **Verification:** Covered by `internal/upgrade/release_ops_test.go`, `cmd/node/release_cmd_test.go`, `go vet`, `<385`-line compliance checks, and live `scripts/build-release.sh` reproducible signing dry-run.

---

## 17. Phase 7.9 Detailed Implementation Notes — Multi-Region Chaos, Partition Healing & Soak Resilience (`internal/consensus`, `internal/p2p`, `internal/storage`, `test/`)

- **BFT Partition Healing, View-Change Re-Proposal & Timing Safety (`internal/consensus/{validator.go, engine.go, engine_commit.go, engine_proposal.go, engine_votes.go}`):**
  - Added `ValidatorSet.HasOneThirdPlusPower` and `maybeSkipToHigherRoundLocked` inside `Engine.ProcessVote` so staggered partitions automatically synchronize onto the active highest round whenever `> 1/3` voting power (exceeding Byzantine threshold `f`) is observed, preserving Tendermint `lockedBlock`/`validBlock` safety locks.
  - Preserved `lastOwnProposal` and `heightProposals` across view-change timeouts within an uncommitted height so validators re-propose their existing HWM-signed block cleanly (`maybeAdoptCachedProposalLocked`) instead of colliding with `PersistentLocalSigner.ErrDuplicateBlockProposal`.
  - Added thread-safe per-engine `SetBlockTiming(interval, roundTimeout)` without mutating global variables under `-race`.
- **P2P Firewall, Honest Sync Cooldown & GossipSub Lifecycle Fix (`internal/p2p/{firewall.go, settings.go, node.go, gater.go, streams.go}`):**
  - Added `Node.BlockPeer`, `Node.UnblockPeer`, and `Node.IsPeerBlocked` integrated directly into `banGater`, updated `handleSyncStream` cooldown rejections to drop excess streams without 24-hour self-banning honest catching-up peers, and fixed GossipSub router goroutine leaks by wiring cancellable `psCtx` (`psCancel`) into `Node.Close()`.
- **Snapshot Fast-Sync Integrity Marker (`internal/storage/{pruning.go, snapshot_sync.go}`, `internal/sync/sync_snapshot.go`):**
  - Added `(BlockStore).SetPrunedBelow` and invoked it during `ApplyVerifiedStateSnapshot` / `ApplySnapshotBundle` so `VerifyChainIntegrity()` (`oenexa-node db verify`) succeeds cleanly on snapshot-fast-synced stores.
- **Chaos & Soak Campaigns (`test/{chaos_harness_test.go, chaos_partition_test.go, chaos_soak_resilience_test.go}`, `scripts/run-chaos-soak.sh`, `Makefile`):**
  - Verified `TestChaos_Symmetric2v2SplitBrainSafetyAndAutoHeal`, `TestChaos_Asymmetric3v1PartitionAndHeal`, and `TestChaos_MultiRegionJitterChurnAndSnapshotSoak` (cross-region jitter + 10% packet drop chaos + rolling validator crash/HWM recovery + `/oenexa/snapshot/1.0.0` observer fast-sync + exact ONXC supply conservation + goroutine leak checks).

---

## 18. Phase 7.10 Detailed Implementation Notes — ZK R1CS Audit Tooling & MPC Ceremony Gate (`internal/zk`, `internal/config`, `internal/node`, `cmd/node`)

- **Reproducible R1CS Audit Dossier & Adversarial Probes (`internal/zk/circuit_audit.go`):**
  - Implemented `CompileNamedCircuit`, deterministic domain-separated `R1CSDigest` (`"OENEXA-ZK-R1CS-V1:"`), `NextPowerOfTwo`, `VerifyCircuitSoundness`, and `AuditAllCircuits()` across `ShieldCircuit` (`3,041` constraints, `N=4096`), `UnshieldCircuit` (`5,353`, `N=8192`), `ShieldedTransferCircuit` (`6,019`, `N=8192`), and `RollupTxStepCircuit` (`110,970`, `N=131072`), checking `CheckUnconstrainedWires()` (`clean` across all 4) and 12 positive/adversarial solver probes with explicit `INTERNAL_R1CS_VERIFIED_PENDING_EXTERNAL_AUDIT` status.
- **Verifiable Multi-Party Groth16 Ceremony Engine (`internal/zk/mpc_ceremony.go`):**
  - Wrapped `github.com/consensys/gnark/backend/groth16/bn254/mpcsetup` into streaming SHA-3-tracked `InitPhase1` / `ContributePhase1` / `FinalizePhase1` and circuit-specialized `InitPhase2` / `ContributePhase2` / `FinalizePhase2` workflows enforcing power-of-two domain bounds, pairing verification, and `>= 16`-byte beacon challenges.
- **Ceremony Manifest & Runtime Fail-Closed Audit Gate (`internal/zk/ceremony_manifest.go`, `internal/config/config.go`, `internal/node/init_zk.go`, `cmd/node/{zk_audit_cmd.go, zk_ceremony_cmd.go, zk_cmd.go}`):**
  - Added `CeremonyManifest` (`ONX-ZK-CEREMONY-V1`), post-quantum `ML-DSA-65` external auditor attestations (`SignAuditAttestation` with `"OENEXA-ZK-AUDIT-V1:"` domain separation), strict verification of compiled `R1CSDigest`s + on-disk `*.vk` digests + `trusted_audit_pubkeys`, `[zk].require_audit_manifest` / `audit_manifest_path` / `trusted_audit_pubkeys` startup enforcement in `initZK()`, CLI subcommands (`oenexa-node zk audit`, `oenexa-node zk mpc ...`), and [`docs/ZK_CIRCUIT_AUDIT_SPEC.md`](ZK_CIRCUIT_AUDIT_SPEC.md).

---

## 19. Remaining Pre-Mainnet & Governance Gate (Outside Automated Implementation)

1. **Independent Third-Party Circuit Audit Execution & Public MPC Trusted Setup Ceremony Sign-Off:** Tooling and fail-closed verification gates (`Phase 7.10`) are shipped, while automated production defaults remain `[zk] enabled = false`. Before setting `[zk] enabled = true` on public mainnet or activating ZK-validity L2 batches in production, independent cryptographers must audit all `internal/zk` R1CS circuits (`ShieldCircuit`, `UnshieldCircuit`, `ShieldedTransferCircuit`, `RollupTxStepCircuit`), execute a public multi-party trusted setup ceremony via `oenexa-node zk mpc`, and co-sign `ceremony_manifest.json` (`attest-audit`) for verification via `require_audit_manifest = true` and `trusted_audit_pubkeys`. Note: Groth16 BN254 relies on pairing assumptions (pre-quantum, whereas L1 `ML-DSA-65`/`ML-KEM-768`/`SHA-3-256` remain NIST Category-3 post-quantum); any future migration to post-quantum transparent SNARK/STARK proving systems or mainnet activation requires formal governance sign-off and legal/compliance review per [`docs/RELEASE_CHECKLIST.md`](RELEASE_CHECKLIST.md).
