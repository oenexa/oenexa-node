package rollup

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"sync"
	"time"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/state"
)

// Sequencer aggregates L2 transactions, executes them sequentially against l2State,
// and emits deterministic batches for L1 settlement.
type Sequencer struct {
	mu            sync.RWMutex
	l2State       *state.DB
	mempool       []*core.Transaction
	seenHashes    map[[crypto.HashSize]byte]bool
	lastBatchID   uint64
	lastRoot      [crypto.HashSize]byte
	batchInterval time.Duration
	sequencerPriv []byte

	// Proof/commitment generator (defaults to ComputeDevBatchProof until audited STARK prover is wired).
	proofGenerator func(pre, post [crypto.HashSize]byte, txs []*core.Transaction) []byte
}

// NewSequencer creates an L2 Sequencer in development commitment mode.
func NewSequencer() *Sequencer {
	return &Sequencer{
		l2State:        state.NewStateDB(),
		mempool:        make([]*core.Transaction, 0),
		seenHashes:     make(map[[crypto.HashSize]byte]bool),
		batchInterval:  2 * time.Second,
		proofGenerator: ComputeDevBatchProof,
	}
}

// NewSequencerWithKey creates an L2 Sequencer that signs emitted batches with an ML-DSA-65 key.
func NewSequencerWithKey(privKey []byte) (*Sequencer, error) {
	if len(privKey) != crypto.PrivateKeySize {
		return nil, fmt.Errorf("invalid sequencer private key length: got %d, want %d", len(privKey), crypto.PrivateKeySize)
	}
	s := NewSequencer()
	s.sequencerPriv = append([]byte(nil), privKey...)
	return s, nil
}

// SetLastRoot sets the initial L2 root (e.g. Genesis).
func (s *Sequencer) SetLastRoot(r [crypto.HashSize]byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastRoot = r
}

// SubmitTransaction validates and queues an L2 transfer transaction.
func (s *Sequencer) SubmitTransaction(tx *core.Transaction) error {
	if tx == nil {
		return errors.New("transaction cannot be nil")
	}
	if tx.Version != core.ProtocolVersion {
		return fmt.Errorf("unsupported tx version %d", tx.Version)
	}
	if tx.Type != core.TxTransfer {
		return fmt.Errorf("unsupported L2 tx type 0x%02x", tx.Type)
	}
	if tx.ChainID != 0 && tx.ChainID != core.ChainID {
		return fmt.Errorf("invalid chain ID %d (expected %d)", tx.ChainID, core.ChainID)
	}
	if err := tx.Verify(); err != nil {
		return errors.New("invalid post-quantum signature: " + err.Error())
	}
	h := tx.ComputeHash()
	tx.Hash = h

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seenHashes[h] {
		return errors.New("duplicate L2 transaction")
	}
	if len(s.mempool) >= MaxBatchTxs*10 {
		return errors.New("L2 mempool full")
	}
	s.seenHashes[h] = true
	s.mempool = append(s.mempool, tx)
	return nil
}

// BuildBatch executes queued L2 transactions, computes the new state root,
// builds the execution proof/commitment, and signs the batch if configured.
func (s *Sequencer) BuildBatch() (*Batch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.mempool) == 0 {
		return nil, errors.New("mempool is empty")
	}
	if s.lastBatchID == math.MaxUint64 {
		return nil, errors.New("batch ID overflow")
	}

	preRoot := s.lastRoot

	txs := make([]*core.Transaction, len(s.mempool))
	copy(txs, s.mempool)
	s.mempool = s.mempool[:0]
	for _, tx := range txs {
		if tx != nil {
			delete(s.seenHashes, tx.Hash)
		}
	}

	executed := make([]*core.Transaction, 0, len(txs))
	for _, tx := range txs {
		if len(executed) >= MaxBatchTxs {
			break
		}
		if tx == nil || tx.Type != core.TxTransfer {
			continue
		}
		sender := s.l2State.GetAccount(tx.From)
		if tx.Nonce < sender.Nonce {
			continue
		}
		required, carry := bits.Add64(tx.Amount, tx.GasLimit, 0)
		if carry != 0 || sender.Balance < required {
			continue
		}

		if tx.From != tx.To {
			receiver := s.l2State.GetAccount(tx.To)
			newRecvBal, c2 := bits.Add64(receiver.Balance, tx.Amount, 0)
			if c2 != 0 {
				continue
			}
			sender.Balance -= tx.Amount
			sender.Nonce = tx.Nonce + 1
			receiver.Balance = newRecvBal
			s.l2State.SetAccount(tx.From, sender)
			s.l2State.SetAccount(tx.To, receiver)
		} else {
			sender.Nonce = tx.Nonce + 1
			s.l2State.SetAccount(tx.From, sender)
		}
		executed = append(executed, tx)
	}

	if len(executed) == 0 {
		return nil, errors.New("no executable transactions in batch")
	}

	postRoot := s.l2State.CommitRoot()
	s.lastBatchID++
	s.lastRoot = postRoot

	proof := s.proofGenerator(preRoot, postRoot, executed)

	batch := &Batch{
		BatchID:      s.lastBatchID,
		PreRoot:      preRoot,
		PostRoot:     postRoot,
		Transactions: executed,
		ZkStarkProof: proof,
	}
	if len(s.sequencerPriv) == crypto.PrivateKeySize {
		sig, err := crypto.Sign(s.sequencerPriv, batch.SigningPayload())
		if err != nil {
			return nil, fmt.Errorf("sign rollup batch: %w", err)
		}
		batch.Signature = sig
	}

	return batch, nil
}

// GetL2State returns the current state of the L2.
func (s *Sequencer) GetL2State() *state.DB {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.l2State
}

func computeBatchCommitment(pre, post [crypto.HashSize]byte, txs []*core.Transaction) [crypto.HashSize]byte {
	parts := make([][]byte, 0, 3+len(txs))
	parts = append(parts, []byte("OENEXA_BATCH_COMMIT_V1:"), pre[:], post[:])
	for _, tx := range txs {
		if tx != nil {
			h := tx.ComputeHash()
			parts = append(parts, h[:])
		}
	}
	return crypto.HashMany(parts...)
}

// ComputeDevBatchProof builds the SHA-3-256 execution commitment bound to
// (preRoot || postRoot || txHashes). It is NOT a zero-knowledge proof;
// production rollups require an external audited STARKVerifier attached to L1Bridge.
func ComputeDevBatchProof(pre, post [crypto.HashSize]byte, txs []*core.Transaction) []byte {
	proof := make([]byte, 96)
	copy(proof[:32], pre[:])
	copy(proof[32:64], post[:])
	commitment := computeBatchCommitment(pre, post, txs)
	copy(proof[64:96], commitment[:])
	return proof
}
