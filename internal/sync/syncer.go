// Package sync provides initial block download (IBD) and chain catch-up.
package sync

import (
	"context"
	"log"
	"math"
	"math/bits"
	"sync"
	"time"

	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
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
	engine       *consensus.Engine
	st           *state.DB
	store        *storage.BlockStore
	stateStore   *storage.StateStore
	pool         *mempool.Mempool
	vs           *consensus.ValidatorSet
	node         *p2p.Node
	execVM       *vm.VM
	validatorPub []byte // fallback key when ValidatorSet is unset in standalone unit tests

	mu          sync.Mutex
	peerHeights map[string]uint64 // peerID string → last seen height from peer
	chainID     uint64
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

// trySync performs one bounded catch-up pass if connected peers advertise a higher tip.
func (s *Syncer) trySync() {
	local := s.engine.Height()
	best := s.BestPeerHeight()
	if best <= local {
		return
	}

	want := local
	log.Printf("[sync] behind peers: local=%d best_peer=%d, catching up…", local, best)

	var peers []string
	if s.node != nil {
		for _, pid := range s.node.ConnectedPeers() {
			peers = append(peers, pid.String())
		}
	}
	_ = peers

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

		if s.node != nil {
			connPeers := s.node.ConnectedPeers()
			if len(connPeers) > 0 {
				target := connPeers[batches%len(connPeers)]
				res, err := s.node.RequestSync(context.Background(), target, req)
				if err == nil && len(res.Blocks) > 0 {
					s.ApplyBlocks(res.Blocks)
				}
			} else {
				_ = s.node.BroadcastSyncReq(context.Background(), req)
			}
		}
		want += uint64(count)
	}
}

