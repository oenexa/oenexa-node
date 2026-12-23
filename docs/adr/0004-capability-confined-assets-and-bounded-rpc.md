# ADR 0004: Capability-Confined Asset Serving and Bounded RPC / Rosetta Validation

- **Status:** Accepted
- **Scope:** `internal/rpc`, `internal/rosetta`, `internal/storage`

## Context

Node RPC, WebAssembly asset serving, and Rosetta Data endpoints sit directly on untrusted network boundaries. Prior implementations contained several DoS and input-boundary weaknesses:

1. `/wasm/*` asset serving joined filenames into a filesystem path rather than using a directory-capability boundary (`gosec` G703).
2. The per-IP RPC rate limiter (`buckets`) grew unboundedly under rotating source IPs, risking memory exhaustion.
3. Block-by-hash and transaction-by-hash lookups could fall back to full O(height) linear scans when an index missed or no block store was attached.
4. `onxc_verifyPayment` accepted zero hashes, zero recipient addresses, and unbounded memo payloads.
5. Rosetta Data handlers assumed non-nil `engine`/`state` dependencies in routes where nil-dependency checks were inconsistent, and read unbounded or inconsistently capped request bodies.

## Decision

1. **Capability-confined static WASM asset reads:** Serve `/wasm/*` exclusively through `os.OpenRoot(dir)` and `root.Open(asset.filename)` mapped from an allowlisted `wasmAssetSpec` table.
2. **Bounded RPC rate-limiter buckets and fallback scans:** Cap `Server.buckets` at `maxRateLimitBuckets = 10_000`, pruning entries inactive past `rateLimitStaleAge` and evicting the oldest bucket when still at capacity. Remove O(height) linear fallback scans in `blockByHash` and bound `getTransactionByHash` when `blockStore == nil` to `consensus.MaxInMemoryChainBlocks`.
3. **Fail-closed RPC & Rosetta boundary validation:** Reject zero `tx_hash`, zero `expected_to`, and memo fields exceeding `core.MaxTxDataSize` in `onxc_verifyPayment` with `-32602` (`CodeInvalidParams`). Reject Rosetta request bodies above `maxRosettaRequestBody` (4 MiB) cleanly and guard all nil `Handler` engine/tx accesses.
4. **Atomic stage cleanup in storage recovery:** Consolidate `RestoreBackup` staging cleanup into a single helper to prevent leaked descriptors or divergent error paths.

## Consequences

- Memory growth in the RPC rate limiter is strictly bounded under spoofed or rotating client IPs.
- Expensive linear chain scans cannot be triggered by unindexed RPC hash queries.
- Malformed payment-verification or Rosetta payloads fail deterministically without panics or excess allocations.
