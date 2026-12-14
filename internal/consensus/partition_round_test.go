package consensus

import (
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mempool"
	"github.com/oenexa/oenexa/internal/state"
)

func TestValidatorSet_HasOneThirdPlusPower(t *testing.T) {
	wallets := make([]*crypto.Wallet, 4)
	vals := make([]*Validator, 4)
	for i := 0; i < 4; i++ {
		w, err := crypto.NewWallet()
		if err != nil {
			t.Fatal(err)
		}
		wallets[i] = w
		vals[i] = &Validator{Address: w.Address, PublicKey: w.PublicKey, VotingPower: 10}
	}
	vs, err := NewValidatorSet(vals)
	if err != nil {
		t.Fatal(err)
	}

	// Duplicate votes from 1 Byzantine validator (10/40 = 25%) must NOT exceed 1/3.
	if vs.HasOneThirdPlusPower([][crypto.AddressSize]byte{wallets[0].Address, wallets[0].Address}) {
		t.Fatal("1/4 validator must not satisfy >1/3 power threshold even with duplicates")
	}
	// Two validators (20/40 = 50%) strictly exceed 1/3 total voting power.
	if !vs.HasOneThirdPlusPower([][crypto.AddressSize]byte{wallets[0].Address, wallets[1].Address}) {
		t.Fatal("2/4 validators must satisfy >1/3 power threshold")
	}
}

func TestEngine_ProcessVoteSkipsToHigherRoundOnlyOnOneThirdPlus(t *testing.T) {
	vals := make([]*crypto.Wallet, 4)
	vSetList := make([]*Validator, 4)
	for i := 0; i < 4; i++ {
		w, err := crypto.NewWallet()
		if err != nil {
			t.Fatal(err)
		}
		vals[i] = w
		vSetList[i] = &Validator{Address: w.Address, PublicKey: w.PublicKey, VotingPower: 1}
	}
	vs, err := NewValidatorSet(vSetList)
	if err != nil {
		t.Fatal(err)
	}
	st := state.NewStateDB()
	genesis, err := core.NewBlock(0, crypto.ZeroHash, st.CommitRoot(), time.Now().Add(-5*time.Second).UnixNano(), vals[0].Address, nil, 0, core.InitialBaseFee, 0)
	if err != nil {
		t.Fatal(err)
	}

	eng := NewEngine(vals[0].Address, vals[0].PublicKey, vals[0].PrivateKey, vs, st, mempool.New(16), genesis, nil, nil)

	// Set a safety lock at round 1 so we verify round catch-up preserves Tendermint locks.
	fakeLocked, err := core.NewBlock(1, genesis.Hash, genesis.Header.StateRoot, time.Now().UnixNano(), vals[1].Address, nil, 0, core.InitialBaseFee, 0)
	if err != nil {
		t.Fatal(err)
	}
	eng.mu.Lock()
	eng.round = 1
	eng.lockedRound = 1
	eng.lockedBlock = fakeLocked
	eng.mu.Unlock()

	// Single Byzantine vote (1/4 <= 1/3) at round 4 must NOT advance eng.round.
	v1 := &Vote{Type: VotePrevote, Height: 1, Round: 4, BlockHash: crypto.ZeroHash, Voter: vals[1].Address, PublicKey: vals[1].PublicKey}
	if err := v1.Sign(vals[1].PrivateKey); err != nil {
		t.Fatal(err)
	}
	if err := eng.ProcessVote(v1); err != nil {
		t.Fatalf("ProcessVote v1: %v", err)
	}
	if got := eng.Round(); got != 1 {
		t.Fatalf("expected round 1 to hold with single vote, got %d", got)
	}

	// Second vote at round 4 (2/4 > 1/3) proves >=1 honest peer is at round 4 -> fast-forward safely.
	v2 := &Vote{Type: VotePrecommit, Height: 1, Round: 4, BlockHash: crypto.ZeroHash, Voter: vals[2].Address, PublicKey: vals[2].PublicKey}
	if err := v2.Sign(vals[2].PrivateKey); err != nil {
		t.Fatal(err)
	}
	if err := eng.ProcessVote(v2); err != nil {
		t.Fatalf("ProcessVote v2: %v", err)
	}
	if got := eng.Round(); got != 4 {
		t.Fatalf("expected round catch-up to 4 on >1/3 power, got %d", got)
	}

	eng.mu.Lock()
	defer eng.mu.Unlock()
	if eng.lockedRound != 1 || eng.lockedBlock == nil || eng.lockedBlock.Hash != fakeLocked.Hash {
		t.Fatal("round catch-up cleared Tendermint safety lock unexpectedly")
	}
}
