# Events Specification: `oenexa-node`

> **Domain:** `com.oenexa.node`  
> **Schema Standard:** JSON Schema (`Draft 2020-12`)

## Emitted Events

- `com.oenexa.node.block.committed.v1` — Emitted when a new block reaches BFT consensus and commits to the state tree.
- `com.oenexa.node.mempool.tx_admitted.v1` — Emitted when a validated transaction enters the local node mempool.

Detailed schemas are maintained in [`events/v1/event-catalog.json`](events/v1/event-catalog.json).