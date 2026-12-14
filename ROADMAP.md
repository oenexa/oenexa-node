# Roadmap: `oenexa-node`

## Completed Foundations (v1.x)
- [x] Post-quantum `ML-DSA-65` (FIPS 204) signing, `ML-KEM-768` (FIPS 203) shielded note encryption, and `Argon2id + AES-256-GCM` keystores.
- [x] Deterministic BFT consensus engine with crash-safe signing high-water mark (`validator_hwm.json`) and equivocation slashing.
- [x] `ONXBLK02` LevelDB block/receipt store, `256`-bit Sparse Merkle Trie state root, and metered `wazero` WASM contract execution.
- [x] JSON-RPC 2.0, Coinbase Rosetta v1.4.14, Prometheus metrics/alerts, Kubernetes Kustomize overlays, and standalone `scratch` Docker image.
- [x] Reproducible cross-platform release artifacts (`SHA3SUMS`, `.sha3sum`, ML-DSA-65 `.sig` CLI signing/verification, and tag CI/CD pipeline in `.github/workflows/release.yml`).

## Pre-Mainnet & Next Milestones
- [ ] External cryptographic audit of zero-knowledge circuit + integration of production `ShieldedVerifier` (`StateDB.SetShieldedVerifier`).
- [ ] Multi-region validator chaos, soak, and network-partition resilience campaigns.