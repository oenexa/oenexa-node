package node

import (
	"math"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mempool"
	"github.com/oenexa/oenexa/internal/p2p"
	"github.com/oenexa/oenexa/internal/state"
	chainsync "github.com/oenexa/oenexa/internal/sync"
)

func TestPhase2_UnverifiedPeerBlocksAndVotesCannotPoisonBestHeight(t *testing.T) {
	w, _ := crypto.NewWallet()
	vs, err := consensus.NewValidatorSet([]*consensus.Validator{
		{Address: w.Address, PublicKey: w.PublicKey, VotingPower: 10},
	})
	if err != nil {
		t.Fatalf("NewValidatorSet: %v", err)
	}

	cfg := core.DefaultGenesisConfig([][crypto.AddressSize]byte{w.Address})
	genesis := cfg.Build()
	st := state.NewStateDB()
	for a, bal := range cfg.Allocations {
		st.SetAccount(a, &state.Account{Balance: bal})
	}
	_ = st.CommitRoot()

	pool := mempool.New(16)
	eng := consensus.NewEngine(w.Address, w.PublicKey, w.PrivateKey, vs, st, pool, genesis, nil, nil)
	p2pNode, err := p2p.NewNode(p2p.NewIdentity(w.PublicKey, w.PrivateKey, "127.0.0.1:0"), 0)
	if err != nil {
		t.Fatalf("NewNode: %v", err)
	}
	defer func() { _ = p2pNode.Close() }()

	syncer := chainsync.New(eng, st, nil, p2pNode, nil, w.PublicKey)
	syncer.SetValidatorSet(vs)

	n := &Node{
		engine:  eng,
		st:      st,
		pool:    pool,
		p2pNode: p2pNode,
		syncer:  syncer,
	}
	n.wireP2PCallbacks(vs)

	attacker := peer.ID("height-poisoner")

	// 1. MaxUint64 overflow height must fail cleanly with zero BestPeerHeight mutation.
	overflowBlk := &core.Block{Header: core.BlockHeader{Version: 1, Height: math.MaxUint64, Timestamp: time.Now().UnixNano()}}
	if err := n.p2pNode.OnBlockReceived(attacker, overflowBlk); err == nil {
		t.Fatal("expected error for MaxUint64 block height")
	}
	if got := syncer.BestPeerHeight(); got != 0 {
		t.Fatalf("MaxUint64 block poisoned BestPeerHeight: got %d", got)
	}

	// 2. Unverified future-height block from non-validator signature must not poison BestPeerHeight.
	fakeFuture, _ := core.NewBlock(999_999, crypto.ZeroHash, crypto.ZeroHash, time.Now().UnixNano(), w.Address, nil, 0, core.InitialBaseFee, 0)
	if err := n.p2pNode.OnBlockReceived(attacker, fakeFuture); err == nil {
		t.Fatal("expected rejection of unverified future block")
	}
	if got := syncer.BestPeerHeight(); got != 0 {
		t.Fatalf("unverified future block poisoned BestPeerHeight: got %d", got)
	}

	// 3. Forged future-height vote must not poison BestPeerHeight.
	if err := n.p2pNode.OnVoteValidated(attacker, []byte(`{"height":888888,"block_hash":"00"}`)); err == nil {
		t.Fatal("expected forged vote rejection")
	}
	if got := syncer.BestPeerHeight(); got != 0 {
		t.Fatalf("forged vote poisoned BestPeerHeight: got %d", got)
	}
}
