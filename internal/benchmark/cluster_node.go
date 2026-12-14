package benchmark

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mempool"
	"github.com/oenexa/oenexa/internal/node"
	"github.com/oenexa/oenexa/internal/p2p"
	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/storage"
	chainsync "github.com/oenexa/oenexa/internal/sync"
	"github.com/oenexa/oenexa/internal/vm"
)

type clusterTracker struct {
	mu             sync.Mutex
	validators     int
	netDelay       time.Duration
	propStart      map[uint64]time.Time
	propIdxByH     map[uint64]int
	propSeen       map[uint64]map[int]bool
	propSamples    []time.Duration
	commitCounts   map[uint64]int
	lastCommitTime map[uint64]time.Time
	committedBlks  map[uint64]*core.Block
	blockWireSum   int
	blockWireCount int
	voteWireSum    int
	voteWireCount  int
	heightDoneCh   chan uint64
}

func newClusterTracker(validators int, netDelay time.Duration, blocks int) *clusterTracker {
	return &clusterTracker{
		validators:     validators,
		netDelay:       netDelay,
		propStart:      make(map[uint64]time.Time),
		propIdxByH:     make(map[uint64]int),
		propSeen:       make(map[uint64]map[int]bool),
		commitCounts:   make(map[uint64]int),
		lastCommitTime: make(map[uint64]time.Time),
		committedBlks:  make(map[uint64]*core.Block),
		heightDoneCh:   make(chan uint64, blocks+4),
	}
}

type clusterBenchNode struct {
	idx        int
	wallet     *crypto.Wallet
	blockDB    *storage.DB
	stateDB    *storage.DB
	blockStore *storage.BlockStore
	stateStore *storage.StateStore
	st         *state.DB
	pool       *mempool.Mempool
	execVM     *vm.VM
	eng        *consensus.Engine
	p2pNode    *p2p.Node
	syncer     *chainsync.Syncer
	baseCancel context.CancelFunc
	shutMu     sync.RWMutex
	closed     bool
	wg         sync.WaitGroup
}

func (cn *clusterBenchNode) dispatchDelayed(delay time.Duration, ctx context.Context, fn func()) {
	if delay <= 0 {
		fn()
		return
	}
	cn.shutMu.RLock()
	if cn.closed {
		cn.shutMu.RUnlock()
		return
	}
	cn.wg.Add(1)
	cn.shutMu.RUnlock()
	go func() {
		defer cn.wg.Done()
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			fn()
		}
	}()
}

func (cn *clusterBenchNode) close() {
	cn.shutMu.Lock()
	cn.closed = true
	cn.shutMu.Unlock()
	if cn.baseCancel != nil {
		cn.baseCancel()
	}
	cn.wg.Wait()
	if cn.p2pNode != nil {
		_ = cn.p2pNode.Close()
	}
	if cn.execVM != nil {
		cn.execVM.Close(context.Background())
	}
	if cn.blockDB != nil {
		_ = cn.blockDB.Close()
	}
	if cn.stateDB != nil {
		_ = cn.stateDB.Close()
	}
}

func startBenchClusterNode(
	idx int, dir string, w *crypto.Wallet, genesis *core.Block,
	allocs map[[crypto.AddressSize]byte]uint64, vs *consensus.ValidatorSet, tr *clusterTracker,
) (*clusterBenchNode, error) {
	bdb, err := storage.Open(filepath.Join(dir, "blocks"))
	if err != nil {
		return nil, err
	}
	sdb, err := storage.Open(filepath.Join(dir, "state"))
	if err != nil {
		_ = bdb.Close()
		return nil, err
	}
	bs := storage.NewBlockStore(bdb)
	ss := storage.NewStateStore(sdb)
	if err := bs.Migrate(); err != nil {
		_ = bdb.Close()
		_ = sdb.Close()
		return nil, err
	}
	st := state.NewStateDB()
	for addr, bal := range allocs {
		st.SetAccount(addr, &state.Account{Balance: bal})
	}
	if err := bs.PutBlock(genesis); err != nil {
		_ = bdb.Close()
		_ = sdb.Close()
		return nil, err
	}
	if err := ss.SaveState(st); err != nil {
		_ = bdb.Close()
		_ = sdb.Close()
		return nil, err
	}
	if err := bs.UpdateTip(0, genesis.Hash); err != nil {
		_ = bdb.Close()
		_ = sdb.Close()
		return nil, err
	}
	st, err = ss.LoadState()
	if err != nil {
		_ = bdb.Close()
		_ = sdb.Close()
		return nil, err
	}

	pool := mempool.New(10_000)
	signer, err := consensus.OpenPersistentLocalSigner(w.Address, w.PublicKey, w.PrivateKey, filepath.Join(dir, "validator_hwm.json"))
	if err != nil {
		_ = bdb.Close()
		_ = sdb.Close()
		return nil, err
	}
	eng := consensus.NewEngineWithSigner(signer, vs, st, pool, genesis, nil, nil)
	eng.SetBlockLoaders(bs.GetBlockByHeight, bs.GetBlock)

	p2pNode, err := p2p.NewNode(p2p.NewIdentity(w.PublicKey, w.PrivateKey, "127.0.0.1:0"), 0)
	if err != nil {
		_ = bdb.Close()
		_ = sdb.Close()
		return nil, err
	}
	syncer := chainsync.New(eng, st, bs, p2pNode, nil, nil)
	syncer.SetValidatorSet(vs)
	syncer.SetStateStore(ss)
	syncer.SetMempool(pool)

	baseCtx, baseCancel := context.WithCancel(context.Background())
	cn := &clusterBenchNode{
		idx: idx, wallet: w, blockDB: bdb, stateDB: sdb, blockStore: bs,
		stateStore: ss, st: st, pool: pool, eng: eng, p2pNode: p2pNode, syncer: syncer, baseCancel: baseCancel,
	}

	wireBenchHooks(cn, bs, ss, st, eng, p2pNode, tr, baseCtx)

	if err := p2pNode.Start(baseCtx); err != nil {
		cn.close()
		return nil, err
	}
	return cn, nil
}

