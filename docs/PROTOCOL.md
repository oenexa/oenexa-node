# ONX Protocol Specification (`v1`)

This document specifies the wire formats, cryptographic primitives, execution rules, and consensus invariants of **ONX Chain** (OENEXA ecosystem), **ONX Network**, and the **ONXC** native coin as implemented in `oenexa-node`. Every value below reflects the executable Go code in `internal/`.

---

## 1. Chain & Coin Parameters

| Parameter | Value | Source |
|:---|:---|:---|
| Coin Name | `Open Network for the Next Generation Coin` | `internal/core/types.go` |
| Ticker | `ONXC` | `internal/core/types.go` |
| Decimals / Atomic Unit | `9` (`1 ONXC = 1_000_000_000` `NanoONXC`) | `internal/core/types.go` |
| Hard Supply Cap (`MaxSupply`) | `100_000_000 * OneONXC` (`10^17` nano-ONXC) | `internal/core/types.go` |
| Genesis Premine (`GenesisPremine`) | `10_000_000 * OneONXC` (`TreasuryAllocation` `5M`, `LiquidityReserve` `3M`, `StakingBootstrap` `2M`) | `internal/core/tokenomics.go`, `internal/core/genesis.go` |
| Initial Block Reward | `45 * OneONXC` (height 0 = `0`, halving every `HalvingInterval = 1_000_000` blocks; zero after era 32) | `internal/core/tokenomics.go` |
| Target Block Interval | `2s` (`BlockInterval = 2 * time.Second`, `BlockIntervalSec = 2`) | `internal/consensus/engine.go`, `internal/core/types.go` |
| Protocol Version | `1` (`ProtocolVersion`) | `internal/core/types.go` |
| Default Mainnet Chain ID | `1` (`core.ChainID`); configurable per network (`network_id = 2` testnet, `1337` local/docker devnet) | `internal/core/types.go`, `internal/config/config.go` |

---

## 2. Cryptographic Primitives & Key Derivation

OENEXA uses standard reviewed Go and Cloudflare CIRCL libraries with zero custom cryptography:

- **Digital Signatures:** `ML-DSA-65` (FIPS 204 via `github.com/cloudflare/circl/sign/mldsa/mldsa65`)
  - `PublicKeySize = 1952` bytes, `PrivateKeySize = 4032` bytes, `SignatureSize = 3309` bytes, `SeedSize = 32` bytes (`internal/crypto/wallet.go`)
- **Hash Function:** `SHA-3-256` (FIPS 202 via `crypto/sha3`), `32`-byte digests and addresses (`Address = SHA3-256(PublicKey)`)
- **Shielded Note Encryption:** `ML-KEM-768` (FIPS 203 via `github.com/cloudflare/circl/kem/mlkem/mlkem768`) paired with `AES-256-GCM` (`internal/shielded/note.go`)
- **Backup & Keystore KDF:**
  - Recoverable backups (`GenerateRecoverableWallet` / `RecoverWalletFromBackup`) bind a `32`-byte entropy seed with a `4`-byte SHA-3-256 checksum and derive the ML-DSA-65 seed via `HKDF-SHA3-256` (`golang.org/x/crypto/hkdf`).
  - Encrypted keystore files (`internal/keystore`) use `Argon2id` (`Memory = 64 * 1024` KiB, `Time = 3`, bounded on decrypt to `Memory <= 1 GiB` and `Time <= 64`) + `AES-256-GCM` with `fsync`-before-rename writes and public-key integrity verification.

---

## 3. Transactions & Canonical Hashing

Supported transaction types (`internal/core/types.go`):

| Type Constant | Byte | Gas Baseline | Description |
|:---|:---|:---|:---|
| `TxTransfer` | `0x01` | `21` (`GasTransfer`) | Transparent value transfer |
| `TxDeploy` | `0x02` | `5_000` (`GasDeploy`) | WASM smart contract deployment (`_init` optional) |
| `TxCall` | `0x03` | `500` (`GasCall`) | WASM contract invocation |
| `TxStake` | `0x04` | `100` (`GasStake`) | Validator delegation stake |
| `TxUnstake` | `0x05` | `100` (`GasUnstake`) | Validator delegation withdrawal |
| `TxShield` | `0x06` | `50` (`GasShield`) | Transparent to shielded pool deposit |
| `TxUnshield` | `0x07` | `100` (`GasUnshield`) | Shielded pool to transparent withdrawal |
| `TxShieldedTransfer` | `0x08` | `150` (`GasShieldedTransfer`) | Shielded-to-shielded note transfer |

