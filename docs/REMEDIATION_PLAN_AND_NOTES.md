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

## Detailed Phase & Feature Notes

- [Phase 1 — Consensus Safety, WASM Gas, Core Merkle/Fees, State Atomicity & Oracle/Multisig](./remediation/phase-1-consensus-vm-core-state.md)
- [Phase 2 — SMT Proof Integrity, Mempool, P2P GossipSub & Keystore Security](./remediation/phase-2-mpt-mempool-p2p-security.md)
- [Phase 3 — Shielded Privacy, L2 Rollup, Rosetta & Binary Upgrades](./remediation/phase-3-shielded-rollup-rosetta-upgrade.md)
- [Phase 4 — Validator Durability, Staking Sync & Epochs](./remediation/phase-4-validator-staking-and-epochs.md)
- [Phase 5 — Deterministic WASM, WAN P2P, Persistent KMS & RPC TLS](./remediation/phase-5-wasm-p2p-kms-and-tls.md)
- [Phase 6 — Verifiable State Snapshot Sync, Pruning & Chain CLI](./remediation/phase-6-snapshot-sync-and-pruning.md)
- [Phases 7.1–7.3 — Benchmarks, Optional Kademlia DHT & Rollup Fraud Proofs](./remediation/phase-7-benchmarks-dht-and-rollup.md)
- [Phases 7.4, 7.5 & 7.10 — Groth16 ZK Circuits, Witness RPC & MPC Ceremony](./remediation/phase-7-zk-groth16-and-ceremony.md)
- [Phases 7.6–7.9 — Multi-Network ChainID, WS/SSE Streaming, Signed Releases & Chaos](./remediation/phase-7-streaming-releases-and-chaos.md)
- [CI Verification Controls & Pre-Mainnet Audit Gate](./remediation/verification-and-premainnet-gate.md)

See also: [Audit & Status Reports](./audit/README.md).
