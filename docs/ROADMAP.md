# Roadmap: `oenexa-node`

## Completed Foundations (v1.x)
- [x] Post-quantum `ML-DSA-65` (FIPS 204) signing, `ML-KEM-768` (FIPS 203) shielded note encryption, and `Argon2id + AES-256-GCM` keystores.
- [x] Deterministic BFT consensus engine with crash-safe signing high-water mark (`validator_hwm.json`) and equivocation slashing.
- [x] `ONXBLK02` LevelDB block/receipt store, `256`-bit Sparse Merkle Trie state root, and metered `wazero` WASM contract execution.
- [x] JSON-RPC 2.0, Coinbase Rosetta v1.4.14, Prometheus metrics/alerts, Kubernetes Kustomize overlays, and standalone `scratch` Docker image.
- [x] Reproducible cross-platform release artifacts (`SHA3SUMS`, `.sha3sum`, ML-DSA-65 `.sig` CLI signing/verification, and tag CI/CD pipeline in `.github/workflows/release.yml`).
- [x] Multi-region validator chaos, network-partition safety/auto-heal, snapshot fast-sync integrity, and sustained soak test campaigns (`make chaos` / `scripts/run-chaos-soak.sh`).
- [x] ZK R1CS audit dossier, streaming Groth16 multi-party trusted setup tooling (`oenexa-node zk audit` / `oenexa-node zk mpc`), and fail-closed ML-DSA-65 audit-manifest gate (`require_audit_manifest`).

## Pre-Mainnet External Gate
- [ ] Independent third-party cryptographic audit execution & public multi-party trusted setup ceremony sign-off before activating production `ShieldedVerifier` (`[zk] enabled = true`).