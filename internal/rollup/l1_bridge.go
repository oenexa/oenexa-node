package rollup

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"sync"

	"github.com/oenexa/oenexa/internal/crypto"
)

// MaxBatchTxs caps transactions included in a single L2 rollup batch.
const MaxBatchTxs = 4096

// STARKVerifier validates an external cryptographic ZK-STARK proof over batch execution.
type STARKVerifier func(batch *Batch) error

// L1Bridge acts as the L1 settlement verifier for L2 rollup batches.
type L1Bridge struct {
	mu              sync.RWMutex
	currentL2Root   [crypto.HashSize]byte
	finalizedRoot   [crypto.HashSize]byte
	batchHistory    map[uint64]*Batch
	acceptedAtL1    map[uint64]uint64
	seenBatchHashes map[[crypto.HashSize]byte]bool
	lastBatchID     uint64
	finalizedID     uint64
	l1Block         uint64
	challengeWindow uint64
	forcedWindow    uint64
	forcedQueue     []forcedTxEntry
	sequencerPubKey []byte
	starkVerifier   STARKVerifier
	production      bool
}

// NewL1Bridge initializes a local/dev L1Bridge enforcing transaction signatures,
// batch linkage, non-empty transitions, and cryptographic commitment verification.
func NewL1Bridge(genesisRoot [crypto.HashSize]byte) *L1Bridge {
	return &L1Bridge{
		currentL2Root:   genesisRoot,
		finalizedRoot:   genesisRoot,
		batchHistory:    make(map[uint64]*Batch),
		acceptedAtL1:    make(map[uint64]uint64),
		seenBatchHashes: make(map[[crypto.HashSize]byte]bool),
		forcedWindow:    defaultForcedInclusionWindow,
	}
}

// NewProductionL1Bridge initializes an L1Bridge requiring both an authorized
// sequencer ML-DSA-65 signature and an audited external STARKVerifier (fail-closed if unset).
func NewProductionL1Bridge(genesisRoot [crypto.HashSize]byte, sequencerPubKey []byte, verifier STARKVerifier) *L1Bridge {
	var pkCopy []byte
	if len(sequencerPubKey) > 0 {
		pkCopy = append([]byte(nil), sequencerPubKey...)
	}
	return &L1Bridge{
		currentL2Root:   genesisRoot,
		finalizedRoot:   genesisRoot,
		batchHistory:    make(map[uint64]*Batch),
		acceptedAtL1:    make(map[uint64]uint64),
		seenBatchHashes: make(map[[crypto.HashSize]byte]bool),
		forcedWindow:    defaultForcedInclusionWindow,
		sequencerPubKey: pkCopy,
		starkVerifier:   verifier,
		production:      true,
	}
}

// SubmitBatch verifies and records an L2 batch on the L1 chain.
func (b *L1Bridge) SubmitBatch(batch *Batch) error {
	if b == nil || batch == nil {
		return errors.New("batch cannot be nil")
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	if b.lastBatchID == math.MaxUint64 || batch.BatchID != b.lastBatchID+1 {
		return errors.New("invalid batch sequence ID")
	}

	if !bytes.Equal(batch.PreRoot[:], b.currentL2Root[:]) {
		return errors.New("pre-root does not match current L2 state root")
	}

	if len(batch.Transactions) > MaxBatchTxs {
		return fmt.Errorf("batch tx count %d exceeds max %d", len(batch.Transactions), MaxBatchTxs)
	}

	// Verify authorized sequencer signature whenever configured or in production mode.
	if b.production || len(b.sequencerPubKey) > 0 {
		if len(b.sequencerPubKey) != crypto.PublicKeySize {
			return errors.New("l1 bridge: missing valid sequencer public key")
		}
		ok, err := crypto.Verify(b.sequencerPubKey, batch.SigningPayload(), batch.Signature)
		if err != nil || !ok {
			return errors.New("l1 bridge: invalid sequencer ML-DSA-65 signature")
		}
	}

	// Every transaction claimed in the batch must carry a valid ML-DSA-65 signature.
	seen := make(map[[crypto.HashSize]byte]bool, len(batch.Transactions))
	for i, tx := range batch.Transactions {
		if tx == nil {
			return fmt.Errorf("batch contains nil transaction at index %d", i)
		}
		if err := tx.Verify(); err != nil {
			return fmt.Errorf("batch tx %d invalid signature: %w", i, err)
		}
		h := tx.ComputeHash()
		if seen[h] {
			return fmt.Errorf("duplicate batch tx at index %d", i)
		}
		seen[h] = true
	}

	if err := b.enforceForcedInclusionLocked(seen); err != nil {
		return err
	}

	bHash := batch.Hash()
	if b.seenBatchHashes[bHash] {
		return errors.New("duplicate batch submission")
	}

	// Verify proof: production mode strictly requires an external audited STARKVerifier.
	if b.production {
		if b.starkVerifier == nil {
			return errors.New("l1 bridge production mode: no audited ZK-STARK verifier configured")
		}
		if err := b.starkVerifier(batch); err != nil {
			return fmt.Errorf("invalid ZK-STARK proof: %w", err)
		}
	} else {
		if len(batch.Transactions) == 0 && batch.PostRoot != batch.PreRoot && b.starkVerifier == nil {
			return errors.New("cannot advance L2 root with empty transaction list without audited ZK-STARK verifier")
		}
		if !verifyDevCommitment(batch) {
			return errors.New("invalid ZK-STARK proof")
		}
		if b.starkVerifier != nil {
			if err := b.starkVerifier(batch); err != nil {
				return fmt.Errorf("invalid ZK-STARK proof: %w", err)
			}
		}
	}

	b.consumeForcedLocked(seen)
	b.seenBatchHashes[bHash] = true
	b.currentL2Root = batch.PostRoot
	b.batchHistory[batch.BatchID] = batch
	b.acceptedAtL1[batch.BatchID] = b.l1Block
	b.lastBatchID = batch.BatchID
	if b.challengeWindow == 0 {
		b.finalizedRoot = batch.PostRoot
		b.finalizedID = batch.BatchID
	}
	return nil
}

// GetL2Root returns the latest finalized L2 state root on L1.
func (b *L1Bridge) GetL2Root() [crypto.HashSize]byte {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.currentL2Root
}

func verifyDevCommitment(batch *Batch) bool {
	if batch == nil || len(batch.ZkStarkProof) < 96 {
		return false
	}
	expected := computeBatchCommitment(batch.PreRoot, batch.PostRoot, batch.Transactions)
	return bytes.Equal(batch.ZkStarkProof[:32], batch.PreRoot[:]) &&
		bytes.Equal(batch.ZkStarkProof[32:64], batch.PostRoot[:]) &&
		bytes.Equal(batch.ZkStarkProof[64:96], expected[:])
}
