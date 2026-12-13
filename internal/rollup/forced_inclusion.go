package rollup

import (
	"errors"
	"fmt"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

const defaultForcedInclusionWindow uint64 = 3

type forcedTxEntry struct {
	tx           *core.Transaction
	hash         [crypto.HashSize]byte
	enqueuedAtL1 uint64
}

// SetForcedInclusionWindow configures how many L1 blocks may elapse before an
// unincluded forced transaction blocks non-compliant sequencer batches.
func (b *L1Bridge) SetForcedInclusionWindow(blocks uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if blocks > 0 {
		b.forcedWindow = blocks
	}
}

// ForceTransaction submits a censorship-resistant L2 transaction directly on L1.
// Any subsequent batch submitted after forcedWindow must include it.
func (b *L1Bridge) ForceTransaction(tx *core.Transaction) error {
	if b == nil || tx == nil {
		return errors.New("l1 bridge: transaction cannot be nil")
	}
	if err := tx.Verify(); err != nil {
		return fmt.Errorf("l1 bridge: invalid forced transaction signature: %w", err)
	}
	h := tx.ComputeHash()

	b.mu.Lock()
	defer b.mu.Unlock()
	for _, entry := range b.forcedQueue {
		if entry.hash == h {
			return errors.New("l1 bridge: transaction already in forced inclusion queue")
		}
	}
	b.forcedQueue = append(b.forcedQueue, forcedTxEntry{
		tx:           tx,
		hash:         h,
		enqueuedAtL1: b.l1Block,
	})
	return nil
}

// ForcedQueueLen returns the count of pending L1-forced transactions.
func (b *L1Bridge) ForcedQueueLen() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.forcedQueue)
}

// SetChallengeWindow enables an optimistic/ZK dispute period in L1 blocks before
// submitted batches become finalized.
func (b *L1Bridge) SetChallengeWindow(blocks uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.challengeWindow = blocks
	if blocks == 0 && b.lastBatchID > b.finalizedID {
		b.finalizedID = b.lastBatchID
		b.finalizedRoot = b.currentL2Root
	}
}

// AdvanceL1Block advances the simulated L1 block clock and finalizes unchallenged
// batches whose challenge window has elapsed.
func (b *L1Bridge) AdvanceL1Block(delta uint64) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.l1Block += delta
	finalized := 0
	for id := b.finalizedID + 1; id <= b.lastBatchID; id++ {
		accAt, ok := b.acceptedAtL1[id]
		if !ok {
			break
		}
		if b.challengeWindow == 0 || b.l1Block >= accAt+b.challengeWindow {
			b.finalizedID = id
			b.finalizedRoot = b.batchHistory[id].PostRoot
			finalized++
		} else {
			break
		}
	}
	return finalized
}

// ChallengeBatch disputes an unfinalized batch inside the challenge window,
// rolling back b.currentL2Root to the last pre-challenge state root and clearing
// invalid batches from batchID onward.
func (b *L1Bridge) ChallengeBatch(batchID uint64, reason string) error {
	if reason == "" {
		return errors.New("l1 bridge: empty challenge reason")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if batchID == 0 || batchID > b.lastBatchID {
		return errors.New("l1 bridge: unknown batch ID")
	}
	if batchID <= b.finalizedID {
		return errors.New("l1 bridge: cannot challenge already finalized batch")
	}
	target, ok := b.batchHistory[batchID]
	if !ok {
		return errors.New("l1 bridge: batch missing")
	}
	accAt := b.acceptedAtL1[batchID]
	if b.challengeWindow == 0 || b.l1Block >= accAt+b.challengeWindow {
		return errors.New("l1 bridge: challenge window elapsed")
	}

	b.currentL2Root = target.PreRoot
	for id := batchID; id <= b.lastBatchID; id++ {
		if old := b.batchHistory[id]; old != nil {
			delete(b.seenBatchHashes, old.Hash())
		}
		delete(b.batchHistory, id)
		delete(b.acceptedAtL1, id)
	}
	b.lastBatchID = batchID - 1
	return nil
}

// FinalizedRoot returns the latest L2 state root finalized past the dispute window.
func (b *L1Bridge) FinalizedRoot() [crypto.HashSize]byte {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.finalizedRoot
}

func (b *L1Bridge) enforceForcedInclusionLocked(included map[[crypto.HashSize]byte]bool) error {
	if b.forcedWindow == 0 || len(b.forcedQueue) == 0 {
		return nil
	}
	for _, entry := range b.forcedQueue {
		if b.l1Block >= entry.enqueuedAtL1+b.forcedWindow && !included[entry.hash] {
			return fmt.Errorf("l1 bridge: forced transaction %x overdue past %d L1 blocks",
				entry.hash[:4], b.forcedWindow)
		}
	}
	return nil
}

func (b *L1Bridge) consumeForcedLocked(included map[[crypto.HashSize]byte]bool) {
	if len(b.forcedQueue) == 0 {
		return
	}
	kept := b.forcedQueue[:0]
	for _, entry := range b.forcedQueue {
		if !included[entry.hash] {
			kept = append(kept, entry)
		}
	}
	b.forcedQueue = kept
}
