# OENEXA Node Remediation — Phase 4 (Validators, Staking Sync & Epochs)

> Part of the [Engineering Remediation Plan & Notes](../REMEDIATION_PLAN_AND_NOTES.md).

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
