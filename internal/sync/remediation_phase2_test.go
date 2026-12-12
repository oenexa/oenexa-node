package sync

import (
	"context"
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

func TestPhase2_TrySyncRotatesPeersAndDoesNotSkipOnEmpty(t *testing.T) {
	v0, _ := crypto.NewWallet()
	v1, _ := crypto.NewWallet()
	vs, err := consensus.NewValidatorSet([]*consensus.Validator{
		{Address: v0.Address, PublicKey: v0.PublicKey, VotingPower: 10},
	})
	if err != nil {
		t.Fatalf("NewValidatorSet: %v", err)
	}

	cfg := core.DefaultGenesisConfig([][crypto.AddressSize]byte{v0.Address})
	genesis := cfg.Build()
	initSt := func() *state.DB {
		s := state.NewStateDB()
		for a, bal := range cfg.Allocations {
			s.SetAccount(a, &state.Account{Balance: bal})
		}
		_ = s.CommitRoot()
		return s
	}

	stProd := initSt()
	engProd := consensus.NewEngine(v0.Address, v0.PublicKey, v0.PrivateKey, vs, stProd, mempool.New(10), genesis, nil, nil)
	time.Sleep(2 * time.Millisecond)
	blk1, snap1, err := engProd.BuildBlock(1)
	if err != nil || engProd.Commit(blk1, snap1) != nil {
		t.Fatalf("produce blk1: %v", err)
	}

	nFol, _ := p2p.NewNode(p2p.NewIdentity(v0.PublicKey, v0.PrivateKey, "127.0.0.1:0"), 0)
	nBad, _ := p2p.NewNode(p2p.NewIdentity(v1.PublicKey, v1.PrivateKey, "127.0.0.1:0"), 0)
	v2, _ := crypto.NewWallet()
	nGood, _ := p2p.NewNode(p2p.NewIdentity(v2.PublicKey, v2.PrivateKey, "127.0.0.1:0"), 0)
	defer func() { _ = nFol.Close(); _ = nBad.Close(); _ = nGood.Close() }()

	nBad.SetSyncResponder(func(_ p2p.SyncReq) p2p.SyncRes { return p2p.SyncRes{} })
	nGood.SetSyncResponder(func(req p2p.SyncReq) p2p.SyncRes {
		if req.FromHeight <= 1 {
			return p2p.SyncRes{Blocks: []*core.Block{blk1}}
		}
		return p2p.SyncRes{}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = nFol.Start(ctx)
	_ = nBad.Start(ctx)
	_ = nGood.Start(ctx)
	_ = nFol.Connect(ctx, nBad.ListenAddrs()[0])
	_ = nFol.Connect(ctx, nGood.ListenAddrs()[0])

	bdb, _ := storage.Open(t.TempDir())
	defer func() { _ = bdb.Close() }()
	bs := storage.NewBlockStore(bdb)
	_ = bs.PutBlock(genesis)
	_ = bs.UpdateTip(0, genesis.Hash)

	stFol := initSt()
	engFol := consensus.NewEngine(v0.Address, v0.PublicKey, v0.PrivateKey, vs, stFol, mempool.New(10), genesis, nil, nil)
	syncer := New(engFol, stFol, bs, nFol, nil, v0.PublicKey)
	syncer.SetValidatorSet(vs)

	// Advertise peer height 2 and trigger trySync: even if nBad is queried first,
	// follower must try nGood cleanly and catch up to height 2.
	syncer.ObservePeerHeight("peer-height-2", 2)
	syncer.trySync()
	if engFol.Height() != 2 {
		t.Fatalf("expected follower height 2 after peer failover retry, got %d", engFol.Height())
	}
}
