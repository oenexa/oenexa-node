// Package sync provides initial block download (IBD) and chain catch-up.
package sync

import (
	"context"
	"log"
	"math"
	"sync"
	"time"

	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/mempool"
	"github.com/oenexa/oenexa/internal/p2p"
	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/storage"
	"github.com/oenexa/oenexa/internal/vm"
)

var (
	// SyncInterval is how often the syncer polls for new blocks from peers.
	SyncInterval = 5 * time.Second
	// BatchSize is the maximum number of blocks requested per round.
	BatchSize = 64
)

// Syncer drives initial block download and ongoing chain catch-up.
type Syncer struct {
	engine        *consensus.Engine
	st            *state.DB
	store         *storage.BlockStore
	stateStore    *storage.StateStore
	pool          *mempool.Mempool
	vs            *consensus.ValidatorSet
	delegationMgr *consensus.DelegationManager
	node          *p2p.Node
	execVM        *vm.VM
	validatorPub  []byte // fallback key when ValidatorSet is unset in standalone unit tests

	mu                sync.Mutex
	peerHeights       map[string]uint64 // peerID string → last seen height from peer
	peerCursor        int
	chainID           uint64
	fastSyncMinGap    uint64
	requireCommitCert bool
	onBlockApplied    func(*core.Block)
}

// New creates a Syncer. execVM may be nil if smart-contract replay is not needed.
func New(
	engine *consensus.Engine,
	st *state.DB,
	store *storage.BlockStore,
	node *p2p.Node,
	execVM *vm.VM,
	validatorPub []byte,
) *Syncer {
	return &Syncer{
		engine:       engine,
		st:           st,
		store:        store,
		node:         node,
		execVM:       execVM,
		validatorPub: validatorPub,
		peerHeights:  make(map[string]uint64),
	}
}

// SetValidatorSet configures multi-validator signature lookup for synced blocks.
func (s *Syncer) SetValidatorSet(vs *consensus.ValidatorSet) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.vs = vs
}

// SetDelegationManager attaches the on-chain delegation manager updated on synced blocks.
func (s *Syncer) SetDelegationManager(dm *consensus.DelegationManager) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.delegationMgr = dm
}

// SetMempool wires the mempool so committed transactions discovered during sync are purged.
func (s *Syncer) SetMempool(mp *mempool.Mempool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pool = mp
}

// SetStateStore configures atomic LevelDB state flushing during block sync.
func (s *Syncer) SetStateStore(ss *storage.StateStore) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stateStore = ss
}

// SetOnBlockApplied registers an optional callback invoked after a synced block is committed.
func (s *Syncer) SetOnBlockApplied(fn func(*core.Block)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onBlockApplied = fn
}

// SetFastSyncMinGap sets the block height lag at genesis required to attempt snapshot fast sync.
func (s *Syncer) SetFastSyncMinGap(gap uint64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fastSyncMinGap = gap
}

// SetRequireCommitCert enforces >2/3 BFT precommit quorum certificates on synced
// blocks and state snapshots whenever the active validator set has >1 validators.
func (s *Syncer) SetRequireCommitCert(require bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requireCommitCert = require
}

// SetChainID configures the expected network ChainID enforced on synced blocks.
func (s *Syncer) SetChainID(chainID uint64) {
	if s == nil || chainID == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.chainID = chainID
}

func (s *Syncer) effectiveChainID() uint64 {
	s.mu.Lock()
	id := s.chainID
	s.mu.Unlock()
	if id == 0 {
		return core.ChainID
	}
	return id
}

// ObservePeerHeight records the latest height advertised by a peer.
func (s *Syncer) ObservePeerHeight(nodeIDHex string, height uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if height > s.peerHeights[nodeIDHex] {
		s.peerHeights[nodeIDHex] = height
	}
}

// BestPeerHeight returns the highest height seen across all peers.
func (s *Syncer) BestPeerHeight() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var best uint64
	for _, h := range s.peerHeights {
		if h > best {
			best = h
		}
	}
	return best
}

// Run starts the periodic sync loop; blocks until ctx is canceled.
func (s *Syncer) Run(ctx context.Context) {
	ticker := time.NewTicker(SyncInterval)
	defer ticker.Stop()

	log.Println("[sync] syncer started")
	for {
		select {
		case <-ctx.Done():
			log.Println("[sync] syncer stopped")
			return
		case <-ticker.C:
			s.trySync()
		}
	}
}

// trySync performs one bounded catch-up pass if connected peers advertise a higher tip,
// and proactively probes a connected peer when local height equals best known height so
// restarted or newly joined nodes catch up without waiting for passive gossip.
func (s *Syncer) trySync() {
	local := s.engine.Height()
	best := s.BestPeerHeight()
	if best <= local {
		if s.node == nil {
			return
		}
		connPeers := s.node.ConnectedPeers()
		if len(connPeers) == 0 {
			return
		}
		s.mu.Lock()
		idx := s.peerCursor
		s.peerCursor++
		s.mu.Unlock()
		target := connPeers[idx%len(connPeers)]
		res, err := s.node.RequestSync(context.Background(), target, p2p.SyncReq{
			FromHeight: local,
			MaxCount:   uint32(BatchSize), // #nosec G115 -- BatchSize is 64
		})
		if err == nil && len(res.Blocks) > 0 {
			s.ApplyBlocks(res.Blocks)
			if after := s.engine.Height(); after > local {
				s.ObservePeerHeight(target.String(), after)
			}
		}
		return
	}

	s.mu.Lock()
	startIdx := s.peerCursor
	s.peerCursor++
	minGap := s.fastSyncMinGap
	s.mu.Unlock()

	if minGap > 0 && local <= 1 && best-local >= minGap {
		if s.trySnapshotCatchup(startIdx) {
			local = s.engine.Height()
			if best <= local {
				return
			}
		}
	}

	want := local
	log.Printf("[sync] behind peers: local=%d best_peer=%d, catching up…", local, best)
	if s.node == nil {
		return
	}

	const maxBatchesPerTick = 8
	for batches := 0; want < best && batches < maxBatchesPerTick; batches++ {
		batch := BatchSize
		if batch <= 0 {
			break
		}
		var count uint32
		if uint64(batch) > math.MaxUint32 {
			count = math.MaxUint32
		} else {
			count = uint32(batch) // #nosec G115 -- bounded to [1, MaxUint32]
		}
		if remaining := best - want; remaining < uint64(count) {
			count = uint32(remaining) // #nosec G115 -- remaining < count <= MaxUint32
		}

		req := p2p.SyncReq{
			FromHeight: want,
			MaxCount:   count,
		}

		connPeers := s.node.ConnectedPeers()
		if len(connPeers) == 0 {
			_ = s.node.BroadcastSyncReq(context.Background(), req)
			break
		}

		before := s.engine.Height()
		progressed := false
		for attempt := 0; attempt < len(connPeers); attempt++ {
			target := connPeers[(startIdx+batches+attempt)%len(connPeers)]
			res, err := s.node.RequestSync(context.Background(), target, req)
			if err != nil || len(res.Blocks) == 0 {
				continue
			}
			s.ApplyBlocks(res.Blocks)
			if after := s.engine.Height(); after > before {
				want = after
				progressed = true
				break
			}
		}
		if !progressed {
			break
		}
	}
}
