package consensus

import (
	"errors"
	"testing"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/state"
)

func TestPhase1_Consensus_NoPrecommitWithoutValidatedProposal(t *testing.T) {
	e1, e2, w1, w2 := setupTestBFT(t)

	// Ensure e2 holds NO proposal yet, then feed >2/3 prevotes for unseen hashX.
	unseenHash := crypto.Hash256([]byte("unvalidated_fork_block"))
	v1 := &Vote{Type: VotePrevote, Height: 1, Round: 0, BlockHash: unseenHash, Voter: w1.Address, PublicKey: w1.PublicKey}
	v2 := &Vote{Type: VotePrevote, Height: 1, Round: 0, BlockHash: unseenHash, Voter: w2.Address, PublicKey: w2.PublicKey}
	_ = v1.Sign(w1.PrivateKey)
	_ = v2.Sign(w2.PrivateKey)

	if err := e2.ProcessVote(v1); err != nil {
		t.Fatalf("ProcessVote v1: %v", err)
	}
	if err := e2.ProcessVote(v2); err != nil {
		t.Fatalf("ProcessVote v2: %v", err)
	}

	e2.mu.Lock()
	defer e2.mu.Unlock()
	if e2.lockedBlock != nil {
		t.Fatal("validator must NOT lock on unvalidated block hash")
	}
	// Precommit cast by e2 must be ZeroHash (nil), NOT unseenHash.
	if votesForUnseen := e2.precommits[0][unseenHash]; votesForUnseen != nil && votesForUnseen[crypto.ToHex(w2.Address)] != nil {
		t.Fatal("validator illegally precommitted to unvalidated unseen block hash")
	}
	_ = e1
}

func TestPhase1_Consensus_AtomicRollbackAndInjectEvidencePersistence(t *testing.T) {
	e1, e2, _, val2Wallet := setupTestBFT(t)

	// Equivocation evidence from w2
	ev := core.EquivocationEvidence{
		Height: 1, Round: 0, VoteType: VotePrevote, Voter: val2Wallet.Address, PublicKey: val2Wallet.PublicKey,
		HashA: crypto.Hash256([]byte("A")), HashB: crypto.Hash256([]byte("B")),
	}
	vA := &Vote{Type: VotePrevote, Height: 1, Round: 0, BlockHash: ev.HashA, Voter: val2Wallet.Address, PublicKey: val2Wallet.PublicKey}
	vB := &Vote{Type: VotePrevote, Height: 1, Round: 0, BlockHash: ev.HashB, Voter: val2Wallet.Address, PublicKey: val2Wallet.PublicKey}
	_ = vA.Sign(val2Wallet.PrivateKey)
	_ = vB.Sign(val2Wallet.PrivateKey)
	_ = e1.ProcessVote(vA)
	_ = e1.ProcessVote(vB)

	blk1, snap1, err := e1.BuildBlock(1)
	if err != nil {
		t.Fatalf("BuildBlock: %v", err)
	}

	// Simulate OnBlockCommitted persistence failure: state must roll back cleanly.
	preBal := e1.state.GetAccount(val2Wallet.Address).Balance
	e1.OnBlockCommitted = func(_ *core.Block, _ []*state.TxResult) error {
		return errors.New("disk I/O failure")
	}
	if err := e1.Commit(blk1, snap1); err == nil {
		t.Fatal("expected Commit error on OnBlockCommitted failure")
	}
	if e1.Height() != 1 {
		t.Fatalf("expected height to stay 1 after failed Commit, got %d", e1.Height())
	}
	if got := e1.state.GetAccount(val2Wallet.Address).Balance; got != preBal {
		t.Fatalf("state balance mutated after failed Commit: want %d, got %d", preBal, got)
	}

	// Simulate node restart/sync calling InjectBlock(blk1): e2 must mark blk1's evidence applied!
	e2.InjectBlock(blk1)
	e2.mu.Lock()
	errVerify := e2.verifyEvidenceLocked(ev, 2)
	e2.mu.Unlock()
	if errVerify == nil {
		t.Fatal("expected already-applied evidence to be rejected after InjectBlock")
	}
}
