# ADR 0002: Persistent State Supply Accounting & Turnstile Invariants

- **Status:** Accepted
- **Scope:** `internal/state`, `internal/storage`, `internal/mpt`, `internal/rpc`

## Context

`StateDB.CommitRoot()` and `StateStore.SaveState()` flush modified accounts (`"a:" + addr`) into LevelDB and reset the in-memory `dirty` write buffer. Summing only `dirty` under-reported supply once blocks were committed to disk, while `onxc_getCirculatingSupply` and `onxc_getTotalSupply` reported gross issued curves without subtracting burned EIP-1559 fees.

## Decision

1. Add prefix iteration (`IterPrefix`) across persistent (`levelDBBackend`), in-memory (`mapBackend`), and preview overlay (`readOnlyOverlayBackend`) storage backends.
2. Update `StateDB.TotalTransparentSupply()` and `TotalSupply()` to sum `dirty` entries (shadowing disk) unioned with persisted `"a:"` records plus `shieldedPool`.
3. Track cumulative header `BurnedFees` in `internal/rpc` to expose accurate `gross_circulating_supply_nano`, `burned_fees_nano`, net `circulating_supply_nano`, and `state_supply_nano` while keeping backward-compatible field names.
4. Align `onxc_getStakingInfo.unbonding_period_blocks` directly with `consensus.DefaultUnbondingDelayBlocks` (`100` blocks).

## Consequences

- Supply conservation and Turnstile accounting remain consistent across node restarts, cold reloads, dirty blocks, and EIP-1559 fee burns without altering trie or database key layouts.
