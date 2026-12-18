# ONX Chain (`oenexa-node`) ZK Circuit Audit & Multi-Party Trusted Setup Specification

**Status:** Software Tooling, R1CS Audit Diagnostics & Fail-Closed Attestation Gate Shipped (`Phase 7.10`)  
**External Pre-Mainnet Gate:** **OPEN** — Requires independent human third-party cryptographic audit sign-off and public multi-party ceremony execution before activating `[zk] enabled = true` in production.

---

## 1. Purpose & Fail-Closed Policy

ONX Chain uses BN254 Groth16 SNARKs (`github.com/consensys/gnark v0.16.5`) for confidential shielded pool transitions (`internal/zk/shielded_circuits.go`) and optional L2 rollup validity steps (`internal/zk/rollup_circuit.go`).

To enforce a strict fail-closed posture:
1. `[zk] enabled` defaults to `false` across `config.Default()` and all shipped node configurations.
2. When `enabled = true` and any of `[zk] require_audit_manifest = true`, `audit_manifest_path`, or `trusted_audit_pubkeys` is configured, `internal/node/init_zk.go` refuses to start the shielded verifier unless:
   - A valid `ceremony_manifest.json` (`ONX-ZK-CEREMONY-V1`) is loaded within bounded size limits.
   - All compiled R1CS circuit digests (`R1CSDigestSHA3`) match the current `oenexa-node` source code.
   - All on-disk `*.vk` files match `ShieldedBundleVKSHA3`, per-circuit `VKSHA3`, and optional `[zk] verifying_key_sha3`.
   - At least `2` independent MPC contributors (`MinMPCContributors = 2`) and a `>= 16`-byte beacon challenge (`MinMPCBeaconBytes = 16`) are recorded for Phase 1 and Phase 2 when `require_audit_manifest = true`.
   - At least one valid `ML-DSA-65` external auditor attestation signature over `"OENEXA-ZK-AUDIT-V1:<canonical_manifest_sha3>|<auditor>|<report_sha3>|<signed_at_unix>"` verifies under `trusted_audit_pubkeys`.

---

## 2. Circuit Inventory (Reproducible via `oenexa-node zk audit`)

| Circuit | File | Domain Tags | Constraints | Public / Secret / Internal | Min Phase 1 `N` | Unconstrained Wires |
|---|---|---|---:|---|---:|---|
| `shield` | `internal/zk/shielded_circuits.go` | `102, 104` | `3,041` | `7 / 3 / 3,038` | `4,096` | `clean` |
| `unshield` | `internal/zk/shielded_circuits.go` | `101, 102, 103, 105` | `5,353` | `10 / 3 / 5,349` | `8,192` | `clean` |
| `transfer` | `internal/zk/shielded_circuits.go` | `101, 102, 103, 106` | `6,019` | `8 / 7 / 6,014` | `8,192` | `clean` |
| `rollup_tx` | `internal/zk/rollup_circuit.go` | `107, 109, 110` | `110,970` | `4 / 94 / 110,468` | `131,072` | `clean` |

* Minimum shared Phase 1 FFT domain `N` covering shielded-only circuits: `8192`.
* Minimum shared Phase 1 FFT domain `N` covering all four circuits (including L2 validity rollup): `131072`.
* Canonical verified dossier digest (`oenexa-node zk audit`, report SHA-3-256 `3904bc10168b2562f66ba297eda9eb36b13cca64cb758b1297a8a3f9a4961917`):
  - `shield` R1CS prefix: `eb55f0fe848bef2f` (`3` probes passed)
  - `unshield` R1CS prefix: `87206ddcf4620834` (`3` probes passed)
  - `transfer` R1CS prefix: `e9a875db1171c266` (`3` probes passed)
  - `rollup_tx` R1CS prefix: `90aa13712fe59038` (`3` probes passed)
  - Status: `INTERNAL_R1CS_VERIFIED_PENDING_EXTERNAL_AUDIT` (`[zk] enabled = false` remains fail-closed in production).

Run the reproducible local R1CS dossier and automated adversarial witness probes:
```bash
oenexa-node zk audit --json --out dist/zk-audit-dossier.json
```

---

## 3. Multi-Party Trusted Setup Workflow (`oenexa-node zk mpc`)

ONX uses `github.com/consensys/gnark/backend/groth16/bn254/mpcsetup` (Bowe–Gabizon–style Phase 1 Powers-of-Tau + circuit-specific Phase 2 with hash-chained update proofs and pairing ratio checks):

### Phase 1 (Shared Powers of Tau)
```bash
# Coordinator initializes N=8192 (shielded only) or N=131072 (including rollup_tx):
oenexa-node zk mpc init-phase1 --domain-n 131072 --out phase1_000.mpc

# Each independent participant downloads the latest transcript, mixes fresh OS CSPRNG entropy,
# publishes challenge_hex out-of-band, and forwards only phase1_00i.mpc:
oenexa-node zk mpc contribute-phase1 --in phase1_000.mpc --out phase1_001.mpc
oenexa-node zk mpc contribute-phase1 --in phase1_001.mpc --out phase1_002.mpc

# After the final contributor commits, evaluate a public randomness beacon (e.g. future drand pulse)
# and verify the full pairing chain into commons.srs + phase1.json:
oenexa-node zk mpc finalize-phase1 \
  --domain-n 131072 \
  --beacon-hex <beacon_32byte_hex> \
  --contrib phase1_001.mpc --contrib phase1_002.mpc \
  --out commons.srs --summary phase1.json
```

