package mempool

import (
	"container/heap"
	"math"
	"math/bits"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/state"
)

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
