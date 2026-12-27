package consensus

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mempool"
	"github.com/oenexa/oenexa/internal/state"
)

type testValNode struct {
	addr [crypto.AddressSize]byte
	pub  []byte
	priv []byte
	eng  *Engine
	st   *state.DB
}

func seedStateFromGenesis(genCfg *core.GenesisConfig) *state.DB {
	st := state.NewStateDB()
	for addr, bal := range genCfg.Allocations {
		st.Credit(addr, bal)
	}
	st.CommitRoot()
	return st
}

func makeFourValidatorCluster(t *testing.T) ([]*testValNode, *ValidatorSet, *core.Block) {
	t.Helper()
	vals := make([]*Validator, 4)
	nodes := make([]*testValNode, 4)
	addrs := make([][crypto.AddressSize]byte, 4)
	for i := 0; i < 4; i++ {
		w, err := crypto.NewWallet()
		if err != nil {
			t.Fatalf("NewWallet(%d): %v", i, err)
		}
		addrs[i] = w.Address
		vals[i] = &Validator{Address: w.Address, PublicKey: w.PublicKey, VotingPower: 100}
		nodes[i] = &testValNode{addr: w.Address, pub: w.PublicKey, priv: w.PrivateKey}
	}
	vs, err := NewValidatorSet(vals)
	if err != nil {
		t.Fatalf("NewValidatorSet: %v", err)
	}
	genCfg := core.DefaultGenesisConfig(addrs)
	genCfg.Timestamp = time.Now().Add(-10 * time.Second).UnixNano()
	genesis := genCfg.Build()

	for _, n := range nodes {
		st := seedStateFromGenesis(genCfg)
		pool := mempool.New(1000)
		eng := NewEngine(n.addr, n.pub, n.priv, vs, st, pool, genesis, nil, nil)
		n.st = st
		n.eng = eng
	}
	return nodes, vs, genesis
}

