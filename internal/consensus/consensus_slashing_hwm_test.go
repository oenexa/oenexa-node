package consensus

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mempool"
	"github.com/oenexa/oenexa/internal/state"
)

func TestConsensus_DeterministicEquivocationEvidenceSlashing(t *testing.T) {
	w0, _ := crypto.NewWallet()
	w1, _ := crypto.NewWallet()
	w2, _ := crypto.NewWallet()
	w3, _ := crypto.NewWallet()

	vs0, _ := NewValidatorSet([]*Validator{
		{Address: w0.Address, PublicKey: w0.PublicKey, VotingPower: 10},
		{Address: w1.Address, PublicKey: w1.PublicKey, VotingPower: 10},
		{Address: w2.Address, PublicKey: w2.PublicKey, VotingPower: 10},
		{Address: w3.Address, PublicKey: w3.PublicKey, VotingPower: 10},
	})
	vs1, _ := NewValidatorSet([]*Validator{
		{Address: w0.Address, PublicKey: w0.PublicKey, VotingPower: 10},
		{Address: w1.Address, PublicKey: w1.PublicKey, VotingPower: 10},
		{Address: w2.Address, PublicKey: w2.PublicKey, VotingPower: 10},
		{Address: w3.Address, PublicKey: w3.PublicKey, VotingPower: 10},
	})

	cfg := core.DefaultGenesisConfig([][crypto.AddressSize]byte{w0.Address, w1.Address, w2.Address, w3.Address})
	genesis := cfg.Build()

	initState := func() *state.DB {
		s := state.NewStateDB()
		for addr, bal := range cfg.Allocations {
			s.SetAccount(addr, &state.Account{Balance: bal})
		}
		_ = s.CommitRoot()
		return s
	}

	eng0 := NewEngine(w0.Address, w0.PublicKey, w0.PrivateKey, vs0, initState(), mempool.New(100), genesis, nil, nil)
	eng1 := NewEngine(w1.Address, w1.PublicKey, w1.PrivateKey, vs1, initState(), mempool.New(100), genesis, nil, nil)

	preBal3 := eng0.state.GetAccount(w3.Address).Balance
	prePow3 := eng0.validatorSet.Get(w3.Address).VotingPower

	// w3 double-votes on both eng0 and eng1? Suppose ONLY eng1 observed the equivocation via gossip first.
	vA := &Vote{Type: VotePrevote, Height: 1, Round: 0, BlockHash: crypto.Hash256([]byte("A")), Voter: w3.Address, PublicKey: w3.PublicKey}
	vB := &Vote{Type: VotePrevote, Height: 1, Round: 0, BlockHash: crypto.Hash256([]byte("B")), Voter: w3.Address, PublicKey: w3.PublicKey}
	_ = vA.Sign(w3.PrivateKey)
	_ = vB.Sign(w3.PrivateKey)

	if err := eng1.ProcessVote(vA); err != nil {
		t.Fatalf("ProcessVote vA: %v", err)
	}
	if err := eng1.ProcessVote(vB); err == nil {
		t.Fatal("expected equivocation detection error")
	}

	// ProcessVote MUST NOT mutate eng1.state or eng1.validatorSet locally before consensus commit!
	if eng1.state.GetAccount(w3.Address).Balance != preBal3 {
		t.Fatal("ProcessVote prematurely mutated state before consensus commit (fork risk)")
	}
	if eng1.validatorSet.Get(w3.Address).VotingPower != prePow3 {
		t.Fatal("ProcessVote prematurely mutated validatorSet before consensus commit")
	}

	// eng1 proposes height 1 including verified EquivocationEvidence; eng0 validates and commits it!
	blk1, snap1, err := eng1.BuildBlock(1)
	if err != nil {
		t.Fatalf("eng1 BuildBlock: %v", err)
	}
	if len(blk1.Evidence) != 1 {
		t.Fatalf("expected 1 EquivocationEvidence in proposed block, got %d", len(blk1.Evidence))
	}
	if err := eng0.ProcessProposal(blk1); err != nil {
		t.Fatalf("eng0 ProcessProposal with EquivocationEvidence failed: %v", err)
	}
	if err := eng1.Commit(blk1, snap1); err != nil {
		t.Fatalf("eng1 Commit: %v", err)
	}
	if err := eng0.Commit(blk1, eng0.proposalState); err != nil {
		t.Fatalf("eng0 Commit: %v", err)
	}

	// Both nodes converge on exact slashed balance and voting power.
	expectedBal := preBal3 - (preBal3 / 10)
	if got := eng0.state.GetAccount(w3.Address).Balance; got != expectedBal {
		t.Fatalf("eng0 slashed balance want %d, got %d", expectedBal, got)
	}
	if got := eng1.state.GetAccount(w3.Address).Balance; got != expectedBal {
		t.Fatalf("eng1 slashed balance want %d, got %d", expectedBal, got)
	}
	if eng0.validatorSet.Get(w3.Address).VotingPower >= prePow3 || eng1.validatorSet.Get(w3.Address).VotingPower >= prePow3 {
		t.Fatal("expected deterministic voting power slash on both nodes after commit")
	}
}

