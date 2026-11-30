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

func TestNewSyncer(t *testing.T) {
	s := New(nil, nil, nil, nil, nil, nil)
	if s == nil {
		t.Errorf("New() returned nil")
	}
}

func TestObservePeerHeight(t *testing.T) {
	s := New(nil, nil, nil, nil, nil, nil)

	// Returns 0 initially
	if h := s.BestPeerHeight(); h != 0 {
		t.Errorf("Expected BestPeerHeight to be 0, got %d", h)
	}

	// Update to 10
	s.ObservePeerHeight("peer1", 10)
	if h := s.BestPeerHeight(); h != 10 {
		t.Errorf("Expected BestPeerHeight to be 10, got %d", h)
	}

	// Doesn't decrease
	s.ObservePeerHeight("peer1", 5)
	if h := s.BestPeerHeight(); h != 10 {
		t.Errorf("Expected BestPeerHeight to be 10, got %d", h)
	}

	// Update to 15
	s.ObservePeerHeight("peer2", 15)
	if h := s.BestPeerHeight(); h != 15 {
		t.Errorf("Expected BestPeerHeight to be 15, got %d", h)
	}
}

func TestApplyBlocks_Empty(t *testing.T) {
	s := New(nil, nil, nil, nil, nil, nil)
	s.ApplyBlocks([]*core.Block{})
}

func TestApplyBlocks_WrongHeight(t *testing.T) {
	eng := consensus.NewEngine([crypto.AddressSize]byte{}, nil, nil, nil, nil, nil, nil, nil, nil)
	s := New(eng, nil, nil, nil, nil, nil)

	blk := &core.Block{
		Header: core.BlockHeader{
			Height: 999,
		},
	}
	s.ApplyBlocks([]*core.Block{blk})
}

func TestApplyBlocks_BadSignature(t *testing.T) {
	eng := consensus.NewEngine([crypto.AddressSize]byte{}, nil, nil, nil, nil, nil, nil, nil, nil)
	w, _ := crypto.NewWallet()
	s := New(eng, nil, nil, nil, nil, w.PublicKey)

	blk := &core.Block{
		Header: core.BlockHeader{
			Height: eng.Height(),
		},
	}
	s.ApplyBlocks([]*core.Block{blk})
}

func TestRun_Cancel(t *testing.T) {
	s := New(nil, nil, nil, nil, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel immediately
	s.Run(ctx)
}

func TestTrySync_UpToDate(t *testing.T) {
	eng := consensus.NewEngine([crypto.AddressSize]byte{}, nil, nil, nil, nil, nil, nil, nil, nil)
	s := New(eng, nil, nil, nil, nil, nil)
	// Local height is 1, best peer is 0 -> up to date
	s.trySync()
}

func TestTrySync_Behind(t *testing.T) {
	eng := consensus.NewEngine([crypto.AddressSize]byte{}, nil, nil, nil, nil, nil, nil, nil, nil)
	s := New(eng, nil, nil, &p2p.Node{}, nil, nil)
	s.ObservePeerHeight("peer1", 70) // Needs two batches (batch size 64)

	// Because node is &p2p.Node{}, BroadcastRaw won't panic and does nothing.
	s.trySync()
}

func TestApplyBlocks_ValidAndError(t *testing.T) {
	w, _ := crypto.NewWallet()
	genesis := core.DefaultGenesisConfig([][crypto.AddressSize]byte{w.Address}).Build()

	st := state.NewStateDB()
	_ = st.CommitRoot()
	eng := consensus.NewEngine(w.Address, w.PublicKey, w.PrivateKey, nil, st, nil, genesis, nil, nil)
	engProd := consensus.NewEngine(w.Address, w.PublicKey, w.PrivateKey, nil, st.Snapshot(), mempool.New(10), genesis, nil, nil)

	db, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatalf("failed to open storage: %v", err)
	}
	defer db.Close()
	store := storage.NewBlockStore(db)
	_ = store.PutBlock(genesis)
	_ = store.UpdateTip(0, genesis.Hash)

	s := New(eng, st, store, nil, nil, w.PublicKey)

	// Block with prevHash mismatch
	blkMismatch, err := core.NewBlock(1, [crypto.HashSize]byte{1, 2, 3}, st.PreviewRoot(), genesis.Header.Timestamp+1, w.Address, nil, 0, core.NextBaseFee(genesis.Header.BaseFee, 0), 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := blkMismatch.SignHeader(w.PrivateKey); err != nil {
		t.Fatal(err)
	}
	s.ApplyBlocks([]*core.Block{blkMismatch})
	if eng.Height() != 1 {
		t.Fatalf("expected height 1 after prevHash mismatch, got %d", eng.Height())
	}

	// Block that fails validation (invalid tx)
	blkErr := &core.Block{
		Header: core.BlockHeader{
			Version:       core.ProtocolVersion,
			Height:        1,
			PrevHash:      genesis.Hash,
			StateRoot:     st.PreviewRoot(),
			Timestamp:     genesis.Header.Timestamp + 1,
			ValidatorAddr: w.Address,
			GasLimit:      core.BlockGasLimit,
			BaseFee:       core.NextBaseFee(genesis.Header.BaseFee, 0),
		},
		Txs: []*core.Transaction{
			{GasLimit: 0}, // Invalid tx will fail
		},
	}
	if err := blkErr.SignHeader(w.PrivateKey); err != nil {
		t.Fatal(err)
	}
	s.ApplyBlocks([]*core.Block{blkErr})
	if eng.Height() != 1 {
		t.Fatalf("expected height 1 after invalid tx block, got %d", eng.Height())
	}

	// Valid block, empty txs
	time.Sleep(2 * time.Millisecond)
	blkValid, snap1, err := engProd.BuildBlock(1)
	if err != nil {
		t.Fatal(err)
	}
	if err := engProd.Commit(blkValid, snap1); err != nil {
		t.Fatal(err)
	}
	s.ApplyBlocks([]*core.Block{blkValid})
	if eng.Height() != 2 {
		t.Fatalf("expected height 2 after valid block, got %d", eng.Height())
	}

	// Close DB so next PutBlock fails on height 2
	_ = db.Close()
	time.Sleep(2 * time.Millisecond)
	blkStoreErr, _, err := engProd.BuildBlock(2)
	if err != nil {
		t.Fatal(err)
	}
	s.ApplyBlocks([]*core.Block{blkStoreErr})
	if eng.Height() != 2 {
		t.Fatalf("expected height to remain 2 after DB failure, got %d", eng.Height())
	}
}
