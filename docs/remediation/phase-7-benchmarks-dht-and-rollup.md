# OENEXA Node Remediation — Phases 7.1–7.3 (Benchmarks, Kademlia DHT & Rollup Fraud Proofs)

> Part of the [Engineering Remediation Plan & Notes](../REMEDIATION_PLAN_AND_NOTES.md).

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
- **Report CLI & Automation (`internal/benchmark/report.go`, `cmd/onx-bench/main.go`, `Makefile`, `scripts/run-benchmarks.sh`):** Added `onx-bench` CLI flags (`-validators`, `-blocks`, `-txs`, `-accounts`, `-retain`, `-net-delay`, `-net-profile`, `-quick`, `-baseline`, `-out-json`, `-out-md`), Policy Section 21 Markdown/JSON rendering with baseline vs. updated comparison deltas, and generated real observed results in [`docs/BENCHMARKS.md`](../BENCHMARKS.md).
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
