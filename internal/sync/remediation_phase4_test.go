package sync

import (
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mempool"
	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/storage"
)

func TestPhase4_SyncerUpdatesDelegationSlashAndPersistsSnapshot(t *testing.T) {
	v0, _ := crypto.NewWallet()
	v1, _ := crypto.NewWallet()
	staker, _ := crypto.NewWallet()

	makeVS := func() *consensus.ValidatorSet {
		vs, err := consensus.NewValidatorSet([]*consensus.Validator{
			{Address: v0.Address, PublicKey: v0.PublicKey, VotingPower: 5},
			{Address: v1.Address, PublicKey: v1.PublicKey, VotingPower: 2},
		})
		if err != nil {
			t.Fatalf("NewValidatorSet: %v", err)
		}
		return vs
	}

	cfg := core.DefaultGenesisConfig([][crypto.AddressSize]byte{v0.Address, v1.Address})
	cfg.Allocations[staker.Address] = 5_000 * core.OneONXC
	genesis := cfg.Build()

	initState := func() *state.DB {
		s := state.NewStateDB()
		for a, bal := range cfg.Allocations {
			s.SetAccount(a, &state.Account{Balance: bal})
		}
		_ = s.CommitRoot()
		return s
	}

	// Producer builds a block with a TxStake + equivocation evidence against v1.
	vsProd := makeVS()
	stProd := initState()
	poolProd := mempool.New(16)
	stakeTx := &core.Transaction{
		Version:   1,
		ChainID:   core.ChainID,
		Type:      core.TxStake,
		From:      staker.Address,
		To:        v0.Address,
		Amount:    2_000 * core.OneONXC,
		GasLimit:  core.GasStake,
		GasPrice:  core.InitialBaseFee * 2,
		Timestamp: time.Now().UnixNano(),
		PublicKey: staker.PublicKey,
	}
	if err := stakeTx.Sign(staker.PrivateKey); err != nil {
		t.Fatal(err)
	}
	if err := poolProd.Add(stakeTx); err != nil {
		t.Fatal(err)
	}
	engProd := consensus.NewEngine(v0.Address, v0.PublicKey, v0.PrivateKey, vsProd, stProd, poolProd, genesis, nil, nil)
	vA := &consensus.Vote{Type: consensus.VotePrevote, Height: 1, Round: 0, BlockHash: crypto.Hash256([]byte("A")), Voter: v1.Address, PublicKey: v1.PublicKey}
	vB := &consensus.Vote{Type: consensus.VotePrevote, Height: 1, Round: 0, BlockHash: crypto.Hash256([]byte("B")), Voter: v1.Address, PublicKey: v1.PublicKey}
	_ = vA.Sign(v1.PrivateKey)
	_ = vB.Sign(v1.PrivateKey)
	_ = engProd.AcceptVote(vA)
	_ = engProd.AcceptVote(vB) // queues equivocation evidence deterministically

	time.Sleep(2 * time.Millisecond)
	blk1, _, err := engProd.BuildBlock(1)
	if err != nil {
		t.Fatalf("BuildBlock: %v", err)
	}

	// Follower syncs blk1 through Syncer with DelegationManager and StateStore attached.
	bdb, _ := storage.Open(t.TempDir())
	sdb, _ := storage.Open(t.TempDir())
	defer func() { _ = bdb.Close(); _ = sdb.Close() }()
	bs := storage.NewBlockStore(bdb)
	ss := storage.NewStateStore(sdb)
	_ = bs.PutBlock(genesis)
	_ = bs.UpdateTip(0, genesis.Hash)

	vsFol := makeVS()
	dmFol := consensus.NewDelegationManager(vsFol, 50)
	stFol := initState()
	engFol := consensus.NewEngine(v0.Address, v0.PublicKey, v0.PrivateKey, vsFol, stFol, mempool.New(16), genesis, nil, nil)

	syncer := New(engFol, stFol, bs, nil, nil, nil)
	syncer.SetValidatorSet(vsFol)
	syncer.SetDelegationManager(dmFol)
	syncer.SetStateStore(ss)

	syncer.ApplyBlocks([]*core.Block{blk1})

	if got := dmFol.TotalDelegatedStake(); got != 2_000*core.OneONXC {
		t.Fatalf("synced delegation total: want %d, got %d", 2_000*core.OneONXC, got)
	}
	// InjectBlock + ApplyBlocks must slash v1 exact-once (5 -> untouched for v0, 2 -> 1 for v1).
	if got := vsFol.Get(v1.Address).VotingPower; got != 1 {
		t.Fatalf("v1 power after exact-once sync slash: want 1, got %d", got)
	}
	rawSnap, err := ss.LoadConsensusSnapshot()
	if err != nil || len(rawSnap) == 0 {
		t.Fatalf("expected persisted consensus snapshot, err=%v len=%d", err, len(rawSnap))
	}
}
