# ONX Chain Cross-Chain Bridge, Wrapped ONXC & DEX Architecture Specification

> **Status:** ARCHITECTURE SPECIFICATION & IMPLEMENTATION BLUEPRINT (**LIVE DEPLOYMENT BLOCKED** pending explicit custody-model authorization and independent 3rd-party bridge/contract audit).
> **Repository Scope:** `oenexa-node` (Layer-1), `oenexa-contracts` (EVM Solidity), `oenexa-liquidity` (AMM math & double-entry ledger).

---

## 1. Current Ecosystem Inventory (Avoiding False Assumptions)

1. **`internal/rollup/l1_bridge.go` (`oenexa-node`)** is an **in-memory L1/L2 rollup batch verification prototype**, NOT an external cross-chain asset bridge.
2. **`cmd/onx-wallet-wasm/wallet_bridge.go` (`oenexa-node`)** is the **browser WASM ML-DSA-65 wallet signing bridge**, NOT an asset bridge.
3. **`contracts/ONXCToken.sol` (`oenexa-contracts`)** is a standalone fixed-cap ERC-20 token (18 decimals, owner-mintable up to `100,000,000` cap, EIP-2612 permit). It has **no native ONX Chain lock-and-mint escrow backing** and MUST NOT be misrepresented as bridge-backed native ONXC.
4. **`contracts/OenexaProofOfReserves.sol` (`oenexa-contracts`)** is an ECDSA-signed off-chain auditor solvency attestation registry — useful for continuous solvency monitoring, NOT a trustless cross-chain message verifier.
5. **`contracts/WrappedONXC.sol` (`oenexa-contracts`)** is a dedicated, role-separated 18-decimal ERC-20 bridge token (`wONXC`) engineered specifically for 1:1 native ONXC backing with exact `10^9` scaling (`1 nano-ONXC = 1,000,000,000 wONXC wei`), per-tx & per-epoch rate limits, replay-protected `mintFromNative(nativeDepositId, ...)`, and dust-rejecting `burnToNative(amountWei, nativeRecipient)`.

---

## 2. Bridge Architecture Comparison & Trade-Off Analysis

