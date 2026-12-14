package mempool

import (
	"container/heap"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"sync"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/state"
)

const (
	DefaultMaxSize         = 100_000
	DefaultMaxMempoolBytes = 64 * 1024 * 1024 // 64 MiB resident payload cap
	MaxTxDataSize          = core.MaxTxDataSize
	MaxSenderQueueLen      = 10_000
	RBFBumpPercent         = 10 // minimum GasPrice increase (%) for same-nonce replacement
	txStructOverhead       = 512
)

// Config configures Mempool capacity and DoS limits.
type Config struct {
	MaxSize        int
	MaxBytes       int64 // <= 0 uses DefaultMaxMempoolBytes
	MaxSenderQueue int   // <= 0 uses MaxSenderQueueLen
	ChainID        uint64
}

// Mempool is a thread-safe priority queue of unconfirmed transactions bounded
// by entry count, resident byte footprint, per-sender queues, and RBF policy.
type Mempool struct {
	mu             sync.RWMutex
	entries        map[[crypto.HashSize]byte]*poolEntry
	bySender       map[[crypto.AddressSize]byte]map[uint64]*poolEntry
	maxHeap        maxTxHeap
	minHeap        minTxHeap
	maxSize        int
	maxBytes       int64
	maxSenderQueue int
	totalBytes     int64
	chainID        uint64
}

// New creates a Mempool with the given maximum transaction count and default byte/sender caps.
func New(maxSize int) *Mempool {
	return NewWithConfig(Config{MaxSize: maxSize})
}

// NewWithConfig creates a Mempool enforcing count, memory byte, and sender queue bounds.
func NewWithConfig(cfg Config) *Mempool {
	maxSize := cfg.MaxSize
	if maxSize <= 0 {
		maxSize = DefaultMaxSize
	}
	maxBytes := cfg.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxMempoolBytes
	}
	maxSender := cfg.MaxSenderQueue
	if maxSender <= 0 {
		maxSender = MaxSenderQueueLen
	}
	chainID := cfg.ChainID
	if chainID == 0 {
		chainID = core.ChainID
	}
	mp := &Mempool{
		entries:        make(map[[crypto.HashSize]byte]*poolEntry),
		bySender:       make(map[[crypto.AddressSize]byte]map[uint64]*poolEntry),
		maxSize:        maxSize,
		maxBytes:       maxBytes,
		maxSenderQueue: maxSender,
		chainID:        chainID,
	}
	heap.Init(&mp.maxHeap)
	heap.Init(&mp.minHeap)
	return mp
}

// SetChainID sets the expected transaction ChainID enforced on Add.
func (mp *Mempool) SetChainID(chainID uint64) {
	if mp == nil || chainID == 0 {
		return
	}
	mp.mu.Lock()
	defer mp.mu.Unlock()
	mp.chainID = chainID
}

func (mp *Mempool) effectiveChainID() uint64 {
	mp.mu.RLock()
	id := mp.chainID
	mp.mu.RUnlock()
	if id == 0 {
		return core.ChainID
	}
	return id
}

func txMemoryBytes(tx *core.Transaction) int64 {
	return int64(txStructOverhead + len(tx.Data) + len(tx.PublicKey) + len(tx.Signature))
}

func minRBFGasPrice(old uint64) (uint64, bool) {
	if old == math.MaxUint64 {
		return 0, false
	}
	bump := (old/100)*RBFBumpPercent + ((old%100)*RBFBumpPercent)/100
	if bump == 0 {
		bump = 1
	}
	if old > math.MaxUint64-bump {
		return math.MaxUint64, true
	}
	return old + bump, true
}

func requiredSenderBalance(tx *core.Transaction) (uint64, error) {
	hi, maxCost := bits.Mul64(tx.GasLimit, tx.GasPrice)
	if hi != 0 {
		return 0, errors.New("integer overflow in max gas cost")
	}
	required := maxCost
	if tx.Type == core.TxTransfer || tx.Type == core.TxDeploy || tx.Type == core.TxCall ||
		tx.Type == core.TxShield || tx.Type == core.TxStake {
		var carry uint64
		required, carry = bits.Add64(required, tx.Amount, 0)
		if carry != 0 {
			return 0, errors.New("integer overflow in required balance")
		}
	}
	return required, nil
}