func TestBFT_ProposerCrashAfterPolkaLockRecoversLiveness(t *testing.T) {
	nodes, vs, _ := makeFourValidatorCluster(t)

	p0 := vs.ProposerForRound(1, 0)
	p1 := vs.ProposerForRound(1, 1)
	if p0 == nil || p1 == nil || p0.Address == p1.Address {
		t.Fatalf("expected distinct proposers for round 0 and round 1")
	}

	var proposer0, proposer1 *testValNode
	survivors := make([]*testValNode, 0, 3)
	for _, n := range nodes {
		if n.addr == p0.Address {
			proposer0 = n
		} else {
			survivors = append(survivors, n)
			if n.addr == p1.Address {
				proposer1 = n
			}
		}
	}
	if proposer0 == nil || proposer1 == nil {
		t.Fatal("failed to locate round-0 / round-1 proposers")
	}

	// Round 0: proposer0 proposes block B0 via Step; all 3 survivors validate & emit prevotes -> polka & lock on B0.
	var prevotes []*Vote
	for _, s := range survivors {
		s.eng.OnVoteBroadcast = func(v *Vote) {
			if v.Type == VotePrevote {
				prevotes = append(prevotes, v)
			}
		}
	}
	var b0 *core.Block
	proposer0.eng.OnBlockBroadcast = func(b *core.Block) { b0 = b }
	proposer0.eng.OnVoteBroadcast = func(v *Vote) {
		if v.Type == VotePrevote {
			prevotes = append(prevotes, v)
		}
	}
	if err := proposer0.eng.Step(context.Background()); err != nil {
		t.Fatalf("round 0 proposer0.Step: %v", err)
	}
	if b0 == nil {
		t.Fatal("round 0 did not broadcast proposal")
	}
	for _, s := range survivors {
		if err := s.eng.ProcessProposal(b0); err != nil {
			t.Fatalf("survivor ProcessProposal(B0): %v", err)
		}
	}
	// Deliver only the 3 survivor prevotes (3/4 > 2/3 quorum -> polka!).
	// Simulate proposer0 crash + round-0 precommit timeout before precommits arrive.
	for _, s := range survivors {
		for _, pv := range prevotes {
			if pv.Voter == proposer0.addr {
				continue
			}
			_ = s.eng.ProcessVote(pv)
		}
	}

	// Advance all 3 survivors to round 1 via AdvanceRound.
	for _, s := range survivors {
		s.eng.mu.Lock()
		locked := s.eng.lockedBlock != nil
		s.eng.mu.Unlock()
		if !locked {
			t.Fatal("expected survivor to hold Tendermint lock on B0 after polka")
		}
		if r := s.eng.AdvanceRound(); r != 1 {
			t.Fatalf("AdvanceRound = %d, want 1", r)
		}
	}

	// Round 1: proposer1 must re-propose validBlock B0 (signed by proposer0) and all 3 survivors must commit it!
	var r1Proposal *core.Block
	var r1Votes []*Vote
	proposer1.eng.OnBlockBroadcast = func(b *core.Block) { r1Proposal = b }
	for _, s := range survivors {
		s.eng.OnVoteBroadcast = func(v *Vote) { r1Votes = append(r1Votes, v) }
	}
	if err := proposer1.eng.Step(context.Background()); err != nil {
		t.Fatalf("round 1 re-proposal failed: %v", err)
	}
	if r1Proposal == nil || r1Proposal.Hash != b0.Hash {
		t.Fatalf("expected round 1 to re-propose locked validBlock B0")
	}

	for _, s := range survivors {
		if s == proposer1 {
			continue
		}
		if err := s.eng.ProcessProposal(r1Proposal); err != nil {
			t.Fatalf("round 1 survivor ProcessProposal(re-proposed B0) failed: %v", err)
		}
	}

	// Pump round-1 prevotes and resulting precommits until all 3 survivors commit height 1.
	for pass := 0; pass < 4; pass++ {
		batch := append([]*Vote(nil), r1Votes...)
		r1Votes = nil
		for _, v := range batch {
			for _, s := range survivors {
				_ = s.eng.ProcessVote(v)
			}
		}
	}

	for i, s := range survivors {
		if s.eng.Height() != 2 {
			t.Fatalf("survivor %d height = %d, want 2 (committed block 1)", i, s.eng.Height())
		}
		committed := s.eng.BlockByHeight(1)
		if committed == nil || committed.Hash != b0.Hash {
			t.Fatalf("survivor %d committed wrong block at height 1", i)
		}
		if err := VerifyCommitCertificate(vs, committed, core.ChainID); err != nil {
			t.Fatalf("survivor %d CommitCertificate invalid: %v", i, err)
		}
		// Original proposer0 (B0.Header.ValidatorAddr) must receive the block reward, not proposer1.
		gotBal := s.st.GetBalance(proposer0.addr)
		wantMin := core.GenesisPremine/4 + core.BlockReward(1)
		if gotBal < wantMin {
			t.Fatalf("survivor %d did not credit block reward to original proposer0: got %d < %d", i, gotBal, wantMin)
		}
	}
}

