package sync

import (
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mempool"
	"github.com/oenexa/oenexa/internal/p2p"
	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/storage"
)

func TestSyncer_MultiValidatorAndValidationRules(t *testing.T) {
	v0, _ := crypto.NewWallet()
	v1, _ := crypto.NewWallet()
	user, _ := crypto.NewWallet()

	vs, err := consensus.NewValidatorSet([]*consensus.Validator{
		{Address: v0.Address, PublicKey: v0.PublicKey, VotingPower: 10},
		{Address: v1.Address, PublicKey: v1.PublicKey, VotingPower: 10},
	})
	if err != nil {
		t.Fatalf("NewValidatorSet: %v", err)
	}

	cfg := core.DefaultGenesisConfig([][crypto.AddressSize]byte{v0.Address, v1.Address})
	genesis := cfg.Build()

	initSt := func() *state.DB {
		s := state.NewStateDB()
		for addr, bal := range cfg.Allocations {
			s.SetAccount(addr, &state.Account{Balance: bal})
		}
		_ = s.CommitRoot()
		return s
	}

	// Build two real consensus blocks signed by alternating proposers (v1 at h=1, v0 at h=2).
	stProd := initSt()
	poolProd := mempool.New(100)
	tx := core.NewTransfer(v0.Address, user.Address, v0.PublicKey, 0, 10*core.OneONXC, core.InitialBaseFee)
	_ = tx.Sign(v0.PrivateKey)
	_ = poolProd.Add(tx)

	engV1 := consensus.NewEngine(v1.Address, v1.PublicKey, v1.PrivateKey, vs, stProd, poolProd, genesis, nil, nil)
	blk1, snap1, err := engV1.BuildBlock(1)
	if err != nil {
		t.Fatalf("BuildBlock 1: %v", err)
	}
	if err := engV1.Commit(blk1, snap1); err != nil {
		t.Fatalf("Commit 1: %v", err)
	}

	// Build Block 2 signed by v0 using stProd after Block 1.
	engV0 := consensus.NewEngine(v0.Address, v0.PublicKey, v0.PrivateKey, vs, stProd, mempool.New(100), genesis, nil, nil)
	engV0.InjectBlock(blk1)
	time.Sleep(2 * time.Millisecond)
	blk2, snap2, err := engV0.BuildBlock(2)
	if err != nil {
		t.Fatalf("BuildBlock 2: %v", err)
	}
	if err := engV0.Commit(blk2, snap2); err != nil {
		t.Fatalf("Commit 2: %v", err)
	}

	// Fresh syncing follower node with persistent BlockStore + ValidatorSet.
	bdb, _ := storage.Open(t.TempDir())
	defer func() { _ = bdb.Close() }()
	bs := storage.NewBlockStore(bdb)
	_ = bs.PutBlock(genesis)
	_ = bs.UpdateTip(0, genesis.Hash)

	stFol := initSt()
	poolFol := mempool.New(100)
	_ = poolFol.Add(tx) // tx waiting in follower mempool must be purged once synced!
	engFol := consensus.NewEngine(v0.Address, v0.PublicKey, v0.PrivateKey, vs, stFol, poolFol, genesis, nil, nil)
	p2pFol, _ := p2p.NewNode(p2p.NewIdentity(v0.PublicKey, v0.PrivateKey, "127.0.0.1:0"), 0)
	defer func() { _ = p2pFol.Close() }()

	syncer := New(engFol, stFol, bs, p2pFol, nil, nil)
	syncer.SetValidatorSet(vs)
	syncer.SetMempool(poolFol)

	// 1. Forged block claiming ZeroHash StateRoot must be REJECTED (never skipped!).
	zeroStateBlk := *blk1
	zeroStateBlk.Header.StateRoot = crypto.ZeroHash
	_ = zeroStateBlk.SignHeader(v1.PrivateKey)
	syncer.ApplyBlocks([]*core.Block{&zeroStateBlk})
	if engFol.Height() != 1 {
		t.Fatal("Syncer accepted block with ZeroHash StateRoot")
	}

	// 2. Block with timestamp <= parent timestamp must be REJECTED.
	staleTsBlk := *blk1
	staleTsBlk.Header.Timestamp = genesis.Header.Timestamp
	_ = staleTsBlk.SignHeader(v1.PrivateKey)
	syncer.ApplyBlocks([]*core.Block{&staleTsBlk})
	if engFol.Height() != 1 {
		t.Fatal("Syncer accepted block with non-monotonic timestamp")
	}

	// 3. Valid multi-validator blocks (signed by v1 and v0) must sync cleanly,
	//    purge committed tx from follower mempool, and arrive at identical state root!
	syncer.ApplyBlocks([]*core.Block{blk1, blk2})
	if engFol.Height() != 3 {
		t.Fatalf("expected synced height 3 (genesis + 2 blocks), got %d", engFol.Height())
	}
	if poolFol.Size() != 0 {
		t.Fatalf("expected committed tx purged from follower mempool, got size=%d", poolFol.Size())
	}
	if stFol.PreviewRoot() != stProd.PreviewRoot() {
		t.Fatalf("synced follower state root %x != producer state root %x", stFol.PreviewRoot(), stProd.PreviewRoot())
	}
	if got := stFol.GetBalance(user.Address); got != 10*core.OneONXC {
		t.Fatalf("synced user balance: want %d, got %d", 10*core.OneONXC, got)
	}
}
