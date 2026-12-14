package sync

import (
	"context"
	"encoding/json"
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

func TestPhase6_FastSnapshotCatchupAndTamperRejection(t *testing.T) {
	v0, _ := crypto.NewWallet()
	v1, _ := crypto.NewWallet()
	staker, _ := crypto.NewWallet()

	cfg := core.DefaultGenesisConfig([][crypto.AddressSize]byte{v0.Address})
	cfg.Allocations[staker.Address] = 5_000 * core.OneONXC
	genesis := cfg.Build()

	makeVS := func() *consensus.ValidatorSet {
		vs, _ := consensus.NewValidatorSet([]*consensus.Validator{
			{Address: v0.Address, PublicKey: v0.PublicKey, VotingPower: 10},
		})
		return vs
	}

	// Build producer DB with committed block 1..4 including a TxStake.
	bdbProd, _ := storage.Open(t.TempDir())
	sdbProd, _ := storage.Open(t.TempDir())
	defer func() { _ = bdbProd.Close(); _ = sdbProd.Close() }()
	bsProd := storage.NewBlockStore(bdbProd)
	ssProd := storage.NewStateStore(sdbProd)
	_ = bsProd.PutBlock(genesis)
	_ = bsProd.UpdateTip(0, genesis.Hash)

	vsProd := makeVS()
	dmProd := consensus.NewDelegationManager(vsProd, 50)
	stProd := state.NewStateDB()
	for a, bal := range cfg.Allocations {
		stProd.SetAccount(a, &state.Account{Balance: bal})
	}
	_ = ssProd.SaveState(stProd)
	poolProd := mempool.New(16)
	engProd := consensus.NewEngine(v0.Address, v0.PublicKey, v0.PrivateKey, vsProd, stProd, poolProd, genesis, nil, nil)

	stakeTx := &core.Transaction{
		Version:   1,
		ChainID:   core.ChainID,
		Type:      core.TxStake,
		Nonce:     0,
		From:      staker.Address,
		To:        v0.Address,
		Amount:    2_000 * core.OneONXC,
		GasLimit:  core.GasStake,
		GasPrice:  core.InitialBaseFee * 2,
		Timestamp: time.Now().UnixNano(),
		PublicKey: staker.PublicKey,
	}
	_ = stakeTx.Sign(staker.PrivateKey)
	_ = poolProd.Add(stakeTx)

	for h := uint64(1); h <= 4; h++ {
		time.Sleep(2 * time.Millisecond)
		blk, snap, res, err := engProd.BuildBlockWithResults(h)
		if err != nil {
			t.Fatalf("BuildBlock h=%d: %v", h, err)
		}
		if err := engProd.CommitWithResults(blk, snap, res); err != nil {
			t.Fatalf("Commit h=%d: %v", h, err)
		}
		_ = bsProd.PutBlock(blk)
		_ = bsProd.UpdateTip(h, blk.Hash)
		dmProd.ApplyCommittedBlock(blk, res, 4)
	}
	_ = ssProd.SaveState(stProd)
	rawCons, _ := consensus.MarshalConsensusSnapshot(vsProd, dmProd)
	_ = ssProd.SaveConsensusSnapshot(rawCons)

	// Expose producer snapshot over real P2P stream.
	nProd, _ := p2p.NewNode(p2p.NewIdentity(v0.PublicKey, v0.PrivateKey, "127.0.0.1:0"), 0)
	nFol, _ := p2p.NewNode(p2p.NewIdentity(v1.PublicKey, v1.PrivateKey, "127.0.0.1:0"), 0)
	nProd.SetMDNSDisabled(true)
	nFol.SetMDNSDisabled(true)
	defer func() { _ = nProd.Close(); _ = nFol.Close() }()

	nProd.SetSnapshotResponder(func() ([]byte, error) {
		b, err := storage.ExportStateSnapshot(bsProd, ssProd)
		if err != nil {
			return nil, err
		}
		return json.Marshal(b)
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = nProd.Start(ctx)
	_ = nFol.Start(ctx)
	if err := nFol.Connect(ctx, nProd.ListenAddrs()[0]); err != nil {
		t.Fatalf("Connect: %v", err)
	}

	// Setup follower at genesis (height 1) with FastSyncMinGap=3.
	bdbFol, _ := storage.Open(t.TempDir())
	sdbFol, _ := storage.Open(t.TempDir())
	defer func() { _ = bdbFol.Close(); _ = sdbFol.Close() }()
	bsFol := storage.NewBlockStore(bdbFol)
	ssFol := storage.NewStateStore(sdbFol)
	_ = bsFol.PutBlock(genesis)
	_ = bsFol.UpdateTip(0, genesis.Hash)

	vsFol := makeVS()
	dmFol := consensus.NewDelegationManager(vsFol, 50)
	stFol := state.NewStateDB()
	for a, bal := range cfg.Allocations {
		stFol.SetAccount(a, &state.Account{Balance: bal})
	}
	_ = ssFol.SaveState(stFol)

	engFol := consensus.NewEngine(v0.Address, v0.PublicKey, v0.PrivateKey, vsFol, stFol, mempool.New(16), genesis, nil, nil)
	syncer := New(engFol, stFol, bsFol, nFol, nil, v0.PublicKey)
	syncer.SetValidatorSet(vsFol)
	syncer.SetDelegationManager(dmFol)
	syncer.SetStateStore(ssFol)
	syncer.SetFastSyncMinGap(3)

	// Reject snapshot forged by non-validator v1.
	forgedBundle, _ := storage.ExportStateSnapshot(bsProd, ssProd)
	forgedBlk := *forgedBundle.Block
	forgedBlk.Header.ValidatorAddr = v1.Address
	_ = forgedBlk.SignHeader(v1.PrivateKey)
	forgedBundle.Block = &forgedBlk
	if err := syncer.ApplySnapshotBundle(forgedBundle, engFol.Height()); err == nil {
		t.Fatal("expected forged validator snapshot to be rejected")
	}

	// Trigger trySync directly via Observed peer height=5 -> catches up via verified snapshot cleanly.
	syncer.ObservePeerHeight(nProd.Host().ID().String(), 5)
	syncer.trySync()

	if engFol.Height() != 5 {
		t.Fatalf("follower height after snapshot fast sync: want 5, got %d", engFol.Height())
	}
	if got := dmFol.TotalDelegatedStake(); got != 2_000*core.OneONXC {
		t.Fatalf("follower delegation total after snapshot sync: want %d, got %d", 2_000*core.OneONXC, got)
	}
	if vsFol.Get(v0.Address).VotingPower != 12 {
		t.Fatalf("follower epoch voting power after snapshot sync: want 12 (10+2), got %d", vsFol.Get(v0.Address).VotingPower)
	}
}
