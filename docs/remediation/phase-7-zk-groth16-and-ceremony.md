# OENEXA Node Remediation — Phases 7.4, 7.5 & 7.10 (Groth16 ZK Circuits, Witness RPC & MPC Ceremony)

> Part of the [Engineering Remediation Plan & Notes](../REMEDIATION_PLAN_AND_NOTES.md).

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

## 18. Phase 7.10 Detailed Implementation Notes — ZK R1CS Audit Tooling & MPC Ceremony Gate (`internal/zk`, `internal/config`, `internal/node`, `cmd/node`)

- **Reproducible R1CS Audit Dossier & Adversarial Probes (`internal/zk/circuit_audit.go`):**
  - Implemented `CompileNamedCircuit`, deterministic domain-separated `R1CSDigest` (`"OENEXA-ZK-R1CS-V1:"`), `NextPowerOfTwo`, `VerifyCircuitSoundness`, and `AuditAllCircuits()` across `ShieldCircuit` (`3,041` constraints, `N=4096`), `UnshieldCircuit` (`5,353`, `N=8192`), `ShieldedTransferCircuit` (`6,019`, `N=8192`), and `RollupTxStepCircuit` (`110,970`, `N=131072`), checking `CheckUnconstrainedWires()` (`clean` across all 4) and 12 positive/adversarial solver probes with explicit `INTERNAL_R1CS_VERIFIED_PENDING_EXTERNAL_AUDIT` status.
- **Verifiable Multi-Party Groth16 Ceremony Engine (`internal/zk/mpc_ceremony.go`):**
  - Wrapped `github.com/consensys/gnark/backend/groth16/bn254/mpcsetup` into streaming SHA-3-tracked `InitPhase1` / `ContributePhase1` / `FinalizePhase1` and circuit-specialized `InitPhase2` / `ContributePhase2` / `FinalizePhase2` workflows enforcing power-of-two domain bounds, pairing verification, and `>= 16`-byte beacon challenges.
- **Ceremony Manifest & Runtime Fail-Closed Audit Gate (`internal/zk/ceremony_manifest.go`, `internal/config/config.go`, `internal/node/init_zk.go`, `cmd/node/{zk_audit_cmd.go, zk_ceremony_cmd.go, zk_cmd.go}`):**
  - Added `CeremonyManifest` (`ONX-ZK-CEREMONY-V1`), post-quantum `ML-DSA-65` external auditor attestations (`SignAuditAttestation` with `"OENEXA-ZK-AUDIT-V1:"` domain separation), strict verification of compiled `R1CSDigest`s + on-disk `*.vk` digests + `trusted_audit_pubkeys`, `[zk].require_audit_manifest` / `audit_manifest_path` / `trusted_audit_pubkeys` startup enforcement in `initZK()`, CLI subcommands (`oenexa-node zk audit`, `oenexa-node zk mpc ...`), and [`docs/ZK_CIRCUIT_AUDIT_SPEC.md`](../ZK_CIRCUIT_AUDIT_SPEC.md).
