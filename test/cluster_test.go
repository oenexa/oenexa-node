package test_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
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

	wg           sync.WaitGroup
	baseCancel   context.CancelFunc
	engineMu     sync.Mutex
	engineCancel context.CancelFunc
	engineDone   chan struct{}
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

func TestCluster_MultiNodeConsensusSyncPartitionRestartInvalid(t *testing.T) {
	origSyncInterval := chainsync.SyncInterval
	chainsync.SyncInterval = 150 * time.Millisecond
	defer func() { chainsync.SyncInterval = origSyncInterval }()

	// Create 4 validator wallets, 1 observer wallet, and 2 user wallets.
	valWallets := make([]*crypto.Wallet, 4)
	valAddrs := make([][crypto.AddressSize]byte, 4)
	validators := make([]*consensus.Validator, 4)
	for i := 0; i < 4; i++ {
		w, err := crypto.NewWallet()
		if err != nil {
			t.Fatalf("validator wallet %d: %v", i, err)
		}
		valWallets[i] = w
		valAddrs[i] = w.Address
		validators[i] = &consensus.Validator{
			Address:     w.Address,
			PublicKey:   w.PublicKey,
			VotingPower: 1,
		}
	}
	obsWallet, _ := crypto.NewWallet()
	alice, _ := crypto.NewWallet()
	bob, _ := crypto.NewWallet()

	vs, err := consensus.NewValidatorSet(validators)
	if err != nil {
		t.Fatalf("NewValidatorSet: %v", err)
	}
	genesisCfg := core.DefaultGenesisConfig(valAddrs)
	genesisCfg.Allocations[alice.Address] = 10_000 * core.OneONXC
	genesisBlk := genesisCfg.Build()

	nodeDirs := make([]string, 4)
	nodes := make([]*clusterNode, 4)
	for i := 0; i < 4; i++ {
		nodeDirs[i] = t.TempDir()
		nodes[i] = startClusterNode(t, nodeDirs[i], valWallets[i], true, genesisBlk, genesisCfg.Allocations, vs)
	}
	t.Cleanup(func() {
		for _, cn := range nodes {
			if cn != nil {
				cn.stop()
			}
		}
	})

	// Connect all 4 validators into a full P2P mesh.
	connCtx, connCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer connCancel()
	for i := 0; i < 4; i++ {
		for j := i + 1; j < 4; j++ {
			if err := nodes[j].p2pNode.Connect(connCtx, nodes[i].p2pNode.ListenAddrs()[0]); err != nil {
				t.Fatalf("mesh connect %d -> %d: %v", j, i, err)
			}
		}
	}
	// Let GossipSub establish topic meshes before consensus begins.
	time.Sleep(1500 * time.Millisecond)

	// Start BFT block production across all 4 validators.
	for _, cn := range nodes {
		cn.startConsensus()
	}

	// Submit a real signed Alice -> Bob transfer via node[0]'s mempool + P2P gossip.
	tx0 := core.NewTransfer(alice.Address, bob.Address, alice.PublicKey, 0, 50*core.OneONXC, core.InitialBaseFee)
	if err := tx0.Sign(alice.PrivateKey); err != nil {
		t.Fatalf("sign tx0: %v", err)
	}
	if err := nodes[0].pool.Add(tx0); err != nil {
		t.Fatalf("pool.Add tx0: %v", err)
	}
	_ = nodes[0].p2pNode.BroadcastTx(connCtx, tx0)

	// Wait until all 4 validators agree on height >= 3 (blocks 0, 1, 2 committed; Height()==NextHeight>=3).
	waitUntil(t, 20*time.Second, "all 4 validators reach chain height >= 3", func() bool {
		for _, cn := range nodes {
			if cn.engine.Height() < 3 {
				return false
			}
		}
		return true
	})

	// Pause consensus cleanly across all 4 validators and align all validators
	// to the highest committed height before asserting deterministic state.
	for _, cn := range nodes {
		cn.stopConsensus()
	}
	var maxH uint64
	var tipOwner *clusterNode
	for _, cn := range nodes {
		if h := cn.engine.Height(); h > maxH {
			maxH = h
			tipOwner = cn
		}
	}
	for _, cn := range nodes {
		if cn.engine.Height() < maxH {
			cn.syncer.ObservePeerHeight(tipOwner.p2pNode.Host().ID().String(), maxH)
		}
	}
	waitUntil(t, 10*time.Second, "all 4 validators align to identical committed height", func() bool {
		for _, cn := range nodes {
			if cn.engine.Height() < maxH {
				return false
			}
		}
		return true
	})
	minH := maxH
	refRoot := nodes[0].engine.BlockByHeight(minH - 1).Header.StateRoot
	refHash := nodes[0].engine.BlockByHeight(minH - 1).Hash
	for i, cn := range nodes {
		blk := cn.engine.BlockByHeight(minH - 1)
		if blk == nil || blk.Hash != refHash || blk.Header.StateRoot != refRoot {
			t.Fatalf("validator %d diverged at height %d", i, minH-1)
		}
	}
	if bal := nodes[0].st.GetAccount(bob.Address).Balance; bal != 50*core.OneONXC {
		t.Fatalf("expected Bob balance 50 ONXC after committed tx, got %d", bal)
	}
	if gotTx, gotH, err := nodes[0].blockStore.GetTransaction(tx0.Hash); err != nil || gotTx == nil || gotH == 0 {
		t.Fatalf("expected persisted tx0 index in LevelDB, got tx=%v h=%d err=%v", gotTx, gotH, err)
	}
	if rcpt, err := nodes[0].blockStore.GetReceipt(tx0.Hash); err != nil || rcpt == nil || !rcpt.Success {
		t.Fatalf("expected successful persisted receipt for tx0, got rcpt=%v err=%v", rcpt, err)
	}

	// ── Subtest: 5th Observer Syncs from Genesis ──────────────────────────
	obs := startClusterNode(t, t.TempDir(), obsWallet, false, genesisBlk, genesisCfg.Allocations, vs)
	defer obs.stop()
	if err := obs.p2pNode.Connect(connCtx, nodes[0].p2pNode.ListenAddrs()[0]); err != nil {
		t.Fatalf("observer connect: %v", err)
	}
	obs.syncer.ObservePeerHeight(nodes[0].p2pNode.Host().ID().String(), minH)
	waitUntil(t, 10*time.Second, "observer catches up from genesis to tip", func() bool {
		return obs.engine.Height() >= minH
	})
	if obsBlk := obs.engine.BlockByHeight(minH - 1); obsBlk == nil || obsBlk.Hash != refHash || obsBlk.Header.StateRoot != refRoot {
		t.Fatalf("observer root mismatch after sync from genesis")
	}
	if bal := obs.st.GetAccount(bob.Address).Balance; bal != 50*core.OneONXC {
		t.Fatalf("observer Bob balance mismatch: want %d got %d", 50*core.OneONXC, bal)
	}

	// ── Subtest: Reject Invalid Blocks & Invalid Transactions ─────────────
	nextH := minH
	badProposerIdx := int(nextH % 4)
	badSigner := valWallets[badProposerIdx]
	spoofSnap := nodes[badProposerIdx].st.Snapshot()
	spoofRoot := spoofSnap.PreviewRoot()
	spoofRoot[0] ^= 0xff // invalid post-state root
	badRootBlk, err := core.NewBlock(
		nextH, refHash, spoofRoot, time.Now().UnixNano(), badSigner.Address,
		nil, 0, nodes[badProposerIdx].engine.BlockByHeight(nextH-1).Header.BaseFee, 0,
	)
	if err != nil {
		t.Fatalf("build badRootBlk: %v", err)
	}
	if err := badRootBlk.SignHeader(badSigner.PrivateKey); err != nil {
		t.Fatalf("sign badRootBlk: %v", err)
	}
	if err := nodes[(badProposerIdx+1)%4].engine.ProcessProposal(badRootBlk); err == nil {
		t.Fatal("expected ProcessProposal to reject forged StateRoot block")
	}

	badSigBlk := *badRootBlk
	badSigBlk.Header.StateRoot = refRoot
	badSigBlk.Hash = badSigBlk.ComputeHash()
	badSig := make([]byte, len(badRootBlk.Signature))
	copy(badSig, badRootBlk.Signature)
	badSig[0] ^= 0xff
	badSigBlk.Signature = badSig
	if err := nodes[(badProposerIdx+1)%4].engine.ProcessProposal(&badSigBlk); err == nil {
		t.Fatal("expected ProcessProposal to reject tampered ML-DSA-65 signature block")
	}

	// Reject wrong ChainID, double-spend (> balance), and replayed nonce=0 tx.
	badChainTx := core.NewTransfer(alice.Address, bob.Address, alice.PublicKey, 1, core.OneONXC, core.InitialBaseFee)
	badChainTx.ChainID = 999999
	_ = badChainTx.Sign(alice.PrivateKey)
	if err := nodes[0].p2pNode.OnTxReceived(nodes[1].p2pNode.Host().ID(), badChainTx); err == nil {
		t.Fatal("expected wrong ChainID transaction to be rejected")
	}

	doubleSpendTx := core.NewTransfer(alice.Address, bob.Address, alice.PublicKey, 1, 100_000*core.OneONXC, core.InitialBaseFee)
	_ = doubleSpendTx.Sign(alice.PrivateKey)
	if err := nodes[0].p2pNode.OnTxReceived(nodes[1].p2pNode.Host().ID(), doubleSpendTx); err == nil {
		t.Fatal("expected overspend / double-spend transaction to be rejected")
	}

	replayTx := core.NewTransfer(alice.Address, bob.Address, alice.PublicKey, 0, core.OneONXC, core.InitialBaseFee)
	_ = replayTx.Sign(alice.PrivateKey)
	if err := nodes[0].p2pNode.OnTxReceived(nodes[1].p2pNode.Host().ID(), replayTx); err == nil {
		t.Fatal("expected replayed nonce-0 transaction to be rejected")
	}

	// ── Subtest: Partition, Round-Change Recovery, & Crash/Restart Catch-up ─
	// Bring down whichever validator would propose nextH (simulating crash + network partition).
	crashedIdx := int(nextH % 4)
	crashedDir := nodeDirs[crashedIdx]
	crashedWallet := valWallets[crashedIdx]
	nodes[crashedIdx].stop()
	nodes[crashedIdx] = nil

	var survivors []*clusterNode
	for i, cn := range nodes {
		if cn != nil {
			survivors = append(survivors, cn)
		} else {
			_ = i
		}
	}

	// Advance surviving 3/4 quorum to round 1 so an online validator proposes nextH.
	for _, s := range survivors {
		s.engine.AdvanceRound()
	}
	tx1 := core.NewTransfer(alice.Address, bob.Address, alice.PublicKey, 1, 25*core.OneONXC, core.InitialBaseFee)
	if err := tx1.Sign(alice.PrivateKey); err != nil {
		t.Fatalf("sign tx1: %v", err)
	}
	if err := survivors[0].pool.Add(tx1); err != nil {
		t.Fatalf("survivor pool.Add tx1: %v", err)
	}
	_ = survivors[0].p2pNode.BroadcastTx(connCtx, tx1)

	for _, s := range survivors {
		s.startConsensus()
	}

	targetPostPartitionH := nextH + 2
	waitUntil(t, 20*time.Second, fmt.Sprintf("3/4 quorum recovers via round-change and commits to height %d", targetPostPartitionH), func() bool {
		for _, s := range survivors {
			if s.engine.Height() < targetPostPartitionH {
				return false
			}
		}
		return true
	})

	for _, s := range survivors {
		s.stopConsensus()
	}

	// Restart crashed node from persisted LevelDB and verify sync catch-up & full agreement.
	recovered := startClusterNode(t, crashedDir, crashedWallet, true, genesisBlk, genesisCfg.Allocations, vs)
	nodes[crashedIdx] = recovered
	if recovered.engine.Height() != nextH {
		t.Fatalf("restarted validator expected persisted height %d, got %d", nextH, recovered.engine.Height())
	}

	peer0 := survivors[0]
	reconnCtx, reconnCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer reconnCancel()
	if err := recovered.p2pNode.Connect(reconnCtx, peer0.p2pNode.ListenAddrs()[0]); err != nil {
		t.Fatalf("recovered connect: %v", err)
	}
	// Ensure survivor still responds with persisted tip up to height targetPostPartitionH-1.
	survivorTip := peer0.engine.Height()
	recovered.syncer.ObservePeerHeight(peer0.p2pNode.Host().ID().String(), survivorTip)
	obs.syncer.ObservePeerHeight(peer0.p2pNode.Host().ID().String(), survivorTip)

	waitUntil(t, 15*time.Second, "crashed/restarted validator catches up to cluster tip", func() bool {
		return recovered.engine.Height() >= survivorTip
	})
	waitUntil(t, 10*time.Second, "observer catches up through partition/round-change blocks", func() bool {
		return obs.engine.Height() >= survivorTip
	})

	finalRoot := peer0.engine.BlockByHeight(survivorTip - 1).Header.StateRoot
	finalHash := peer0.engine.BlockByHeight(survivorTip - 1).Hash
	if recBlk := recovered.engine.BlockByHeight(survivorTip - 1); recBlk == nil || recBlk.Hash != finalHash || recBlk.Header.StateRoot != finalRoot {
		t.Fatalf("restarted validator state/hash diverged after catch-up sync")
	}
	if obsBlk := obs.engine.BlockByHeight(survivorTip - 1); obsBlk == nil || obsBlk.Hash != finalHash || obsBlk.Header.StateRoot != finalRoot {
		t.Fatalf("observer state/hash diverged after partition catch-up sync")
	}
	if bal := recovered.st.GetAccount(bob.Address).Balance; bal != 75*core.OneONXC {
		t.Fatalf("restarted validator expected Bob balance 75 ONXC after tx1, got %d", bal)
	}
	if bal := obs.st.GetAccount(bob.Address).Balance; bal != 75*core.OneONXC {
		t.Fatalf("observer expected Bob balance 75 ONXC after tx1, got %d", bal)
	}
}
