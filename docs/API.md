# ONX Chain API Reference (`v1`, `oenexa-node`)

`oenexa-node` (the **OENEXA** **ONX Chain** node software) exposes an HTTP or native TLS 1.3 server (default `127.0.0.1:8545`) hosting:

1. **JSON-RPC 2.0** (`POST /`) — `onxc_*` native methods plus `eth_*`, `net_*`, `web3_*` aliases
2. **Coinbase Rosetta v1.4.14** Data & Construction APIs
3. **Operational Probes & Telemetry** (`GET /healthz`, `GET /livez`, `GET /readyz`, `GET /api/status`)

---

## Authentication, Security Headers & Rate Limits

- **Bearer Auth (`rpc.auth_token`) & Admin Scope (`rpc.admin_token`):** When configured, non-probe endpoints require `Authorization: Bearer <token>`, and designated administrative methods (`rpc.admin_methods` or diagnostics) can require `rpc.admin_token` independently.
  Verified in constant time (`subtle.ConstantTimeCompare`). Missing or invalid tokens return HTTP `401 Unauthorized` (or JSON-RPC error `-32001` inside batches).
- **Rate Limiting:** Default per-IP token bucket of `100` RPS with burst `250` (`429 Too Many Requests` when exceeded; probes exempted).
- **CORS & Security Headers:** Responses set `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Cache-Control: no-store`. Origins not matching `rpc.cors_origins` are not granted `Access-Control-Allow-Origin`.
- **Request Caps:** Bodies larger than `4 MiB` (`maxRequestBody`) are rejected with HTTP `413` (`-32600`). Batch requests are capped at `100` calls per HTTP request.
- **Stream Caps:** WebSocket (`/ws`) and SSE (`/api/events`) streams enforce a maximum of `16` concurrent subscribers per client IP.
- **JSON-RPC 2.0 `null` Semantics:** Unknown transactions/receipts serialize explicit `"result": null` per JSON-RPC 2.0 specification.

---

## Health & Status Endpoints

| Method & Path | Auth | Success Response | Notes |
|:---|:---|:---|:---|
| `GET /healthz` | None | `200 OK` (`ok`) | Process HTTP liveness check |
| `GET /livez` | None | `200 OK` (`alive`) | Kubernetes `livenessProbe` endpoint |
| `GET /readyz` | None | `200 OK` (`ready`) | Returns `503 Service Unavailable` until chain + LevelDB stores are ready |
| `GET /api/status` | Bearer (if set) | JSON telemetry object | Returns chain height, base fee, peers, mempool size, and node metrics |
| `GET /api/events` | Bearer (if set) | `text/event-stream` | Server-Sent Events stream emitting initial tip and real-time committed `block` payloads |
| `GET /ws` | Bearer + CORS origin | `101 Switching Protocols` | WebSocket (`newHead` frames & `eth_subscribe` / `onxc_subscribe` `["newHeads"]`) |

---

## JSON-RPC 2.0 Methods (`POST /`)

Implemented in `internal/rpc/api.go` and `internal/rpc/quantum_telemetry.go`. Both single requests and JSON-RPC batch arrays are supported.

### Chain & Telemetry

- **`onxc_chainInfo`**: Returns `chain_id`, `chainId`, `network_id`, `height`, `tip_hash`, `tipHash`, `peer_count`, `mempool_len`, `mempool_size`, `validators`, `validator_addr`, `round`, `base_fee`, `baseFee`, `gas_limit`, `gasLimit`, `gas_target_ratio`, `gasTargetRatio`, `version`, `ticker`. (Use `onxc_getCirculatingSupply`, `onxc_getTotalSupply`, or `onxc_getTokenomics` for supply and burned-fee metrics.)
- **`onxc_blockHeight` / `eth_blockNumber`**: Returns the block count including genesis (`uint64`). For count N > 0, the last index is N − 1. See the [height and probe contracts](NODE_CHANGE_GUIDE.md).
- **`eth_chainId`**: Returns hex chain ID (`"0x1"` on mainnet, matching `chain.network_id`).
- **`net_version`**: Returns decimal chain ID string (`"1"` on mainnet).
- **`web3_clientVersion`**: Returns `"Oenexa/v<version>"`.
- **`onxc_getQuantumSecurityReport` / `onxc_getConsensusStatus`**: Reports NIST Category-3 PQC primitives (`ML-DSA-65`, `ML-KEM-768`, `SHA3-256`, `AES-256-GCM`), validator consensus state, `active_validators`, and `shielded_verifier_configured`.