func TestConsensus_PersistentLocalSignerSurvivesRestart(t *testing.T) {
	w, _ := crypto.NewWallet()
	hwmPath := filepath.Join(t.TempDir(), "validator_hwm.json")

	s1, err := OpenPersistentLocalSigner(w.Address, w.PublicKey, w.PrivateKey, hwmPath)
	if err != nil {
		t.Fatalf("OpenPersistentLocalSigner 1: %v", err)
	}
	hA := crypto.Hash256([]byte("blockA"))
	v1 := &Vote{Type: VotePrevote, Height: 5, Round: 0, BlockHash: hA, Voter: w.Address, PublicKey: w.PublicKey}
	if err := s1.SignVote(v1); err != nil {
		t.Fatalf("SignVote initial: %v", err)
	}
	b1, _ := core.NewBlock(5, crypto.ZeroHash, crypto.ZeroHash, time.Now().UnixNano(), w.Address, nil, 0, core.InitialBaseFee, 0)
	if err := s1.SignBlock(b1); err != nil {
		t.Fatalf("SignBlock initial: %v", err)
	}

	// Simulate crash and restart with fresh signer loading same HWM file.
	s2, err := OpenPersistentLocalSigner(w.Address, w.PublicKey, w.PrivateKey, hwmPath)
	if err != nil {
		t.Fatalf("OpenPersistentLocalSigner 2: %v", err)
	}
	stale := &Vote{Type: VotePrevote, Height: 4, Round: 0, BlockHash: hA, Voter: w.Address, PublicKey: w.PublicKey}
	if err := s2.SignVote(stale); err == nil {
		t.Fatal("restarted signer allowed stale vote height")
	}
	equivVote := &Vote{Type: VotePrevote, Height: 5, Round: 0, BlockHash: crypto.Hash256([]byte("blockB")), Voter: w.Address, PublicKey: w.PublicKey}
	if err := s2.SignVote(equivVote); err == nil {
		t.Fatal("restarted signer allowed conflicting vote at same height/round")
	}
	bConflict, _ := core.NewBlock(5, crypto.Hash256([]byte("fork")), crypto.ZeroHash, time.Now().UnixNano()+1, w.Address, nil, 0, core.InitialBaseFee, 0)
	if err := s2.SignBlock(bConflict); err == nil {
		t.Fatal("restarted signer allowed conflicting block proposal at same height")
	}
	// Height 6 must succeed.
	nextVote := &Vote{Type: VotePrevote, Height: 6, Round: 0, BlockHash: hA, Voter: w.Address, PublicKey: w.PublicKey}
	if err := s2.SignVote(nextVote); err != nil {
		t.Fatalf("restarted signer rejected valid next height 6: %v", err)
	}
}

func TestConsensus_WrongRoundProposerAndChainIDValidation(t *testing.T) {
	w0, _ := crypto.NewWallet()
	w1, _ := crypto.NewWallet()
	outsider, _ := crypto.NewWallet()
	vs, _ := NewValidatorSet([]*Validator{
		{Address: w0.Address, PublicKey: w0.PublicKey, VotingPower: 10},
		{Address: w1.Address, PublicKey: w1.PublicKey, VotingPower: 10},
	})
	genesis := core.DefaultGenesisConfig([][crypto.AddressSize]byte{w0.Address, w1.Address}).Build()

	eng0 := NewEngine(w0.Address, w0.PublicKey, w0.PrivateKey, vs, state.NewStateDB(), mempool.New(100), genesis, nil, nil)
	eng1 := NewEngine(w1.Address, w1.PublicKey, w1.PrivateKey, vs, state.NewStateDB(), mempool.New(100), genesis, nil, nil)

	// At height 1, round 0 proposer is w1; w0 proposing at round 0 yields ErrWrongRoundProposer.
	blkFromW0, _, err := eng0.buildBlock(1)
	if err != nil {
		t.Fatalf("buildBlock w0: %v", err)
	}
	if err := eng1.ProcessProposal(blkFromW0); !errors.Is(err, ErrWrongRoundProposer) {
		t.Fatalf("expected ErrWrongRoundProposer for valid validator wrong round, got: %v", err)
	}

	// Non-validator or forged signature must NOT classify as ErrWrongRoundProposer.
	blkOutsider, _ := core.NewBlock(1, genesis.Hash, genesis.Header.StateRoot, time.Now().UnixNano(), outsider.Address, nil, 0, core.InitialBaseFee, 0)
	_ = blkOutsider.SignHeader(outsider.PrivateKey)
	if err := eng1.ProcessProposal(blkOutsider); err == nil || errors.Is(err, ErrWrongRoundProposer) {
		t.Fatalf("outsider block must fail hard (not ErrWrongRoundProposer), got: %v", err)
	}

	// Cross-chain replay tx (ChainID != configured engine ChainID) inside a block must fail ProcessProposal.
	badChainTx := core.NewTransfer(w0.Address, w1.Address, w0.PublicKey, 0, core.OneONXC, core.InitialBaseFee)
	badChainTx.ChainID = 99
	_ = badChainTx.Sign(w0.PrivateKey)
	blkBadTx, _ := core.NewBlock(1, genesis.Hash, genesis.Header.StateRoot, time.Now().UnixNano(), w1.Address, []*core.Transaction{badChainTx}, badChainTx.GasLimit, core.InitialBaseFee, 0)
	_ = blkBadTx.SignHeader(w1.PrivateKey)
	if err := eng0.ProcessProposal(blkBadTx); err == nil {
		t.Fatal("expected ProcessProposal to reject block with wrong-ChainID transaction")
	}
}
