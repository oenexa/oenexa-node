package mempool

import (
	"bytes"
	"container/heap"

	"github.com/oenexa/oenexa/internal/core"
)

type poolEntry struct {
	tx     *core.Transaction
	size   int64
	maxIdx int
	minIdx int
}

// higherPriority defines strict total order over transactions:
// higher gas price first, then earlier timestamp, then lower hash.
func higherPriority(a, b *core.Transaction) bool {
	if a.GasPrice != b.GasPrice {
		return a.GasPrice > b.GasPrice
	}
	if a.Timestamp != b.Timestamp {
		return a.Timestamp < b.Timestamp
	}
	return bytes.Compare(a.Hash[:], b.Hash[:]) < 0
}

// canEvict requires a strictly higher fee. The timestamp/hash tie-breakers in
// higherPriority are only for deterministic ordering; they must never allow an
// equal-fee transaction to displace an already accepted transaction (which
// would let a full pool be churned for free).
func canEvict(incoming, victim *core.Transaction) bool {
	return incoming.GasPrice > victim.GasPrice
}

// maxTxHeap orders entries from highest priority (index 0) to lowest.
type maxTxHeap []*poolEntry

func (h maxTxHeap) Len() int { return len(h) }

func (h maxTxHeap) Less(i, j int) bool {
	return higherPriority(h[i].tx, h[j].tx)
}

func (h maxTxHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].maxIdx = i
	h[j].maxIdx = j
}

func (h *maxTxHeap) Push(x interface{}) {
	e := x.(*poolEntry)
	e.maxIdx = len(*h)
	*h = append(*h, e)
}

func (h *maxTxHeap) Pop() interface{} {
	old := *h
	n := len(old)
	e := old[n-1]
	old[n-1] = nil
	e.maxIdx = -1
	*h = old[:n-1]
	return e
}

// minTxHeap orders entries from lowest priority (index 0) to highest for O(1) eviction peek.
type minTxHeap []*poolEntry

func (h minTxHeap) Len() int { return len(h) }

func (h minTxHeap) Less(i, j int) bool {
	return higherPriority(h[j].tx, h[i].tx)
}

func (h minTxHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].minIdx = i
	h[j].minIdx = j
}

func (h *minTxHeap) Push(x interface{}) {
	e := x.(*poolEntry)
	e.minIdx = len(*h)
	*h = append(*h, e)
}

func (h *minTxHeap) Pop() interface{} {
	old := *h
	n := len(old)
	e := old[n-1]
	old[n-1] = nil
	e.minIdx = -1
	*h = old[:n-1]
	return e
}

// rawTxHeap is used for lightweight temporary priority ordering during Pending/PendingForBlock.
type rawTxHeap []*core.Transaction

func (h rawTxHeap) Len() int           { return len(h) }
func (h rawTxHeap) Less(i, j int) bool { return higherPriority(h[i], h[j]) }
func (h rawTxHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *rawTxHeap) Push(x interface{}) {
	*h = append(*h, x.(*core.Transaction))
}
func (h *rawTxHeap) Pop() interface{} {
	old := *h
	n := len(old)
	x := old[n-1]
	old[n-1] = nil
	*h = old[:n-1]
	return x
}

var (
	_ heap.Interface = (*maxTxHeap)(nil)
	_ heap.Interface = (*minTxHeap)(nil)
	_ heap.Interface = (*rawTxHeap)(nil)
)