### Phase 2 (Per-Circuit Specialization: `shield`, `unshield`, `transfer`, `rollup_tx`)
```bash
for CIRCUIT in shield unshield transfer rollup_tx; do
  oenexa-node zk mpc init-phase2 --circuit "$CIRCUIT" --commons commons.srs --out "${CIRCUIT}_000.mpc"
  oenexa-node zk mpc contribute-phase2 --in "${CIRCUIT}_000.mpc" --out "${CIRCUIT}_001.mpc"
  oenexa-node zk mpc contribute-phase2 --in "${CIRCUIT}_001.mpc" --out "${CIRCUIT}_002.mpc"
  oenexa-node zk mpc finalize-phase2 \
    --circuit "$CIRCUIT" --commons commons.srs \
    --beacon-hex <beacon_32byte_hex> \
    --contrib "${CIRCUIT}_001.mpc" --contrib "${CIRCUIT}_002.mpc" \
    --out-dir ./zk-ceremony-keys --summary "phase2_${CIRCUIT}.json"
done
```

### Assemble Manifest, Record External Auditor Sign-Off & Verify
```bash
oenexa-node zk mpc build-manifest \
  --chain-id 1 --network mainnet \
  --phase1 phase1.json \
  --phase2 phase2_shield.json \
  --phase2 phase2_unshield.json \
  --phase2 phase2_transfer.json \
  --phase2 phase2_rollup_tx.json \
  --key-dir ./zk-ceremony-keys \
  --out ./zk-ceremony-keys/ceremony_manifest.json

# Run by the independent audit firm over their published SHA-3-256 report digest:
oenexa-node zk mpc attest-audit \
  --manifest ./zk-ceremony-keys/ceremony_manifest.json \
  --auditor "IndependentCryptoAudit" \
  --report-sha3 <64hex_sha3_of_audit_pdf> \
  --report-url "https://..." \
  --pubkey-hex <auditor_mldsa65_pubkey_hex> \
  --privkey-file /secure/airgapped/auditor.key

# Reproducible verification check before node deployment:
oenexa-node zk mpc verify-ceremony \
  --dir ./zk-ceremony-keys \
  --audit-pubkeys <auditor_mldsa65_pubkey_hex> \
  --require-audit --verify-rollup
```

---

## 4. Production Validator `[zk]` Configuration (Only After External Sign-Off)

```toml
[zk]
enabled = true
verifying_key_dir = "zk-keys"
verifying_key_sha3 = "<shielded_bundle_vk_sha3>"
require_audit_manifest = true
audit_manifest_path = "zk-keys/ceremony_manifest.json"
trusted_audit_pubkeys = ["<auditor_mldsa65_pubkey_hex>"]
```

---

## 5. External Auditor Review Checklist

1. **Field & Domain-Separation Safety (`internal/zk/codec.go`):**
   - Canonical BN254 `Fr` reduction enforcement (`Bytes32ToCanonicalFr`, `ValidateCanonicalScalar`) prevents modular aliasing nullifier collisions (`nf + r`).
   - All MiMC invocations prepend distinct domain separation tags (`101..110`) and arity checks (`HashFields`).
2. **Shielded Pool Soundness (`internal/zk/shielded_circuits.go`, `shielded_verifier.go`):**
   - `ShieldCircuit` binds hidden `OwnerHash`, `Rho`, `Rcm` to `Commitment` and binds public `Amount`, `Sender`, `ChainID` into `BindDigest`.
   - `UnshieldCircuit` proves `SpendingKey` ownership (`OwnerHash`), note preimage opening, nullifier derivation, and binds `Root`, `Recipient`, `ChainID`.
   - `ShieldedTransferCircuit` enforces value conservation (`InValue == OutValue`) under identical 64-bit value domain bounds across input and output commitments.
3. **Rollup Transition Soundness (`internal/zk/rollup_circuit.go`, `rollup_service.go`):**
   - Sequential 3-step SMT root progression (`PreRoot -> midSenderRoot -> midRecvRoot -> PostRoot`) checks exact 24-level Merkle inclusion/exclusion paths, nonce increments, self-transfer invariants, fee conservation, and canonical `ToBinary(64)` range checks preventing BN254 scalar wraparound minting.
4. **Ceremony & Attestation Integrity (`internal/zk/mpc_ceremony.go`, `ceremony_manifest.go`):**
   - Subgroup-checked key serialization (`MarshalVerifyingKey` / `UnmarshalVerifyingKey`), Phase-1 `VerifyPhase1` & Phase-2 `VerifyPhase2` pairing checks, R1CS digest pinning, and post-quantum `ML-DSA-65` auditor attestations.