func wireBenchHooks(
	cn *clusterBenchNode,
	bs *storage.BlockStore, ss *storage.StateStore, st *state.DB,
	eng *consensus.Engine, p2pNode *p2p.Node, tr *clusterTracker, baseCtx context.Context,
) {
	eng.OnBlockCommitted = func(blk *core.Block, results []*state.TxResult) error {
		if err := bs.PutBlockWithReceipts(blk, node.BuildReceipts(blk, results)); err != nil {
			return err
		}
		if err := ss.SaveState(st); err != nil {
			return err
		}
		if err := bs.UpdateTip(blk.Header.Height, blk.Hash); err != nil {
			return err
		}
		now := time.Now()
		tr.mu.Lock()
		tr.committedBlks[blk.Header.Height] = blk
		tr.commitCounts[blk.Header.Height]++
		if prev := tr.lastCommitTime[blk.Header.Height]; now.After(prev) {
			tr.lastCommitTime[blk.Header.Height] = now
		}
		done := tr.commitCounts[blk.Header.Height] == tr.validators
		tr.mu.Unlock()
		if done {
			select {
			case tr.heightDoneCh <- blk.Header.Height:
			default:
			}
		}
		return nil
	}
	eng.OnBlockBroadcast = func(blk *core.Block) {
		wLen := gobEncodedLen(blk)
		tr.mu.Lock()
		tr.blockWireSum += wLen
		tr.blockWireCount++
		tr.mu.Unlock()
		cn.dispatchDelayed(tr.netDelay, baseCtx, func() {
			_ = p2pNode.BroadcastBlock(baseCtx, blk)
		})
	}
	eng.OnVoteBroadcast = func(v *consensus.Vote) {
		data, jErr := json.Marshal(v)
		if jErr != nil {
			return
		}
		tr.mu.Lock()
		tr.voteWireSum += len(data)
		tr.voteWireCount++
		tr.mu.Unlock()
		cn.dispatchDelayed(tr.netDelay, baseCtx, func() {
			_ = p2pNode.BroadcastVote(baseCtx, data)
		})
	}

	p2pNode.OnBlockReceived = func(_ peer.ID, blk *core.Block) error {
		if blk != nil {
			now := time.Now()
			tr.mu.Lock()
			if blk.Header.Height > 0 && tr.propIdxByH[blk.Header.Height] != cn.idx {
				if tr.propSeen[blk.Header.Height] == nil {
					tr.propSeen[blk.Header.Height] = make(map[int]bool)
				}
				if !tr.propSeen[blk.Header.Height][cn.idx] {
					tr.propSeen[blk.Header.Height][cn.idx] = true
					if start, ok := tr.propStart[blk.Header.Height]; ok {
						tr.propSamples = append(tr.propSamples, now.Sub(start))
					}
				}
			}
			tr.mu.Unlock()
			curH := eng.Height()
			if blk.Header.Height < curH {
				if existing := eng.BlockByHeight(blk.Header.Height); existing != nil && existing.Hash == blk.Hash {
					return nil
				}
			} else if blk.Header.Height > curH {
				return p2p.ErrBlockDeferred
			}
		}
		err := eng.ProcessProposal(blk)
		if errors.Is(err, consensus.ErrWrongRoundProposer) {
			return p2p.ErrBlockDeferred
		}
		return err
	}
	p2pNode.OnVoteValidated = func(_ peer.ID, data []byte) error {
		var v consensus.Vote
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		return eng.ProcessVote(&v)
	}
}
