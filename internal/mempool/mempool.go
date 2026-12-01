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

func minRBFGasPrice(old uint64) uint64 {
	bump := (old * RBFBumpPercent) / 100
	if bump == 0 {
		bump = 1
	}
	if old > math.MaxUint64-bump {
		return math.MaxUint64
	}
	return old + bump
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
	if tx.Hash != [crypto.HashSize]byte{} {
		mp.mu.RLock()
		_, exists := mp.entries[tx.Hash]
		mp.mu.RUnlock()
		if exists {
			return errors.New("duplicate transaction")
		}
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
			minPrice := minRBFGasPrice(existing.tx.GasPrice)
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

// Pending returns up to n highest-priority transactions without removing them.
func (mp *Mempool) Pending(n int) []*core.Transaction {
	if mp == nil || n <= 0 {
		return nil
	}
	mp.mu.RLock()
	defer mp.mu.RUnlock()

	tmp := make(rawTxHeap, 0, len(mp.maxHeap))
	for _, e := range mp.maxHeap {
		tmp = append(tmp, e.tx)
	}
	heap.Init(&tmp)

	limit := n
	if len(tmp) < limit {
		limit = len(tmp)
	}
	result := make([]*core.Transaction, 0, limit)
	for len(result) < n && tmp.Len() > 0 {
		result = append(result, heap.Pop(&tmp).(*core.Transaction))
	}
	return result
}

// PendingForBlock returns up to maxTx executable transactions sorted by priority across senders
// while enforcing per-sender sequential nonces starting from current state nonce, baseFee, and balance.
func (mp *Mempool) PendingForBlock(st *state.DB, baseFee uint64, maxTx int) []*core.Transaction {
	if mp == nil || maxTx <= 0 {
		return nil
	}
	if st == nil {
		return mp.Pending(maxTx)
	}

	mp.mu.RLock()
	defer mp.mu.RUnlock()

	type senderCursor struct {
		nextNonce uint64
		balance   uint64
		nonces    map[uint64]*poolEntry
	}

	cursors := make(map[[crypto.AddressSize]byte]*senderCursor, len(mp.bySender))
	frontier := make(rawTxHeap, 0, len(mp.bySender))

	for addr, nonceMap := range mp.bySender {
		acc := st.GetAccount(addr)
		cur := &senderCursor{
			nextNonce: acc.Nonce,
			balance:   acc.Balance,
			nonces:    nonceMap,
		}
		if entry, ok := nonceMap[cur.nextNonce]; ok {
			tx := entry.tx
			if tx.GasPrice >= baseFee && state.IntrinsicGas(tx) <= tx.GasLimit {
				if req, err := requiredSenderBalance(tx); err == nil && cur.balance >= req {
					cursors[addr] = cur
					frontier = append(frontier, tx)
				}
			}
		}
	}
	heap.Init(&frontier)

	result := make([]*core.Transaction, 0, maxTx)
	for len(result) < maxTx && frontier.Len() > 0 {
		tx := heap.Pop(&frontier).(*core.Transaction)
		cur := cursors[tx.From]
		if cur == nil {
			continue
		}
		req, err := requiredSenderBalance(tx)
		if err != nil || cur.balance < req {
			continue
		}

		// Deduct worst-case pre-charge before queuing next nonce from the same sender.
		if _, maxCost := bits.Mul64(tx.GasLimit, tx.GasPrice); cur.balance >= maxCost {
			cur.balance -= maxCost
			if tx.Type == core.TxTransfer || tx.Type == core.TxDeploy || tx.Type == core.TxCall ||
				tx.Type == core.TxShield || tx.Type == core.TxStake {
				if cur.balance >= tx.Amount {
					cur.balance -= tx.Amount
				} else {
					cur.balance = 0
				}
			}
		}
		result = append(result, tx)

		if cur.nextNonce == math.MaxUint64 {
			continue
		}
		cur.nextNonce++
		if nextEntry, ok := cur.nonces[cur.nextNonce]; ok {
			nextTx := nextEntry.tx
			if nextTx.GasPrice >= baseFee && state.IntrinsicGas(nextTx) <= nextTx.GasLimit {
				if nextReq, err := requiredSenderBalance(nextTx); err == nil && cur.balance >= nextReq {
					heap.Push(&frontier, nextTx)
				}
			}
		}
	}
	return result
}

// PruneStale removes transactions whose nonces are already below the sender's on-chain nonce.
func (mp *Mempool) PruneStale(st *state.DB) int {
	if mp == nil || st == nil {
		return 0
	}
	mp.mu.Lock()
	defer mp.mu.Unlock()

	var stale []*poolEntry
	for addr, nonceMap := range mp.bySender {
		accNonce := st.GetAccount(addr).Nonce
		for nonce, entry := range nonceMap {
			if nonce < accNonce {
				stale = append(stale, entry)
			}
		}
	}
	for _, entry := range stale {
		mp.removeEntryLocked(entry)
	}
	return len(stale)
}

// Get retrieves a transaction by its hash.
func (mp *Mempool) Get(hash [crypto.HashSize]byte) (*core.Transaction, bool) {
	if mp == nil {
		return nil, false
	}
	mp.mu.RLock()
	defer mp.mu.RUnlock()
	e, ok := mp.entries[hash]
	if !ok {
		return nil, false
	}
	return e.tx, true
}

// Remove deletes a transaction by hash in O(log N) time.
func (mp *Mempool) Remove(hash [crypto.HashSize]byte) {
	if mp == nil {
		return
	}
	mp.mu.Lock()
	defer mp.mu.Unlock()
	if e, ok := mp.entries[hash]; ok {
		mp.removeEntryLocked(e)
	}
}

// PurgeCommitted removes all transactions whose hashes appear in the committed set in O(K log N) time.
func (mp *Mempool) PurgeCommitted(committed []*core.Transaction) {
	if mp == nil || len(committed) == 0 {
		return
	}
	mp.mu.Lock()
	defer mp.mu.Unlock()
	for _, tx := range committed {
		if tx == nil {
			continue
		}
		if e, ok := mp.entries[tx.Hash]; ok {
			mp.removeEntryLocked(e)
		}
	}
}

// Size returns the current number of transactions in the pool.
func (mp *Mempool) Size() int {
	if mp == nil {
		return 0
	}
	mp.mu.RLock()
	defer mp.mu.RUnlock()
	return len(mp.entries)
}

// Bytes returns the estimated total memory footprint (in bytes) currently tracked in the pool.
func (mp *Mempool) Bytes() int64 {
	if mp == nil {
		return 0
	}
	mp.mu.RLock()
	defer mp.mu.RUnlock()
	return mp.totalBytes
}

// Len is an alias for Size, satisfying common interface expectations.
func (mp *Mempool) Len() int { return mp.Size() }