// ValidateTxState checks whether tx is executable/queueable against current chain state and baseFee.
func ValidateTxState(tx *core.Transaction, st *state.DB, baseFee uint64) error {
	if tx == nil || st == nil {
		return errors.New("state or transaction is nil")
	}
	if state.IntrinsicGas(tx) > tx.GasLimit {
		return errors.New("gas limit below intrinsic cost")
	}
	if tx.GasPrice < baseFee {
		return fmt.Errorf("gas price %d below current base fee %d", tx.GasPrice, baseFee)
	}
	required, err := requiredSenderBalance(tx)
	if err != nil {
		return err
	}
	sender := st.GetAccount(tx.From)
	if tx.Nonce < sender.Nonce {
		return fmt.Errorf("stale nonce: tx %d < account %d", tx.Nonce, sender.Nonce)
	}
	if sender.Balance < required {
		return errors.New("insufficient balance")
	}
	if tx.Type == core.TxShield || tx.Type == core.TxUnshield || tx.Type == core.TxShieldedTransfer {
		verifier := st.ShieldedVerifier()
		if verifier == nil {
			return state.ErrShieldedPoolDisabled
		}
		if err := verifier(st, tx); err != nil {
			return fmt.Errorf("shielded proof verification failed: %w", err)
		}
	}
	return nil
}

// PendingSpend returns the cumulative balance currently committed across all
// queued transactions from addr.
func (mp *Mempool) PendingSpend(addr [crypto.AddressSize]byte) (uint64, error) {
	if mp == nil {
		return 0, nil
	}
	mp.mu.RLock()
	defer mp.mu.RUnlock()
	return mp.pendingSpendLocked(addr, false, 0)
}

func (mp *Mempool) pendingSpendLocked(addr [crypto.AddressSize]byte, exclude bool, excludeNonce uint64) (uint64, error) {
	var total uint64
	for nonce, entry := range mp.bySender[addr] {
		if exclude && nonce == excludeNonce {
			continue
		}
		req, err := requiredSenderBalance(entry.tx)
		if err != nil {
			return 0, err
		}
		var carry uint64
		total, carry = bits.Add64(total, req, 0)
		if carry != 0 {
			return 0, errors.New("integer overflow in cumulative pending spend")
		}
	}
	return total, nil
}

// ValidateTxStateForPool validates tx against current state while also accounting
// for the sender's cumulative pending balance committed across queued nonces.
func (mp *Mempool) ValidateTxStateForPool(tx *core.Transaction, st *state.DB, baseFee uint64) error {
	if err := ValidateTxState(tx, st, baseFee); err != nil {
		return err
	}
	if mp == nil {
		return nil
	}
	required, err := requiredSenderBalance(tx)
	if err != nil {
		return err
	}
	mp.mu.RLock()
	queued, err := mp.pendingSpendLocked(tx.From, true, tx.Nonce)
	mp.mu.RUnlock()
	if err != nil {
		return err
	}
	total, carry := bits.Add64(queued, required, 0)
	if carry != 0 {
		return errors.New("integer overflow in cumulative pending spend")
	}
	if st.GetAccount(tx.From).Balance < total {
		return errors.New("insufficient balance including pending transactions")
	}
	return nil
}