// ApplyBlocks validates and applies a slice of blocks received during sync.
// Blocks failing full consensus header, signature, timestamp, BaseFee, MerkleRoot,
// or StateRoot checks are rejected deterministically.
func (s *Syncer) ApplyBlocks(blocks []*core.Block) {
	if s == nil || s.engine == nil {
		return
	}
	s.mu.Lock()
	vs := s.vs
	pool := s.pool
	stateStore := s.stateStore
	s.mu.Unlock()

	for _, blk := range blocks {
		if blk == nil {
			continue
		}
		localHeight := s.engine.Height()
		if localHeight == 0 || blk.Header.Height != localHeight {
			continue
		}
		if err := blk.ValidateBasic(); err != nil {
			log.Printf("[sync] invalid block header at h=%d: %v", blk.Header.Height, err)
			continue
		}

		// Resolve proposer public key from ValidatorSet (or single-key test fallback).
		pubKey := s.validatorPub
		if vs != nil {
			val := vs.Get(blk.Header.ValidatorAddr)
			if val == nil || val.VotingPower == 0 || len(val.PublicKey) != crypto.PublicKeySize {
				log.Printf("[sync] unknown or unkeyed validator %x at h=%d", blk.Header.ValidatorAddr[:4], blk.Header.Height)
				continue
			}
			pubKey = val.PublicKey
		}
		if len(pubKey) != crypto.PublicKeySize {
			log.Printf("[sync] missing validator pubkey for h=%d", blk.Header.Height)
			continue
		}
		if err := blk.VerifyValidatorSig(pubKey); err != nil {
			log.Printf("[sync] invalid block sig at h=%d: %v", blk.Header.Height, err)
			continue
		}

		// Parent linkage & timestamp monotonicity / drift check.
		prev := s.engine.BlockByHeight(localHeight - 1)
		if prev == nil || blk.Header.PrevHash != prev.Hash {
			log.Printf("[sync] prev-hash mismatch at h=%d", blk.Header.Height)
			continue
		}
		if blk.Header.Timestamp <= prev.Header.Timestamp {
			log.Printf("[sync] timestamp %d not strictly after parent %d at h=%d", blk.Header.Timestamp, prev.Header.Timestamp, blk.Header.Height)
			continue
		}
		if blk.Header.Timestamp > time.Now().Add(consensus.MaxFutureBlockDrift).UnixNano() {
			log.Printf("[sync] timestamp %d exceeds future drift at h=%d", blk.Header.Timestamp, blk.Header.Height)
			continue
		}

		// Verify transaction signatures, hashes, and Merkle root before execution.
		expectedChainID := s.effectiveChainID()
		txHashes := make([][crypto.HashSize]byte, len(blk.Txs))
		invalidTx := false
		for i, tx := range blk.Txs {
			if tx == nil {
				invalidTx = true
				break
			}
			if err := tx.ValidateForChain(expectedChainID); err != nil {
				log.Printf("[sync] invalid tx at h=%d idx=%d: %v", blk.Header.Height, i, err)
				invalidTx = true
				break
			}
			txHashes[i] = tx.Hash
		}
		if invalidTx {
			continue
		}
		if core.ComputeMerkleRoot(txHashes) != blk.Header.MerkleRoot {
			log.Printf("[sync] merkle root mismatch at h=%d", blk.Header.Height)
			continue
		}

		var snap *state.DB
		var receipts []*storage.TxReceipt
		var totalGas, totalBurned, totalTip uint64
		var burnedFees, reward uint64

		if s.st != nil {
			snap = s.st.Snapshot()
			execBaseFee := prev.Header.BaseFee
			receipts = make([]*storage.TxReceipt, len(blk.Txs))
			execFailed := false

			for i, tx := range blk.Txs {
				res, err := state.ApplyTransaction(snap, tx, core.BlockGasLimit-totalGas, s.execVM, execBaseFee)
				if err != nil {
					log.Printf("[sync] ApplyTransaction h=%d idx=%d: %v", blk.Header.Height, i, err)
					execFailed = true
					break
				}
				totalGas += res.GasUsed
				totalBurned += res.BurnedFee
				totalTip += res.ValidatorTip
				errStr := ""
				if res.Error != nil {
					errStr = res.Error.Error()
				}
				receipts[i] = &storage.TxReceipt{
					TxHash:       tx.Hash,
					BlockHash:    blk.Hash,
					BlockHeight:  blk.Header.Height,
					TxIndex:      uint32(i), // #nosec G115 -- block tx count bounded
					GasUsed:      res.GasUsed,
					FeeCollected: res.FeeCollected,
					BurnedFee:    res.BurnedFee,
					ValidatorTip: res.ValidatorTip,
					Success:      res.Success,
					Error:        errStr,
					ReturnData:   res.ReturnData,
				}
			}
			if execFailed {
				continue
			}

			if totalGas != blk.Header.GasUsed {
				log.Printf("[sync] gas used mismatch at h=%d: header=%d computed=%d", blk.Header.Height, blk.Header.GasUsed, totalGas)
				continue
			}
			if totalBurned != blk.Header.BurnedFees {
				log.Printf("[sync] burned fees mismatch at h=%d: header=%d computed=%d", blk.Header.Height, blk.Header.BurnedFees, totalBurned)
				continue
			}
			expectedBaseFee := core.NextBaseFee(execBaseFee, totalGas)
			if blk.Header.BaseFee != expectedBaseFee {
				log.Printf("[sync] base fee mismatch at h=%d: header=%d expected=%d", blk.Header.Height, blk.Header.BaseFee, expectedBaseFee)
				continue
			}

			reward = core.BlockReward(blk.Header.Height)
			burnedFees = totalBurned
			income, carry := bits.Add64(totalTip, reward, 0)
			if carry != 0 {
				continue
			}
			if income > 0 {
				valAcc := snap.GetAccount(blk.Header.ValidatorAddr)
				newBal, c2 := bits.Add64(valAcc.Balance, income, 0)
				if c2 != 0 {
					continue
				}
				valAcc.Balance = newBal
				snap.SetAccount(blk.Header.ValidatorAddr, valAcc)
			}

			// Verify & apply deterministic equivocation evidence if present.
			if err := verifyAndSlashSyncedEvidence(snap, vs, blk.Evidence, blk.Header.Height); err != nil {
				log.Printf("[sync] invalid equivocation evidence at h=%d: %v", blk.Header.Height, err)
				continue
			}

			// Mandatory non-skippable state root verification (ZeroHash NEVER bypasses).
			computedRoot := snap.PreviewRoot()
			if computedRoot != blk.Header.StateRoot {
				log.Printf("[sync] state root mismatch at h=%d: header=%s computed=%s",
					blk.Header.Height, crypto.ToHex(blk.Header.StateRoot), crypto.ToHex(computedRoot))
				continue
			}

			// Persist block and receipts before applying state mutations in memory.
			if s.store != nil {
				if err := s.store.PutBlockWithReceipts(blk, receipts); err != nil {
					log.Printf("[sync] store block h=%d: %v", blk.Header.Height, err)
					continue
				}
			}

			s.st.Apply(snap)
		} else if s.store != nil {
			if err := s.store.PutBlockWithReceipts(blk, receipts); err != nil {
				log.Printf("[sync] store block h=%d: %v", blk.Header.Height, err)
				continue
			}
		}

		// Commit state and tip atomically in order.
		if s.st != nil {
			if stateStore != nil {
				if err := stateStore.SaveState(s.st); err != nil {
					log.Printf("[sync] stateStore.SaveState h=%d: %v", blk.Header.Height, err)
					continue
				}
			} else if _, err := s.st.CommitAndFlush(); err != nil {
				log.Printf("[sync] failed to flush state db h=%d: %v", blk.Header.Height, err)
				continue
			}
		}
		if s.store != nil {
			if err := s.store.UpdateTip(blk.Header.Height, blk.Hash); err != nil {
				log.Printf("[sync] update tip h=%d: %v", blk.Header.Height, err)
				continue
			}
		}

		// Apply validator set slash after durable commit.
		if vs != nil {
			for _, ev := range blk.Evidence {
				vs.Slash(ev.Voter, 1)
			}
		}

		if pool != nil {
			pool.PurgeCommitted(blk.Txs)
		}
		if s.engine != nil {
			s.engine.InjectBlock(blk)
		}
		log.Printf("[sync] applied block h=%d hash=%s txs=%d burned=%d reward=%d",
			blk.Header.Height, crypto.ToHex(blk.Hash)[:12]+"…", len(blk.Txs), burnedFees, reward)
	}
}

