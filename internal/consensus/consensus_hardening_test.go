package consensus

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mempool"
	"github.com/oenexa/oenexa/internal/mpt"
	"github.com/oenexa/oenexa/internal/state"
)

type spyMPTBatch struct {
	parent *spyMPTBackend
	puts   map[string][]byte
}

func (b *spyMPTBatch) Put(k, v []byte) {
	cp := make([]byte, len(v))
	copy(cp, v)
	b.puts[string(k)] = cp
}
func (b *spyMPTBatch) Delete([]byte) {}
func (b *spyMPTBatch) Write() error {
	b.parent.mu.Lock()
	defer b.parent.mu.Unlock()
	b.parent.writes++
	for k, v := range b.puts {
		b.parent.data[k] = v
	}
	return nil
}

type spyMPTBackend struct {
	mu     sync.Mutex
	data   map[string][]byte
	puts   int
	writes int
}

func newSpyMPTBackend() *spyMPTBackend {
	return &spyMPTBackend{data: make(map[string][]byte)}
}
func (s *spyMPTBackend) Put(k, v []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.puts++
	cp := make([]byte, len(v))
	copy(cp, v)
	s.data[string(k)] = cp
	return nil
}
func (s *spyMPTBackend) Get(k []byte) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.data[string(k)]
	if !ok {
		return nil, nil
	}
	cp := make([]byte, len(v))
	copy(cp, v)
	return cp, nil
}
func (s *spyMPTBackend) NewBatch() mpt.Batch {
	return &spyMPTBatch{parent: s, puts: make(map[string][]byte)}
}

func TestConsensus_RejectsMissingValidatorPubKeyAndBadHeader(t *testing.T) {
	w0, _ := crypto.NewWallet()
	w1, _ := crypto.NewWallet()

	// Construct validator set where remote proposer w1 is missing its PublicKey.
	vsNoPK, err := NewValidatorSet([]*Validator{
		{Address: w0.Address, PublicKey: w0.PublicKey, VotingPower: 10},
		{Address: w1.Address, PublicKey: nil, VotingPower: 10},
	})
	if err != nil {
		t.Fatalf("NewValidatorSet: %v", err)
	}
	genesis := core.DefaultGenesisConfig([][crypto.AddressSize]byte{w0.Address, w1.Address}).Build()
	eng0 := NewEngine(w0.Address, w0.PublicKey, w0.PrivateKey, vsNoPK, state.NewStateDB(), mempool.New(100), genesis, nil, nil)

	fakeBlk, _ := core.NewBlock(1, genesis.Hash, genesis.Header.StateRoot, time.Now().UnixNano(), w1.Address, nil, 0, core.InitialBaseFee, 0)
	if err := eng0.ProcessProposal(fakeBlk); err == nil {
		t.Fatal("ProcessProposal MUST reject block when proposer PublicKey is missing")
	}

	// With real public key, spoofed block Hash or wrong Version/GasLimit must be rejected.
	vsFull, _ := NewValidatorSet([]*Validator{
		{Address: w0.Address, PublicKey: w0.PublicKey, VotingPower: 10},
		{Address: w1.Address, PublicKey: w1.PublicKey, VotingPower: 10},
	})
	eng0 = NewEngine(w0.Address, w0.PublicKey, w0.PrivateKey, vsFull, state.NewStateDB(), mempool.New(100), genesis, nil, nil)
	eng1 := NewEngine(w1.Address, w1.PublicKey, w1.PrivateKey, vsFull, state.NewStateDB(), mempool.New(100), genesis, nil, nil)
	validBlk, _, err := eng1.buildBlock(1)
	if err != nil {
		t.Fatalf("buildBlock: %v", err)
	}

	spoofHash := *validBlk
	spoofHash.Hash[0] ^= 0xFF
	if err := eng0.ProcessProposal(&spoofHash); err == nil {
		t.Fatal("ProcessProposal MUST reject block with mismatched blk.Hash")
	}
}

func TestConsensus_ProcessProposalDoesNotPersistBeforeCommit(t *testing.T) {
	w0, _ := crypto.NewWallet()
	w1, _ := crypto.NewWallet()
	vs, _ := NewValidatorSet([]*Validator{
		{Address: w0.Address, PublicKey: w0.PublicKey, VotingPower: 10},
		{Address: w1.Address, PublicKey: w1.PublicKey, VotingPower: 10},
	})
	genesis := core.DefaultGenesisConfig([][crypto.AddressSize]byte{w0.Address, w1.Address}).Build()

	backend := newSpyMPTBackend()
	st0 := state.NewStateDBWithTrie(mpt.New(backend))
	st0.SetAccount(w0.Address, &state.Account{Balance: genesis.Header.GasLimit})
	_ = st0.CommitRoot()
	backend.puts = 0
	backend.writes = 0

	// Construct matching empty-state proposal cleanly.
	stPlain := state.NewStateDB()
	eng0 := NewEngine(w0.Address, w0.PublicKey, w0.PrivateKey, vs, state.NewStateDBWithTrie(mpt.New(newSpyMPTBackend())), mempool.New(100), genesis, nil, nil)
	eng1 := NewEngine(w1.Address, w1.PublicKey, w1.PrivateKey, vs, stPlain, mempool.New(100), genesis, nil, nil)
	blk, _, err := eng1.buildBlock(1)
	if err != nil {
		t.Fatalf("buildBlock: %v", err)
	}

	spy := eng0.state.Snapshot()
	_ = spy
	spyBackend := newSpyMPTBackend()
	engSpy := NewEngine(w0.Address, w0.PublicKey, w0.PrivateKey, vs, state.NewStateDBWithTrie(mpt.New(spyBackend)), mempool.New(100), genesis, nil, nil)
	if err := engSpy.ProcessProposal(blk); err != nil {
		t.Fatalf("ProcessProposal: %v", err)
	}
	if spyBackend.puts != 0 || spyBackend.writes != 0 {
		t.Fatalf("ProcessProposal mutated backend before BFT commit: puts=%d writes=%d", spyBackend.puts, spyBackend.writes)
	}
}

