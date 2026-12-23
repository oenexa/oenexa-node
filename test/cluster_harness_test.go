package test_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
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

type clusterNode struct {
	wallet     *crypto.Wallet
	dir        string
	blockDB    *storage.DB
	stateDB    *storage.DB
	blockStore *storage.BlockStore
	stateStore *storage.StateStore
	st         *state.DB
	pool       *mempool.Mempool
	execVM     *vm.VM
	engine     *consensus.Engine
	p2pNode    *p2p.Node
	syncer     *chainsync.Syncer

	wg              sync.WaitGroup
	baseCancel      context.CancelFunc
	engineMu        sync.Mutex
	engineCancel    context.CancelFunc
	engineDone      chan struct{}
	acceptConsensus atomic.Bool
	voteGate        sync.RWMutex
}

func startClusterNode(
	t *testing.T,
	dir string,
	w *crypto.Wallet,
	isValidator bool,
	genesis *core.Block,
	genesisAllocs map[[crypto.AddressSize]byte]uint64,
	vs *consensus.ValidatorSet,
) *clusterNode {
	t.Helper()

	bdb, err := storage.Open(filepath.Join(dir, "blocks"))
	if err != nil {
		t.Fatalf("open block db: %v", err)
	}
	sdb, err := storage.Open(filepath.Join(dir, "state"))
	if err != nil {
		_ = bdb.Close()
		t.Fatalf("open state db: %v", err)
	}

	bs := storage.NewBlockStore(bdb)
	ss := storage.NewStateStore(sdb)
	if err := bs.Migrate(); err != nil {
		_ = bdb.Close()
		_ = sdb.Close()
		t.Fatalf("migrate block store: %v", err)
	}

	hasTip, err := bs.HasTip()
	if err != nil {
		_ = bdb.Close()
		_ = sdb.Close()
		t.Fatalf("HasTip: %v", err)
	}

	var st *state.DB
	chain := []*core.Block{genesis}
	if !hasTip {
		st = state.NewStateDB()
		for addr, bal := range genesisAllocs {
			st.SetAccount(addr, &state.Account{Balance: bal})
		}
		if err := bs.PutBlock(genesis); err != nil {
			t.Fatalf("PutBlock genesis: %v", err)
		}
		if err := ss.SaveState(st); err != nil {
			t.Fatalf("SaveState genesis: %v", err)
		}
		if err := bs.UpdateTip(0, genesis.Hash); err != nil {
			t.Fatalf("UpdateTip genesis: %v", err)
		}
		st, err = ss.LoadState()
		if err != nil {
			t.Fatalf("LoadState genesis: %v", err)
		}
	} else {
		tipH, _, err := bs.GetTip()
		if err != nil {
			t.Fatalf("GetTip: %v", err)
		}
		st, err = ss.LoadState()
		if err != nil {
			t.Fatalf("LoadState restart: %v", err)
		}
		for h := uint64(1); h <= tipH; h++ {
			blk, err := bs.GetBlockByHeight(h)
			if err != nil {
				break
			}
			chain = append(chain, blk)
		}
	}

	pool := mempool.New(10_000)
	execVM, err := vm.NewVM(context.Background())
	if err != nil {
		t.Fatalf("NewVM: %v", err)
	}

	var eng *consensus.Engine
	if isValidator {
		signer, err := consensus.OpenPersistentLocalSigner(
			w.Address, w.PublicKey, w.PrivateKey, filepath.Join(dir, "validator_hwm.json"),
		)
		if err != nil {
			t.Fatalf("OpenPersistentLocalSigner: %v", err)
		}
		eng = consensus.NewEngineWithSigner(signer, vs, st, pool, chain[0], execVM, nil)
	} else {
		eng = consensus.NewEngine(w.Address, w.PublicKey, w.PrivateKey, vs, st, pool, chain[0], execVM, nil)
	}
	eng.SetBlockLoaders(bs.GetBlockByHeight, bs.GetBlock)
	eng.OnBlockCommitted = func(blk *core.Block, results []*state.TxResult) error {
		receipts := node.BuildReceipts(blk, results)
		if err := bs.PutBlockWithReceipts(blk, receipts); err != nil {
			return err
		}
		if err := ss.SaveState(st); err != nil {
			return err
		}
		return bs.UpdateTip(blk.Header.Height, blk.Hash)
	}
	for i := 1; i < len(chain); i++ {
		if chain[i] != nil {
			eng.InjectBlock(chain[i])
		}
	}

	p2pNode, err := p2p.NewNode(p2p.NewIdentity(w.PublicKey, w.PrivateKey, "127.0.0.1:0"), 0)
	if err != nil {
		t.Fatalf("NewNode: %v", err)
	}

	syncer := chainsync.New(eng, st, bs, p2pNode, execVM, nil)
	syncer.SetValidatorSet(vs)
	syncer.SetStateStore(ss)
	syncer.SetMempool(pool)

	cn := &clusterNode{
		wallet:     w,
		dir:        dir,
		blockDB:    bdb,
		stateDB:    sdb,
		blockStore: bs,
		stateStore: ss,
		st:         st,
		pool:       pool,
		execVM:     execVM,
		engine:     eng,
		p2pNode:    p2pNode,
		syncer:     syncer,
	}

	baseCtx, baseCancel := context.WithCancel(context.Background())
	cn.baseCancel = baseCancel

	eng.OnVoteBroadcast = func(v *consensus.Vote) {
		if data, err := json.Marshal(v); err == nil {
			_ = p2pNode.BroadcastVote(baseCtx, data)
		}
	}
	eng.OnBlockBroadcast = func(blk *core.Block) {
		_ = p2pNode.BroadcastBlock(baseCtx, blk)
	}

	p2pNode.OnTxReceived = func(_ peer.ID, tx *core.Transaction) error {
		var baseFee uint64
		if h := eng.Height(); h > 0 {
			if tip := eng.BlockByHeight(h - 1); tip != nil {
				baseFee = tip.Header.BaseFee
			}
		}
		if err := mempool.ValidateTxState(tx, st, baseFee); err != nil {
			return err
		}
		return pool.Add(tx)
	}
	p2pNode.OnBlockReceived = func(pid peer.ID, blk *core.Block) error {
		cn.voteGate.RLock()
		defer cn.voteGate.RUnlock()
		if !cn.acceptConsensus.Load() {
			return nil
		}
		if blk != nil {
			syncer.ObservePeerHeight(pid.String(), blk.Header.Height+1)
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
	p2pNode.OnVoteValidated = func(pid peer.ID, data []byte) error {
		cn.voteGate.RLock()
		defer cn.voteGate.RUnlock()
		if !cn.acceptConsensus.Load() {
			return nil
		}
		var v consensus.Vote
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		if v.Height > eng.Height() {
			syncer.ObservePeerHeight(pid.String(), v.Height)
		}
		return eng.ProcessVote(&v)
	}
	syncResponder := func(req p2p.SyncReq) p2p.SyncRes {
		count := req.MaxCount
		if count == 0 || count > 128 {
			count = 128
		}
		var blocks []*core.Block
		for i := uint32(0); i < count; i++ {
			blk, err := bs.GetBlockByHeight(req.FromHeight + uint64(i))
			if err != nil || blk == nil {
				break
			}
			blocks = append(blocks, blk)
		}
		return p2p.SyncRes{Blocks: blocks}
	}
	p2pNode.SetSyncResponder(syncResponder)
	p2pNode.OnSyncReq = func(req p2p.SyncReq) {
		res := syncResponder(req)
		if len(res.Blocks) > 0 {
			_ = p2pNode.BroadcastSyncRes(baseCtx, res)
		}
	}
	p2pNode.OnSyncRes = func(res p2p.SyncRes) {
		syncer.ApplyBlocks(res.Blocks)
	}

	if err := p2pNode.Start(baseCtx); err != nil {
		t.Fatalf("p2p.Start: %v", err)
	}

	// Drain CommitCh to broadcast finalized blocks & clear pending mempool txs.
	cn.wg.Add(2)
	go func() {
		defer cn.wg.Done()
		for {
			select {
			case <-baseCtx.Done():
				return
			case blk := <-eng.CommitCh():
				if blk != nil {
					_ = p2pNode.BroadcastBlock(baseCtx, blk)
				}
			}
		}
	}()
	go func() {
		defer cn.wg.Done()
		syncer.Run(baseCtx)
	}()

	return cn
}

func (cn *clusterNode) startConsensus() {
	cn.engineMu.Lock()
	defer cn.engineMu.Unlock()
	if cn.engineCancel != nil {
		return
	}
	cn.acceptConsensus.Store(true)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	cn.engineCancel = cancel
	cn.engineDone = done
	go func() {
		defer close(done)
		cn.engine.Run(ctx)
	}()
}

func (cn *clusterNode) stopConsensus() {
	cn.acceptConsensus.Store(false)
	cn.engineMu.Lock()
	cancel := cn.engineCancel
	done := cn.engineDone
	cn.engineCancel = nil
	cn.engineDone = nil
	cn.engineMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	// Drain any in-flight P2P vote/block callbacks before returning.
	cn.voteGate.Lock()
	cn.acceptConsensus.Store(false)
	cn.voteGate.Unlock()
}

func (cn *clusterNode) stop() {
	cn.stopConsensus()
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

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out after %v waiting for: %s", timeout, desc)
}