func verifyAndSlashSyncedEvidence(st *state.DB, vs *consensus.ValidatorSet, evidence []core.EquivocationEvidence, height uint64) error {
	if len(evidence) == 0 {
		return nil
	}
	seen := make(map[[crypto.AddressSize]byte]bool, len(evidence))
	for _, ev := range evidence {
		if ev.HashA == ev.HashB || ev.Height == 0 || ev.Height > height {
			return errBadSyncedEvidence
		}
		if vs != nil && !vs.Contains(ev.Voter) {
			return errBadSyncedEvidence
		}
		vA := &consensus.Vote{Type: ev.VoteType, Height: ev.Height, Round: ev.Round, BlockHash: ev.HashA, Voter: ev.Voter, PublicKey: ev.PublicKey, Signature: ev.SigA}
		vB := &consensus.Vote{Type: ev.VoteType, Height: ev.Height, Round: ev.Round, BlockHash: ev.HashB, Voter: ev.Voter, PublicKey: ev.PublicKey, Signature: ev.SigB}
		if err := vA.Verify(); err != nil {
			return err
		}
		if err := vB.Verify(); err != nil {
			return err
		}
		if !seen[ev.Voter] {
			seen[ev.Voter] = true
			acc := st.GetAccount(ev.Voter)
			if acc != nil && acc.Balance > 0 {
				acc.Balance -= acc.Balance / 10
				st.SetAccount(ev.Voter, acc)
			}
		}
	}
	return nil
}

var errBadSyncedEvidence = &syncErr{msg: "invalid equivocation evidence"}

type syncErr struct{ msg string }

func (e *syncErr) Error() string { return e.msg }
