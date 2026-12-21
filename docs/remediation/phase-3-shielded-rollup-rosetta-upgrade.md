# OENEXA Node Remediation — Phase 3 (Shielded, Rollup, Rosetta & Upgrades)

> Part of the [Engineering Remediation Plan & Notes](../REMEDIATION_PLAN_AND_NOTES.md).

## 4. Phase 3 Detailed Implementation Notes

### 4.1 Shielded Proof Bundles, Asymmetric Disclosure & Turnstile Guards (`internal/shielded/`, `internal/state/`)
* **`internal/shielded/{proof.go, turnstile.go, note.go, tree.go, viewingkey.go}` & `internal/state/shielded_verifier.go`:**
  * Added structured `ONXZK1` binary witness codecs (`EncodeShieldData`/`DecodeShieldData`, `EncodeUnshieldData`/`DecodeUnshieldData`, `EncodeTransferData`/`DecodeTransferData`) and `state.NewStrictShieldedVerifier(zkHook)` verifying note commitment bindings, `VerifyWitness` inclusion against `CommitmentTreeRoot()`, unique non-zero nullifiers, amount conservation (`witness.Value == tx.Amount`), and optional external SNARK/STARK `ZKCircuitVerifier` hooks (preserving `nil` default fail-closed mode).
  * Added ML-DSA-65 signed `AsymmetricPaymentProof` (`CreateAsymmetricPaymentProof` / `VerifyAsymmetricPaymentProof`) bound to opened `(Rho, Rcm, RecipientPK, Value)` so viewing-key holders cannot fabricate disclosure proofs; updated `VerifyPaymentProof` to use `subtle.ConstantTimeCompare` and non-zero checks.
  * Guarded `Turnstile.Shield`, `Turnstile.Unshield`, and `Turnstile.VerifyInvariant` with `bits.Add64` overflow checks, handled `aes.NewCipher`/`cipher.NewGCM` errors explicitly in `note.go`, zeroed shared secrets, and fixed `uint64` index bounds checks in `tree.go`.

### 4.2 Rollup Gas Settlement, Strict Nonces, Overflow Queue & L1 Bridge (`internal/rollup/`)
* **`internal/rollup/sequencer.go`:** Enforced strict sequential L2 nonces (`tx.Nonce == sender.Nonce`, ordering consecutive ready nonces cleanly across out-of-order arrivals), implemented checked `bits.Mul64(tx.GasLimit, tx.GasPrice)` gas deduction and optional `SetFeeCollector` payout, isolated batch execution inside a disposable `l2State.Snapshot()` committed only after batch signing succeeds, and preserved unexecuted future-nonce and `MaxBatchTxs` overflow transactions cleanly in `s.mempool`.
* **`internal/rollup/{l1_bridge.go, forced_inclusion.go}`:** Added permissionless `ForceTransaction` censorship protection (`SetForcedInclusionWindow`, rejecting non-compliant sequencer batches past deadline), duplicate `batch.Hash()` replay rejection, and configurable dispute/finality windows (`SetChallengeWindow`, `AdvanceL1Block`, `ChallengeBatch`, `FinalizedRoot`).

### 4.3 Rosetta Precision, Bilateral Zero-Sum & `/construction/parse` (`internal/rosetta/`)
* **`internal/rosetta/{handler.go, construction_api.go, construction_parse.go}`:** Replaced `float64` JSON decoding in `readBody` and `/construction/payloads` with `json.Decoder.UseNumber()` and exact 64-bit integer parsers (`parseMetadataUint64`, `parseMetadataInt64`), preserving values `> 2^53` (including high nonces and nanosecond timestamps).
* Implemented `validateTransferOperations` using exact `math/big.Int` sum checks (`sum == 0`, strict `ONXC` 9-decimal currency checks, sender/pubkey address consistency) across `/construction/preprocess` and `/construction/payloads`, checked `bits.Mul64` in `/construction/metadata`, and registered `POST /construction/parse` (validating unsigned/signed transactions and emitting zero-sum bilateral operations + signers).

### 4.4 Binary Upgrade HTTPS, Timelock Overflow & Pre-Apply Shutdown (`internal/upgrade/`, `internal/node/`)
* **`internal/upgrade/{release.go, downloader.go, manager.go, scheduler.go}`:** Added `validateUpgradeURL` & `newSecureHTTPClient` enforcing HTTPS for all non-loopback release/download/signature endpoints (and blocking HTTPS-to-HTTP redirects), added `RequireSignedReleases` policy enforcement, fixed `uint64` timelock wraparound in `Scheduler.AddProposal` (`p.TargetHeight < s.currentHeight || p.TargetHeight - s.currentHeight < s.minActivationDelay`), guarded nil proposals, and added `PreApplyHook`.
* **`internal/node/{node.go, init_network.go}`:** Wired `PreApplyHook: n.closeForUpgrade` and `RequireSignedReleases: n.cfg.Upgrade.AutoApply` so RPC, P2P, WASM VM, and LevelDB databases close without `WaitGroup` self-deadlock immediately before binary replacement/re-exec.