### Blocks & Transactions

- **`onxc_recentBlocks` / `onxc_getLatestBlocks`**: `[count]` -> latest blocks (capped).
- **`onxc_blockByHeight` / `eth_getBlockByNumber`**: `[height]` accepts unsigned integer tokens, decimal or 0x strings and the documented tags. Fractional and exponent forms are rejected. Returns the block header, hash, tx count, and transaction summary.
- **`onxc_blockByHash`**: `[hashHex]` -> block by `32`-byte SHA-3-256 hex hash (requires indexed `BlockStore` for historical lookups beyond RAM window).
- **`onxc_getTransactionByHash` / `eth_getTransactionByHash`**: `[txHashHex]` -> persisted transaction details (`BlockHeight` / sender / amount / nonce / status).
- **`onxc_getTransactionReceipt` / `eth_getTransactionReceipt`**: `[txHashHex]` -> indexed execution receipt (`gasUsed`, `effectiveGasPrice`, `status`, `error`). Fails closed when a block lacks receipt execution metadata instead of fabricating success.
- **`onxc_sendRawTransaction` / `eth_sendRawTransaction`**: `[rawHex]` -> accepts either canonical cross-language `ONXTX01` binary encoding (emitted by `pkg/sdk` and `@oenexa/onx-sdk`) or legacy Go `gob` encoding; validates `ChainID`, signature, state nonce/balance/baseFee (`ValidateTxState`), inserts into mempool, and broadcasts via P2P. Returns `{"tx_hash": "..."}`.
- **`onxc_verifyPayment`**: `[{ "tx_hash", "expected_to", "min_amount_nano", "expected_memo_utf8"?, "expected_memo_hex"?, "min_confirmations"? }]` -> atomic L1 payment finality verifier. Fails closed if receipt is missing, execution reverted, recipient/amount/memo mismatches, or confirmations are below threshold.
- **`onxc_getAddressTransactions`**: `[addressHex, limit?]` -> newest confirmed inbound/outbound/self transactions for `addressHex` (default `25`, max `100`) served via persistent `atx:` index with block-height, confirmations, receipt status, and payment memo metadata.

### Accounts, Staking, Fees & Shielded Status

