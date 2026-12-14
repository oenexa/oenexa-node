package rollup

import (
	"errors"
	"fmt"
	"math"
	"sync"

	"github.com/consensys/gnark/backend/groth16"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/zk"
)

// NewGroth16STARKVerifier constructs a cryptographic STARKVerifier backed by a
// Groth16 BN254 VerifyingKey over RollupTxStepCircuit Merkle state transitions.
func NewGroth16STARKVerifier(vk groth16.VerifyingKey) STARKVerifier {
	return func(batch *Batch) error {
		if batch == nil {
			return errors.New("rollup groth16 verifier: nil batch")
		}
		return zk.VerifyRollupBatch(vk, batch.PreRoot, batch.PostRoot, batch.FeeCollector, batch.Transactions, batch.ZkStarkProof)
	}
}

// ZKSequencer manages a MiMC-BN254 Sparse Merkle Tree state and generates real
// Groth16 state-transition batch proofs verified by NewGroth16STARKVerifier.
type ZKSequencer struct {
	mu            sync.RWMutex
	tree          *zk.ZKStateTree
	keys          *zk.RollupKeys
	mempool       []*core.Transaction
	seenHashes    map[[crypto.HashSize]byte]bool
	lastBatchID   uint64
	sequencerPriv []byte
	feeCollector  [crypto.AddressSize]byte
}

// NewZKSequencer creates a ZK-validity L2 sequencer initialized cleanly with keys.
func NewZKSequencer(keys *zk.RollupKeys, privKey []byte) (*ZKSequencer, error) {
	if keys == nil || keys.CS == nil || keys.PK == nil || keys.VK == nil {
		return nil, errors.New("zk sequencer: incomplete RollupKeys")
	}
	var pkCopy []byte
	if len(privKey) > 0 {
		if len(privKey) != crypto.PrivateKeySize {
			return nil, fmt.Errorf("zk sequencer: invalid ML-DSA-65 key length %d", len(privKey))
		}
		pkCopy = append([]byte(nil), privKey...)
	}
	return &ZKSequencer{
		tree:          zk.NewZKStateTree(),
		keys:          keys,
		mempool:       make([]*core.Transaction, 0),
		seenHashes:    make(map[[crypto.HashSize]byte]bool),
		sequencerPriv: pkCopy,
	}, nil
}

// SetFeeCollector sets the L2 address credited with batch execution fees.
func (s *ZKSequencer) SetFeeCollector(addr [crypto.AddressSize]byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.feeCollector = addr
}

// SetAccount writes an initial L2 account state into the ZK Merkle tree.
func (s *ZKSequencer) SetAccount(addr [crypto.AddressSize]byte, nonce, balance uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tree.SetAccount(addr, nonce, balance)
}

// GetAccount reads an L2 account state from the ZK Merkle tree.
func (s *ZKSequencer) GetAccount(addr [crypto.AddressSize]byte) (zk.RollupAccount, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	acct, _, err := s.tree.GetAccount(addr)
	return acct, err
}

// Root returns the current canonical 32-byte L2 ZK Merkle root.
func (s *ZKSequencer) Root() ([crypto.HashSize]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.tree.Root()
}

// PendingLen returns queued transaction count.
func (s *ZKSequencer) PendingLen() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.mempool)
}

// SubmitTransaction verifies signatures/headers and queues an L2 transfer for proving.
func (s *ZKSequencer) SubmitTransaction(tx *core.Transaction) error {
	if tx == nil {
		return errors.New("transaction cannot be nil")
	}
	if tx.Version != core.ProtocolVersion || tx.Type != core.TxTransfer {
		return fmt.Errorf("unsupported L2 version/type (%d / 0x%02x)", tx.Version, tx.Type)
	}
	if tx.ChainID != 0 && tx.ChainID != core.ChainID {
		return fmt.Errorf("invalid chain ID %d (expected %d)", tx.ChainID, core.ChainID)
	}
	if err := tx.Verify(); err != nil {
		return fmt.Errorf("invalid post-quantum signature: %w", err)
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

// BuildBatch executes and Groth16-proves queued transactions up to MaxBatchTxs,
// preserving future nonces cleanly and committing state only if proving succeeds.
func (s *ZKSequencer) BuildBatch() (*Batch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.mempool) == 0 {
		return nil, errors.New("zk sequencer: mempool empty")
	}
	if s.lastBatchID == math.MaxUint64 {
		return nil, errors.New("zk sequencer: batch ID overflow")
	}

	work := s.tree.Clone()
	txs := make([]*core.Transaction, len(s.mempool))
	copy(txs, s.mempool)
	s.mempool = s.mempool[:0]

	executed := make([]*core.Transaction, 0, len(txs))
	done := make([]bool, len(txs))
	drop := make([]bool, len(txs))
	var chunkProofs [][]byte

	startRoot, err := work.Root()
	if err != nil {
		return nil, err
	}
	roots := [][32]byte{startRoot}

	for len(executed) < MaxBatchTxs {
		progressed := false
		for i, tx := range txs {
			if done[i] || drop[i] || len(executed) >= MaxBatchTxs {
				continue
			}
			acct, _, aErr := work.GetAccount(tx.From)
			if aErr != nil || !acct.Initialized || tx.Nonce < acct.Nonce {
				drop[i] = true
				continue
			}
			if tx.Nonce > acct.Nonce {
				continue // wait for lower nonce
			}
			preR, postR, stepProof, pErr := zk.ProveRollupStep(s.keys, work, tx, s.feeCollector)
			if pErr != nil || preR != roots[len(roots)-1] {
				drop[i] = true
				continue
			}
			roots = append(roots, postR)
			chunkProofs = append(chunkProofs, stepProof)
			done[i] = true
			drop[i] = true
			executed = append(executed, tx)
			progressed = true
		}
		if !progressed {
			break
		}
	}

	for i, tx := range txs {
		if tx == nil {
			continue
		}
		if done[i] || drop[i] {
			delete(s.seenHashes, tx.Hash)
		} else {
			s.mempool = append(s.mempool, tx)
		}
	}
	if len(executed) == 0 {
		return nil, errors.New("zk sequencer: no executable transactions in batch")
	}

	batchProof, err := zk.EncodeRollupBatchProof(roots, chunkProofs)
	if err != nil {
		return nil, err
	}
	nextBatchID := s.lastBatchID + 1
	batch := &Batch{
		BatchID:      nextBatchID,
		PreRoot:      startRoot,
		PostRoot:     roots[len(roots)-1],
		FeeCollector: s.feeCollector,
		Transactions: executed,
		ZkStarkProof: batchProof,
	}
	if len(s.sequencerPriv) == crypto.PrivateKeySize {
		sig, err := crypto.Sign(s.sequencerPriv, batch.SigningPayload())
		if err != nil {
			return nil, fmt.Errorf("sign zk rollup batch: %w", err)
		}
		batch.Signature = sig
	}

	s.tree = work
	s.lastBatchID = nextBatchID
	return batch, nil
}
