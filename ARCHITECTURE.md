# Architecture Specification: oenexa-node

`oenexa-node` is the sovereign Layer-1 Post-Quantum blockchain full node and validator client for **ONXC** (`github.com/oenexa/oenexa`).

## Subsystem Architecture

```mermaid
flowchart TB
    CLI["cmd/node & cmd/oenexa-cli"] --> Node["internal/node (Lifecycle & slog JSON)"]
    Node --> Config["internal/config (TOML)"]
    Node --> Keystore["internal/keystore (Argon2id + AES-256-GCM)"]
    Node --> Consensus["internal/consensus (BFT Engine & Persistent Signer)"]
    Node --> Mempool["internal/mempool (Bounded Priority Heaps + RBF)"]
    Node --> State["internal/state (StateDB & EIP-1559 Execution)"]
    Node --> VM["internal/vm (wazero + Deterministic Fuel Metering)"]
    Node --> P2P["internal/p2p (libp2p GossipSub + /24 Gater)"]
    Node --> Sync["internal/sync (Stream IBD + Full Validation)"]
    Node --> RPC["internal/rpc + internal/rosetta (HTTP API & Probes)"]
    Node --> Metrics["internal/metrics (Prometheus)"]
    Node --> Upgrade["internal/upgrade (SHA-3-256 & ML-DSA-65 Releases)"]
    State --> MPT["internal/mpt (256-bit SMT)"]
    State --> Shielded["internal/shielded (ML-KEM-768 Notes + Turnstile)"]
    Node --> Storage["internal/storage (LevelDB ONXBLK02 & StateStore)"]
    MPT --> Storage
```

For full wire specifications and cryptographic invariants, see [`docs/PROTOCOL.md`](docs/PROTOCOL.md) and [`docs/adr/`](docs/adr/).

> Note: [`cmd/onx-wallet-wasm`](cmd/onx-wallet-wasm/) includes a non-WASM stub entrypoint (`main_stub.go`) so cross-platform `go build ./...` succeeds cleanly alongside `GOOS=js GOARCH=wasm` client wallet builds.