// Add validates and inserts a transaction into the pool, supporting replace-by-fee
// for colliding (From, Nonce) pairs and enforcing count and byte capacity caps.
func (mp *Mempool) Add(tx *core.Transaction) error {
	if mp == nil {
		return errors.New("mempool is nil")
	}
	if tx == nil {
		return errors.New("transaction cannot be nil")
	}

	// Fast duplicate check before expensive post-quantum signature verification.
	lookupHash := tx.Hash
	if lookupHash == [crypto.HashSize]byte{} {
		lookupHash = tx.ComputeHash()
	}
	mp.mu.RLock()
	_, exists := mp.entries[lookupHash]
	mp.mu.RUnlock()
	if exists {
		return errors.New("duplicate transaction")
	}

	if len(tx.Data) > MaxTxDataSize {
		return errors.New("tx data exceeds maximum size")
	}
	if err := tx.ValidateForChain(mp.effectiveChainID()); err != nil {
		return err
	}

	txSize := txMemoryBytes(tx)
	if txSize > mp.maxBytes {
		return errors.New("tx exceeds mempool memory limit")
	}

	mp.mu.Lock()
	defer mp.mu.Unlock()

	if _, exists := mp.entries[tx.Hash]; exists {
		return errors.New("duplicate transaction")
	}

	// Check same (From, Nonce) replacement BEFORE sender queue or eviction checks.
	var replaced *poolEntry
	if senderMap, ok := mp.bySender[tx.From]; ok {
		if existing, hasNonce := senderMap[tx.Nonce]; hasNonce {
			minPrice, ok := minRBFGasPrice(existing.tx.GasPrice)
			if !ok {
				return errors.New("replacement impossible: existing transaction already at max gas price")
			}
			if tx.GasPrice < minPrice {
				return fmt.Errorf("replacement transaction underpriced: require gas price >= %d", minPrice)
			}
			replaced = existing
		} else if len(senderMap) >= mp.maxSenderQueue {
			return errors.New("sender queue full")
		}
	}

	if replaced != nil {
		mp.removeEntryLocked(replaced)
	}

	// Evict strictly lower-priority entries until both count and byte caps hold.
	var victims []*poolEntry
	for len(mp.entries) >= mp.maxSize || mp.totalBytes+txSize > mp.maxBytes {
		if mp.minHeap.Len() == 0 {
			mp.rollbackEvictionLocked(replaced, victims)
			if len(mp.entries) >= mp.maxSize {
				return errors.New("mempool full")
			}
			return errors.New("mempool memory limit reached")
		}
		cand := mp.minHeap[0]
		if !canEvict(tx, cand.tx) {
			mp.rollbackEvictionLocked(replaced, victims)
			if len(mp.entries) >= mp.maxSize {
				return errors.New("mempool full")
			}
			return errors.New("mempool memory limit reached")
		}
		mp.removeEntryLocked(cand)
		victims = append(victims, cand)
	}

	entry := &poolEntry{
		tx:   tx,
		size: txSize,
	}
	mp.insertEntryLocked(entry)
	return nil
}

func (mp *Mempool) rollbackEvictionLocked(replaced *poolEntry, victims []*poolEntry) {
	for _, v := range victims {
		mp.insertEntryLocked(v)
	}
	if replaced != nil {
		mp.insertEntryLocked(replaced)
	}
}

func (mp *Mempool) insertEntryLocked(e *poolEntry) {
	mp.entries[e.tx.Hash] = e
	senderMap, ok := mp.bySender[e.tx.From]
	if !ok {
		senderMap = make(map[uint64]*poolEntry)
		mp.bySender[e.tx.From] = senderMap
	}
	senderMap[e.tx.Nonce] = e
	mp.totalBytes += e.size
	heap.Push(&mp.maxHeap, e)
	heap.Push(&mp.minHeap, e)
}

func (mp *Mempool) removeEntryLocked(e *poolEntry) {
	if e == nil {
		return
	}
	if _, ok := mp.entries[e.tx.Hash]; !ok {
		return
	}
	delete(mp.entries, e.tx.Hash)
	mp.totalBytes -= e.size
	if mp.totalBytes < 0 {
		mp.totalBytes = 0
	}

	if senderMap, ok := mp.bySender[e.tx.From]; ok {
		if cur, exists := senderMap[e.tx.Nonce]; exists && cur == e {
			delete(senderMap, e.tx.Nonce)
		}
		if len(senderMap) == 0 {
			delete(mp.bySender, e.tx.From)
		}
	}

	if e.maxIdx >= 0 && e.maxIdx < mp.maxHeap.Len() {
		heap.Remove(&mp.maxHeap, e.maxIdx)
	}
	if e.minIdx >= 0 && e.minIdx < mp.minHeap.Len() {
		heap.Remove(&mp.minHeap, e.minIdx)
	}
}