### Validation & Replay Protection

- **Canonical `signingPayload()` (`internal/core/transaction.go`):** Big-endian concatenation of `Version` (1B), `Type` (1B), `ChainID` (8B), `Nonce` (8B), `From` (32B), `To` (32B), `Amount` (8B), `GasLimit` (8B), `GasPrice` (8B), `Timestamp` (8B canonical two's-complement bit representation), `uint32(len(Data))` (4B), `Data`, and `PublicKey`.
- **Transaction Hash:** `SHA3-256(signingPayload() || Signature)`.
- **Stateless Validation (`BasicValidate` / `ValidateForChain(expectedChainID)`):**
  - Requires `Version == 1`, valid `TxType`, `ChainID > 0` matching the local node's `network_id`, `len(Data) <= MaxTxDataSize` (`1 MiB`), `GasLimit > 0`, `GasPrice >= MinGasPrice` (`1`), no `GasLimit * GasPrice` `uint64` overflow, `Timestamp > 0`, exact ML-DSA-65 public key & signature lengths, `SHA3-256(PublicKey) == From`, valid ML-DSA-65 signature, and matching hash.
- **Stateful Execution (`internal/state/transition.go`):**
  - Strict sequential sender nonce (`tx.Nonce == sender.Nonce`), `uint64` overflow-checked balance deductions, EIP-1559 fee split (`BaseFee` burned, `(EffectiveGasPrice - BaseFee)` tip to block proposer).

---

## 4. EIP-1559 Fee Market (`internal/core/fee.go`)

- `BlockGasLimit = 500_000_000`
- `TargetBlockGas = BlockGasLimit / TargetGasRatioDenom` (`50%`, denominator `2`)
- `InitialBaseFee = 10` nano-ONXC/gas; `MinBaseFee = 1` nano-ONXC/gas
- `MaxBaseFeeChangeDenom = 8` (`±12.5%` maximum adjustment per block via `math/big` overflow-safe scaling in `NextBaseFee`).
- Base fee is permanently burned; priority tips (`GasPrice - BaseFee`) reward the block proposer.

---

## 5. Blocks & Canonical Storage Format (`ONXBLK02`)

### Block Header (`internal/core/block.go`)

`BlockHeader.Encode()` produces an exact deterministic `180`-byte big-endian record:
`Version (4B) || Height (8B) || PrevHash (32B) || MerkleRoot (32B) || StateRoot (32B) || Timestamp (8B) || ValidatorAddr (32B) || GasUsed (8B) || GasLimit (8B) || BaseFee (8B) || BurnedFees (8B)`.

- `SigningPayload()` covers the `180`-byte header, `txCount (4B)` + all `tx.Hash` values, and equivocation `evidenceCount (4B)` + each `EquivocationEvidence` record.
- `Block.Hash` is `SHA3-256(SigningPayload())`, signed cleanly by the proposer's ML-DSA-65 key.

### Persistent Storage (`internal/storage/blockchain.go`, `internal/storage/statestore.go`)

- Blocks are persisted atomically via LevelDB batches under magic prefix `ONXBLK02` alongside per-transaction `O(1)` lookup keys (`t:<txHash>`) and `TxReceipt` records (`r:<txHash>` capturing actual `GasUsed`, `FeeCollected`, `Success`, and `Error`).
- World state uses a `256`-bit Sparse Merkle Trie (`internal/mpt`) folded with deterministic per-account contract storage roots (`Account.StorageRoot`) and persisted contract WASM bytecode (`code:<codeHash>`).
- `BlockStore.Migrate()` upgrades legacy gob records to `ONXBLK02`; `VerifyChainIntegrity()` and `RebuildIndexes()` validate linkages/headers and reconstruct height/tx indexes.

---

## 6. BFT Consensus & Slashing (`internal/consensus`)

- **Quorum:** Deterministic round-robin proposer `idx = (height + round) % len(validators)`; finality requires `> 2/3` of `TotalPower` in Prevote (`StepPrevote`) and Precommit (`StepPrecommit`) messages within the same `(Height, Round)`.
- **Liveness & Timeouts:** `BlockInterval = 2s`, `RoundTimeout = 4s`, `MaxFutureBlockDrift = 15s`, `MaxTxPerBlock = 10_000`, `MaxEvidencePerBlock = 64`.
- **Tendermint Safety:** Tracks `lockedRound`/`lockedBlock` and `validRound`/`validBlock`; `PersistentLocalSigner` persists high-water marks (`validator_hwm.json`) using atomic write/sync/rename to prevent double-signing across crashes.
- **Wrong-Round & Observer Safety:** Validly signed validator proposals for a non-local round return `ErrWrongRoundProposer` (classified as deferred in P2P so lagging peers/observers are not banned); non-validator nodes never sign or broadcast votes (`castVoteLocked`).
- **Equivocation Slashing:** Conflicting votes at identical `(Height, Round, VoteType)` produce `EquivocationEvidence` serialized into blocks and deduct `10%` of the offending validator's balance deterministically during block state application.

---

## 7. Smart Contracts (`internal/vm`, `internal/state`)

- Contracts execute inside pure-Go `wazero` (`OenexaVM`) without host filesystem or network access.
- Before instantiation, `InstrumentGas(wasmBytes)` injects deterministic fuel-metering checks at function entries, block boundaries, and loop headers (`ErrOutOfGas` on exhaustion), stopping infinite loops in milliseconds regardless of host speed.
- Host bindings expose deterministic 32-byte address inspection (`onxc_caller_bytes`, `onxc_self_bytes`), balance/height queries, storage read/write, and `log`. Missing `_init` on deploy succeeds; failing `_init` reverts the deployment.

---

## 8. Shielded Privacy Pool & Turnstile (`internal/shielded`, `internal/state`)

- Supports `TxShield`, `TxUnshield`, and `TxShieldedTransfer` using encrypted `ML-KEM-768 + AES-256-GCM` notes, SHA-3-256 note commitment Merkle tree (`NoteCommitmentTree`), and double-spend `NullifierSet`.
- **Turnstile Conservation Invariant:** `TotalShielded` is tracked alongside transparent account balances and burned fees so unshielding cannot exceed shielded pool reserves (`ErrTurnstileViolation`).
- **Groth16 BN254 Circuit Verifier & Fail-Closed Default (`internal/zk`, `internal/state`, `internal/node`):** `zk.NewShieldedZKVerifier` integrates `consensys/gnark` Groth16 BN254 R1CS circuits (`ShieldCircuit`, `UnshieldCircuit`, `ShieldedTransferCircuit`) with canonical `< r` scalar enforcement (`Bytes32ToCanonicalFr`) and 2×128-bit digest/address binding inside `state.NewStrictShieldedVerifier`. Nodes remain **fail-closed by default** (`zk.enabled = false` -> `ErrShieldedPoolDisabled`) until explicitly configured with an operator-provisioned VerifyingKey bundle (`verifying_key_dir`, optional `verifying_key_sha3` pin). Public mainnet activation remains gated on an independent circuit audit and MPC trusted setup ceremony (Groth16 BN254 is pairing-based while L1 `ML-DSA-65`, `ML-KEM-768`, and `SHA-3-256` remain NIST Category-3 post-quantum).

---

## 9. P2P Networking, Sync & Mempool (`internal/p2p`, `internal/sync`, `internal/mempool`)

- **GossipSub Topics:** `/oenexa/tx/1.0.0`, `/oenexa/block/1.0.0`, `/oenexa/vote/1.0.0`, `/oenexa/syncreq/1.0.0`, `/oenexa/syncres/1.0.0`.
- **Direct Streams (length-prefixed, incrementally bounded reads):**
  - `/oenexa/sync/1.0.0` (`maxSyncStreamReqBytes = 16 KiB`, `maxSyncStreamRespBytes = 16 MiB`, max `128` blocks per response)
  - `/oenexa/pex/1.0.0` (`maxPexStreamBytes = 256 KiB`)
- **DoS & Sybil Defenses:** `ConnectionGater` enforces public IPv4 `/24` diversity (`maxPeersPerPublic24 = 4`) and blocks banned peer IDs; `ReputationManager` caps tracked peers, rate-limits messages/sync/PEX independently, penalizes invalid blocks (`-100`), invalid signatures (`-50`), invalid formats (`-20`), spam (`-10`), and bans at score `<= 0`.
- **Mempool:** Dual min/max priority heaps ordered by `GasPrice` descending with `64 MiB` byte limit (`DefaultMaxMempoolBytes`), `DefaultMaxSize = 100_000`, `MaxSenderQueueLen = 10_000`, `10%` RBF replacement on colliding `(From, Nonce)`, and sequential per-sender nonce/balance selection in `PendingForBlock`.