- **`onxc_getBalance` / `eth_getBalance`**: `[addressHex]` -> `{ "address", "balance_nano_onxc", "balance_nano_str", "balance_onxc" }` (JavaScript/TypeScript clients MUST read `balance_nano_str` as `BigInt` to preserve precision beyond `2^53`).
- **`onxc_getTransactionCount` / `eth_getTransactionCount`**: `[addressHex]` -> `{ "address", "nonce" }`. `address` is the canonical lowercase, `0x`-prefixed 32-byte account address; `nonce` remains the existing unsigned integer JSON number. JavaScript consumers must reject unsafe integers instead of silently rounding.
- **`onxc_call` / `eth_call`**: `[{ "to": "<contractHex>", "data": "<hex>", "from": "<callerHex>", "gasLimit": 500000 }]` -> read-only WASM VM execution on state snapshot (populates caller's live nonce, real committed block height/timestamp, and enforces `ReadOnly=true` so storage writes revert without mutating state).
- **`onxc_feeEstimate`**: Returns `low`, `standard`, and `fast` fee suggestions derived from current tip `base_fee`.
- **`onxc_gasPrice` / `eth_gasPrice`**: Returns current `base_fee` and suggested tip.
- **`onxc_getCirculatingSupply` / `eth_circulatingSupply`**, **`onxc_getTotalSupply` / `eth_totalSupply`**, **`onxc_getTokenomics`**: Real-time committed-tip gross minted (`gross_circulating_supply_nano`), cumulative EIP-1559 burned fees (`burned_fees_nano`, `burned_fees_nano_str`), net circulating supply (`circulating_supply_nano`, `circulating_supply_nano_str`, `circulating_supply_onxc`), live committed+dirty state supply (`state_supply_nano`, `state_supply_nano_str`), and hard supply cap (`max_supply_nano_str`, `max_supply_onxc`). Exact integer cap across 32 halving eras is `99,999,999.969 ONXC` (`10M` premine + `89,999,999.969` rewards <= `100,000,000 ONXC`).
- **`onxc_getShieldedBalance`**: Returns total shielded pool reserve (`shielded_balance_nano_onxc`), `tree_leaf_count`, and `tree_root`.
- **`onxc_getShieldedWitness`**: `[leafIndexOrCommitmentHex]` -> returns `{ "leaf_index", "commitment", "tree_root", "tree_leaf_count", "merkle_path", "verified" }` (`32`-element SHA-3-256 Merkle inclusion proof for building `TxUnshield` / `TxShieldedTransfer` payloads).
- **`onxc_getTurnstileStatus`**: Reports transparent sum, shielded pool, burned fees, and Turnstile conservation invariant status.
- **`onxc_getStakingInfo`**, **`onxc_getDelegations`**, **`onxc_getTotalDelegated`**: Query validator delegation registry (`unbonding_period_blocks` = `100` blocks per `consensus.DefaultUnbondingDelayBlocks`, estimated APY curves, active validators, and account/total delegated amounts).

### Example Requests

```bash
# Check chain status (with optional Bearer token)
curl -s -X POST http://127.0.0.1:8545 \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer ${ONXC_RPC_TOKEN}" \
  -d '{"jsonrpc":"2.0","id":1,"method":"onxc_chainInfo","params":[]}'

# Check account balance
curl -s -X POST http://127.0.0.1:8545 \
  -H "Content-Type: application/json" \
  -d '{"jsonrpc":"2.0","id":2,"method":"onxc_getBalance","params":["0x<64-hex-address>"]}'
```

---

## Coinbase Rosetta v1.4.14 Endpoints

Registered by `internal/rosetta/handler.go`. All Rosetta domain errors return HTTP `500` with structured Rosetta `Error` JSON per v1.4.14 specification; `public_keys` arrays on `/construction/metadata` and `/construction/payloads` follow standard Coinbase Rosetta schema:

- **Data API:**
  - `POST /network/list`
  - `POST /network/status`
  - `POST /network/options` (note `HistoricalBalanceLookup` is `false`; `/account/balance` validates tip height/hash cleanly)
  - `POST /account/balance`
  - `POST /block`
  - `POST /block/transaction`
  - `POST /mempool`
  - `POST /mempool/transaction`
- **Construction API:**
  - `POST /construction/derive` (SHA-3-256 address from `1952`-byte ML-DSA-65 public key)
  - `POST /construction/preprocess`
  - `POST /construction/metadata` (fetches live sender nonce + tip `BaseFee`)
  - `POST /construction/payloads` (generates unsigned transaction + `SigningPayload` bytes)
  - `POST /construction/parse`
  - `POST /construction/combine` (attaches signature and verifies `tx.BasicValidate()` before returning signed blob)
  - `POST /construction/hash`
  - `POST /construction/submit`

The machine-readable schema summary is maintained in [`api/v1/openapi.json`](../api/v1/openapi.json).


## Emitted Domain Events (`com.oenexa.node`)
JSON Schema (`Draft 2020-12`) catalog maintained in [`events/v1/event-catalog.json`](../events/v1/event-catalog.json):
- `com.oenexa.node.block.committed.v1` — Emitted when a new block reaches BFT consensus and commits to the state tree.
- `com.oenexa.node.mempool.tx_admitted.v1` — Emitted when a validated transaction enters the local node mempool.