func TestVote_ChainIDDomainSeparationAndCommitCertValidation(t *testing.T) {
	nodes, vs, genesis := makeFourValidatorCluster(t)
	blk := &core.Block{
		Header: core.BlockHeader{
			Version:       core.ProtocolVersion,
			Height:        1,
			PrevHash:      genesis.Hash,
			MerkleRoot:    core.EmptyMerkleRoot(),
			StateRoot:     genesis.Header.StateRoot,
			Timestamp:     genesis.Header.Timestamp + int64(time.Second),
			ValidatorAddr: nodes[0].addr,
			GasLimit:      core.BlockGasLimit,
			BaseFee:       core.InitialBaseFee,
		},
	}
	blk.Hash = blk.ComputeHash()

	vChain2 := &Vote{
		ChainID:   2,
		Type:      VotePrecommit,
		Height:    1,
		Round:     0,
		BlockHash: blk.Hash,
		Voter:     nodes[0].addr,
		PublicKey: nodes[0].pub,
	}
	if err := vChain2.Sign(nodes[0].priv); err != nil {
		t.Fatalf("Sign chain2 vote: %v", err)
	}
	if err := vChain2.VerifyForChain(1); err == nil {
		t.Fatal("expected VerifyForChain(1) to reject chain 2 vote")
	}
	if err := vChain2.VerifyForChain(2); err != nil {
		t.Fatalf("expected VerifyForChain(2) to accept chain 2 vote: %v", err)
	}

	votesMap := make(map[string]*Vote)
	for i := 0; i < 3; i++ {
		v := &Vote{
			ChainID:   core.ChainID,
			Type:      VotePrecommit,
			Height:    1,
			Round:     0,
			BlockHash: blk.Hash,
			Voter:     nodes[i].addr,
			PublicKey: nodes[i].pub,
		}
		if err := v.Sign(nodes[i].priv); err != nil {
			t.Fatalf("Sign vote %d: %v", i, err)
		}
		votesMap[crypto.ToHex(nodes[i].addr)] = v
		if i == 0 {
			blk.CommitVotes = BuildCommitVotes(votesMap)
			if err := VerifyCommitCertificate(vs, blk, core.ChainID); err == nil {
				t.Fatal("expected 1/4 precommit certificate to fail quorum")
			}
		}
	}
	blk.CommitVotes = BuildCommitVotes(votesMap)
	if err := VerifyCommitCertificate(vs, blk, core.ChainID); err != nil {
		t.Fatalf("expected 3/4 precommit certificate to pass, got: %v", err)
	}
	blk.CommitVotes = append(blk.CommitVotes, blk.CommitVotes[0])
	if err := VerifyCommitCertificate(vs, blk, core.ChainID); err == nil {
		t.Fatal("expected duplicate voter commit certificate to fail")
	}
}

func TestPersistentSigner_EnsureHWMFloorAndCorruptVotesFailClosed(t *testing.T) {
	w, err := crypto.NewWallet()
	if err != nil {
		t.Fatalf("NewWallet: %v", err)
	}
	hwmPath := filepath.Join(t.TempDir(), "validator_hwm.json")

	if err := EnsureHWMFloor(hwmPath, 42); err != nil {
		t.Fatalf("EnsureHWMFloor: %v", err)
	}
	signer, err := OpenPersistentLocalSigner(w.Address, w.PublicKey, w.PrivateKey, hwmPath)
	if err != nil {
		t.Fatalf("OpenPersistentLocalSigner: %v", err)
	}
	staleVote := &Vote{ChainID: core.ChainID, Type: VotePrevote, Height: 42, Round: 0, Voter: w.Address, PublicKey: w.PublicKey}
	if err := signer.SignVote(staleVote); err == nil {
		t.Fatal("expected stale vote at height <= restored HWM floor to be rejected")
	}
	nextVote := &Vote{ChainID: core.ChainID, Type: VotePrevote, Height: 43, Round: 0, Voter: w.Address, PublicKey: w.PublicKey}
	if err := signer.SignVote(nextVote); err != nil {
		t.Fatalf("expected vote at height 43 above floor to succeed: %v", err)
	}

	corruptPath := filepath.Join(t.TempDir(), "corrupt_hwm.json")
	raw := `{"last_vote_height": 10, "has_voted": true, "votes_at_height": {"malformed_key": [0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0]}}`
	if err := os.WriteFile(corruptPath, []byte(raw), 0o600); err != nil {
		t.Fatalf("write corrupt hwm: %v", err)
	}
	if _, err := OpenPersistentLocalSigner(w.Address, w.PublicKey, w.PrivateKey, corruptPath); err == nil {
		t.Fatal("expected OpenPersistentLocalSigner to fail closed on malformed VotesAtHeight key")
	}
}
