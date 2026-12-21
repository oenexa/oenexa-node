# OENEXA Node Remediation — Phase 6 (Snapshot Fast-Sync, Pruning & Chain CLI)

> Part of the [Engineering Remediation Plan & Notes](../REMEDIATION_PLAN_AND_NOTES.md).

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
