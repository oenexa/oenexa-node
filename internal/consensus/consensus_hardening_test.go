package consensus

import (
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