ONX Chain signs blocks and BFT commit certificates using **NIST FIPS 204 ML-DSA-65** (`1952`-byte public keys, `3309`-byte signatures) and **SHA-3-256** (`FIPS 202`, distinct from Ethereum's Keccak-256).

| Architecture Option | Verification Mechanism | Security Model & Assumptions | EVM Gas / Engineering Feasibility | Recommendation |
|:---|:---|:---|:---|:---|
| **A. Direct On-Chain Light Client** | Verify ONX Chain BFT header + `>2/3` ML-DSA-65 `CommitVotes` + SHA-3-256 SMT Merkle proof on destination EVM chain (or via ZK-SNARK proof of ML-DSA-65 quorum) | Minimizes trust to ONX Chain BFT consensus (`< 1/3` Byzantine stake) + ZK soundness (if ZK-wrapped) | Raw ML-DSA-65 verification in Solidity is prohibitive (`~10M+` gas per sig); requires audited ZK-proof-of-consensus (e.g. Groth16/Plonk proving ML-DSA-65 quorum + SHA-3-256 SMT inclusion) — **long-term Phase 2 target** | Target end-state after ZK circuit audit & MPC ceremony |
| **B. Validator-Attested Multi-Sig / Threshold ECDSA (TSS/MPC)** | `t-of-n` (e.g. `>= 2/3` independent validator / institutional HSM signers) attest finalized ONX Chain deposits (`CommitVotes` + finality depth) using secp256k1 signatures verified on EVM, and ML-DSA-65 threshold/multi-sig authorizing native escrow releases on ONX Chain | Trust relies on `< t` compromised/colluding bridge guardians; strictly stronger than single EOA minter; fully auditable on-chain via `mintFromNative` deposit IDs & `OenexaProofOfReserves` | Low gas on EVM (`ecrecover` / `Safe` / TSS); compatible with existing `WrappedONXC.sol` `bridge` role set to audited multi-sig / TSS verifier contract | **Recommended Phase 1 architecture** (strictly bounded by per-tx/per-epoch rate limits, timelocks, and emergency pause) |
| **C. Single Centralized Custodian / Relayer** | Single hot key mints/burns | Single point of catastrophic failure; unacceptable as a trustless bridge | Trivial | **REJECTED** (prohibited by security policy) |

---

## 3. Native ONX Chain Escrow Design: Native L1 Module vs. WASM Contract

Inspection of `internal/vm/host.go` reveals that `OenexaVM` (`wazero`) currently exposes **12 minimal host functions**:
- `onxc_storage_read(u32) -> u64`, `onxc_storage_write(u32, u64)` (32-bit slot keys, 64-bit scalar values only)
- `onxc_caller`, `onxc_value`, `onxc_block_height`, `onxc_block_timestamp`, `onxc_log`, `onxc_revert`
- Calldata is `[]uint64` scalars only; **no native value-transfer host call (`onxc_transfer`), no ML-DSA-65/SHA-3-256 precompiles, no structured event topics, and no cross-contract calls**.

**Architectural Conclusion:**
- Native ONXC bridge escrow **MUST be implemented as a first-class native Layer-1 state-transition module** (or wait until `OenexaVM` gains byte-addressed storage, value transfers, and crypto precompiles).
- Implementing escrow as a native L1 transaction type (`TxBridgeLock` / `TxBridgeUnlock`) provides:
  - Atomic balance debit/credit into a dedicated protocol escrow account (`StateDB`) with exact integer accounting.
  - Deterministic `deposit_id = SHA-3-256(chain_id || block_height || tx_hash || log_index)` stored in `StateDB` for replay prevention.
  - Multi-validator `m-of-n` ML-DSA-65 attestation verification on `TxBridgeUnlock`, per-epoch withdrawal caps, and governance pause flags.
  - **Invariant:** `EscrowAccountBalanceNano >= TotalWrappedONXCSupplyWei / 10^9` at all finalized checkpoints.
- **Status:** Native L1 escrow transaction types are **intentionally NOT activated** until the bridge custody architecture (Option A vs Option B) and destination EVM chain (e.g., Ethereum Mainnet / Arbitrum / Base) receive explicit executive & security sign-off.

---

## 4. Wrapped ONXC Specification (`oenexa-contracts/contracts/WrappedONXC.sol`)

- **Token:** `Wrapped ONXC` (`wONXC`), ERC-20 standard, **18 decimals** (`DECIMAL_SCALE = 10^9`).
- **Exact Unit Conversion:**
  - `1 native base unit (1 nano-ONXC)` = `1,000,000,000 wrapped base units (10^9 wONXC wei)`.
  - `MAX_SUPPLY = 100,000,000 * 10^18` (strictly capped at native ONXC `MaxSupply`).
  - `burnToNative(amountWei, nativeRecipient)` **reverts** if `amountWei % 1e9 != 0` (prevents silent fractional dust loss on redemption) and requires a non-zero 32-byte ONX Chain `nativeRecipient`.
- **Role Separation (Least Privilege):**
  - `admin` (2-step transfer `transferAdmin` / `acceptAdmin`): configures `bridge`, `pauser`, and rate limits (`maxMintPerTx`, `maxMintPerEpoch`).
  - `bridge` (MUST be an audited threshold verifier / multi-sig contract, NEVER a single hot relayer EOA): exclusive caller of `mintFromNative(bytes32 nativeDepositId, address to, uint256 nativeAmountNano)`.
  - `pauser` (dedicated guardian / automated circuit breaker): can call `pause()` immediately; only `admin` can `unpause()`.
- **Replay & Rate-Limit Controls:**
  - `processedNativeDeposits[nativeDepositId]` mapping rejects duplicate mints permanently.
  - Per-transaction cap + sliding 24-hour epoch cap (`EPOCH_DURATION = 1 days`) limit blast radius in a bridge-key compromise scenario.

---

## 5. Relayer Architecture, Monitoring & Emergency Shutdown

Relayers MUST remain **stateless message forwarders** with zero unilateral minting authority:
1. **Deposit Path (ONX -> EVM):** Watch finalized ONX blocks (`onxc_blockByHeight` + `VerifyCommitCertificate` >2/3 quorum + safety confirmation depth) -> collect `t-of-n` guardian/validator attestations -> submit idempotently to EVM bridge verifier -> `WrappedONXC.mintFromNative`.
2. **Withdrawal Path (EVM -> ONX):** Watch `BurnedToNative` events on EVM past reorg finality (e.g., Ethereum finalized epoch = 2 epochs / ~12.8 min) -> collect `t-of-n` ML-DSA-65 attestations -> submit `TxBridgeUnlock` on ONX Chain.
3. **Persistence & Recovery:** Persist monotonic `(source_chain_id, last_finalized_block, processed_event_ids)` checkpoints in WAL-backed storage; replay idempotently on restart.
4. **Mandatory Prometheus Metrics & Alerts:**
   - `onxc_bridge_pending_transfers`, `onxc_bridge_failed_transfers_total`, `onxc_bridge_relay_latency_seconds`
   - `onxc_bridge_escrow_nano`, `onxc_bridge_wrapped_supply_nano`, `onxc_bridge_reserve_delta_nano` (critical alert if `wrapped_supply_nano > escrow_nano` -> trigger automated `pauser.pause()`!).
5. **Emergency Shutdown:** Calling `WrappedONXC.pause()` + halting native L1 unlock freezes both sides immediately while preserving on-chain balances for forensic reconciliation.

---

## 6. Decentralized Exchange (DEX) Evaluation: Option A vs. Option B

| Criterion | Option A: Native DEX on ONX Chain | Option B: Wrapped ONXC (`wONXC`) on External EVM DEX |
|:---|:---|:---|
| **VM Compatibility** | `OenexaVM` currently lacks token standards, byte-addressed storage, value transfer host calls, and cross-contract calls; Solidity contracts CANNOT execute on ONX Chain | `WrappedONXC.sol` and hardened `OenexaLiquidityPool.sol` (or Uniswap v2/v3 on Ethereum/Arbitrum/Base) are natively EVM-compatible |
| **Available Stablecoin & Quote Liquidity** | Requires bootstrapping native stablecoins/bridges on ONX Chain first | Immediate access to deep USDC/USDT/ETH liquidity on established EVM venues |
| **Security & Maintenance Burden** | High (requires expanding L1 VM host ABI + auditing new WASM AMM from scratch) | Lower (reuse audited Uniswap v2/v3 routers or audited `OenexaLiquidityPool.sol`) |
| **Prerequisite** | L1 VM v2 upgrade + native asset standards | Approved & audited Cross-Chain Bridge + `WrappedONXC` deployment |

**Recommendation:**
- **Short-to-Medium Term (Option B):** Once the bridge and `WrappedONXC.sol` pass external audit and explicit governance authorization, pair `wONXC / USDC` (or `wONXC / USDT`) on an established audited EVM DEX (or hardened `OenexaLiquidityPool.sol` in `oenexa-contracts`, which now includes `nonReentrant`, `MINIMUM_LIQUIDITY` lock, `removeLiquidity`, `deadline`, slippage bounds, actual balance-delta accounting, and constant-product `k` invariant checks).
- **Hard Rule:** **NEVER** deploy `WrappedONXC`, `OenexaLiquidityPool`, or fund public liquidity pools without explicit multi-sig governance authorization and completed external audits.