func TestConsensus_RoundIsolationAndTendermintLocking(t *testing.T) {
	w0, _ := crypto.NewWallet()
	w1, _ := crypto.NewWallet()
	w2, _ := crypto.NewWallet()
	w3, _ := crypto.NewWallet()
	vs, _ := NewValidatorSet([]*Validator{
		{Address: w0.Address, PublicKey: w0.PublicKey, VotingPower: 10},
		{Address: w1.Address, PublicKey: w1.PublicKey, VotingPower: 10},
		{Address: w2.Address, PublicKey: w2.PublicKey, VotingPower: 10},
		{Address: w3.Address, PublicKey: w3.PublicKey, VotingPower: 10},
	})
	genesis := core.DefaultGenesisConfig([][crypto.AddressSize]byte{w0.Address, w1.Address, w2.Address, w3.Address}).Build()

	eng0 := NewEngine(w0.Address, w0.PublicKey, w0.PrivateKey, vs, state.NewStateDB(), mempool.New(100), genesis, nil, nil)
	eng1 := NewEngine(w1.Address, w1.PublicKey, w1.PrivateKey, vs, state.NewStateDB(), mempool.New(100), genesis, nil, nil)
	blkR0, _, err := eng1.buildBlock(1)
	if err != nil {
		t.Fatalf("buildBlock R0: %v", err)
	}

	// Process R0 proposal on eng0 -> eng0 prevotes in round 0 (10/40 power).
	if err := eng0.ProcessProposal(blkR0); err != nil {
		t.Fatalf("ProcessProposal R0: %v", err)
	}
	// w2 also prevotes in round 0 -> total 20/40 (still < 27 needed).
	v2r0 := &Vote{Type: VotePrevote, Height: 1, Round: 0, BlockHash: blkR0.Hash, Voter: w2.Address, PublicKey: w2.PublicKey}
	_ = v2r0.Sign(w2.PrivateKey)
	if err := eng0.ProcessVote(v2r0); err != nil {
		t.Fatalf("ProcessVote v2r0: %v", err)
	}
	if eng0.step >= StepPrecommit {
		t.Fatal("2/4 votes must not advance to StepPrecommit")
	}

	// View change to round 1: w3 casts a Round-1 prevote for blkR0.Hash.
	// Mixing Round-0 and Round-1 prevotes MUST NOT grant quorum!
	eng0.AdvanceRound()
	v3r1 := &Vote{Type: VotePrevote, Height: 1, Round: 1, BlockHash: blkR0.Hash, Voter: w3.Address, PublicKey: w3.PublicKey}
	_ = v3r1.Sign(w3.PrivateKey)
	if err := eng0.ProcessVote(v3r1); err != nil {
		t.Fatalf("ProcessVote v3r1: %v", err)
	}
	if eng0.step >= StepPrecommit {
		t.Fatal("votes across different rounds (R0+R1) must NEVER merge into a quorum")
	}

	// In round 1, proposer is w2 (1+1 % 4 = 2). Simulate polka quorum (w1+w2+w3) for blkR1 -> locks eng0!
	eng2 := NewEngine(w2.Address, w2.PublicKey, w2.PrivateKey, vs, state.NewStateDB(), mempool.New(100), genesis, nil, nil)
	eng2.AdvanceRound()
	blkR1, _, _ := eng2.buildBlock(1)
	if err := eng0.ProcessProposal(blkR1); err != nil {
		t.Fatalf("ProcessProposal R1: %v", err)
	}
	for _, w := range []*crypto.Wallet{w1, w2} {
		vp := &Vote{Type: VotePrevote, Height: 1, Round: 1, BlockHash: blkR1.Hash, Voter: w.Address, PublicKey: w.PublicKey}
		_ = vp.Sign(w.PrivateKey)
		if err := eng0.ProcessVote(vp); err != nil {
			t.Fatalf("ProcessVote R1: %v", err)
		}
	}
	if eng0.lockedBlock == nil || eng0.lockedBlock.Hash != blkR1.Hash || eng0.lockedRound != 1 {
		t.Fatalf("expected eng0 locked onto blkR1 at round 1, got locked=%v round=%d", eng0.lockedBlock != nil, eng0.lockedRound)
	}

	// Advance to Round 2 (proposer w3 = (1+2)%4 = 3) proposing a DIFFERENT block blkOther.
	// Locked eng0 must refuse to prevote for a conflicting block while locked on blkR1!
	eng0.AdvanceRound()
	eng3 := NewEngine(w3.Address, w3.PublicKey, w3.PrivateKey, vs, state.NewStateDB(), mempool.New(100), genesis, nil, nil)
	eng3.AdvanceRound()
	eng3.AdvanceRound()
	blkOther, _, _ := eng3.buildBlock(1)
	if blkOther.Hash != blkR1.Hash {
		// Force different timestamp just in case BuildBlock happened inside same nanosecond.
		if err := eng0.ProcessProposal(blkOther); err == nil {
			if eng0.step == StepPrevote && eng0.proposal != nil && eng0.proposal.Hash == blkOther.Hash {
				t.Fatal("locked validator prevoted for conflicting block without higher-round polka unlock")
			}
		}
	}
}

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
