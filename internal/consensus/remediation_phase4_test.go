package consensus

import (
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mempool"
	"github.com/oenexa/oenexa/internal/state"
)

func TestPhase4_ValidatorSlashOnceJailAndInjectBlockIdempotence(t *testing.T) {
	w0, _ := crypto.NewWallet()
	w1, _ := crypto.NewWallet()
	w2, _ := crypto.NewWallet()

	vs, err := NewValidatorSet([]*Validator{
		{Address: w0.Address, PublicKey: w0.PublicKey, VotingPower: 2},
		{Address: w1.Address, PublicKey: w1.PublicKey, VotingPower: 1},
		{Address: w2.Address, PublicKey: w2.PublicKey, VotingPower: 2},
	})
	if err != nil {
		t.Fatalf("NewValidatorSet: %v", err)
	}

	vA := &Vote{Type: VotePrevote, Height: 1, Round: 0, BlockHash: crypto.Hash256([]byte("A")), Voter: w1.Address, PublicKey: w1.PublicKey}
	vB := &Vote{Type: VotePrevote, Height: 1, Round: 0, BlockHash: crypto.Hash256([]byte("B")), Voter: w1.Address, PublicKey: w1.PublicKey}
	if err := vA.Sign(w1.PrivateKey); err != nil {
		t.Fatal(err)
	}
	if err := vB.Sign(w1.PrivateKey); err != nil {
		t.Fatal(err)
	}

	ev := core.EquivocationEvidence{
		VoteType: vA.Type, Height: vA.Height, Round: vA.Round,
		Voter: w1.Address, PublicKey: w1.PublicKey,
		HashA: vA.BlockHash, SigA: vA.Signature,
		HashB: vB.BlockHash, SigB: vB.Signature,
	}
	evKey := EvidenceKey(ev)

	if !vs.SlashOnce(evKey, w1.Address, 1) {
		t.Fatal("first SlashOnce must succeed")
	}
	if vs.SlashOnce(evKey, w1.Address, 1) {
		t.Fatal("duplicate SlashOnce with same evidenceKey must be ignored")
	}
	if got := vs.Get(w1.Address).VotingPower; got != 0 {
		t.Fatalf("slashed w1 power: want 0, got %d", got)
	}
	if got := vs.TotalPower(); got != 4 {
		t.Fatalf("total power after w1 jail: want 4, got %d", got)
	}

	// ProposerForRound at (height+round)%3 == 1 normally selects w1; now it must skip jailed w1 cleanly.
	prop := vs.ProposerForRound(1, 0)
	if prop == nil || prop.Address == w1.Address || prop.VotingPower == 0 {
		t.Fatalf("expected active validator instead of jailed w1, got %v", prop)
	}

	// Restart hydration via InjectBlock must preserve slash once without double-slashing.
	gen := core.DefaultGenesisConfig([][crypto.AddressSize]byte{w0.Address, w1.Address, w2.Address}).Build()
	vsRestart, _ := NewValidatorSet([]*Validator{
		{Address: w0.Address, PublicKey: w0.PublicKey, VotingPower: 2},
		{Address: w1.Address, PublicKey: w1.PublicKey, VotingPower: 1},
		{Address: w2.Address, PublicKey: w2.PublicKey, VotingPower: 2},
	})
	st := state.NewStateDB()
	eng := NewEngine(w1.Address, w1.PublicKey, w1.PrivateKey, vsRestart, st, mempool.New(8), gen, nil, nil)

	blk := &core.Block{
		Header:   core.BlockHeader{Version: 1, Height: 1, PrevHash: gen.Hash, ValidatorAddr: w0.Address, BaseFee: core.InitialBaseFee, Timestamp: time.Now().UnixNano()},
		Evidence: []core.EquivocationEvidence{ev},
	}
	blk.Hash = blk.ComputeHash()
	eng.InjectBlock(blk)
	eng.InjectBlock(blk) // second call must stay idempotent

	if got := vsRestart.Get(w1.Address).VotingPower; got != 0 {
		t.Fatalf("restarted validator power: want 0, got %d", got)
	}
	if got := vsRestart.SlashCount(w1.Address); got != 1 {
		t.Fatalf("restarted slash count: want 1, got %d", got)
	}

	// Jailed zero-power validator must not emit BFT votes.
	broadcastCount := 0
	eng.OnVoteBroadcast = func(_ *Vote) { broadcastCount++ }
	eng.mu.Lock()
	eng.castVoteLocked(VotePrevote, 2, gen.Hash)
	eng.mu.Unlock()
	if broadcastCount != 0 {
		t.Fatalf("jailed validator broadcast %d votes, want 0", broadcastCount)
	}
}

func TestPhase4_DelegationSyncEpochRebalanceAndSnapshotRestore(t *testing.T) {
	w0, _ := crypto.NewWallet()
	w1, _ := crypto.NewWallet()
	staker, _ := crypto.NewWallet()

	vs, _ := NewValidatorSet([]*Validator{
		{Address: w0.Address, PublicKey: w0.PublicKey, VotingPower: 1},
		{Address: w1.Address, PublicKey: w1.PublicKey, VotingPower: 1},
	})
	dm := NewDelegationManager(vs, 50)

	stakeAmt := uint64(3_500 * core.OneONXC) // +3 votes at DefaultStakePerVote (1000 ONXC)
	unstakeAmt := uint64(1_000 * core.OneONXC)

	blk1 := &core.Block{
		Header: core.BlockHeader{Height: 1},
		Txs: []*core.Transaction{
			{Type: core.TxStake, From: staker.Address, To: w0.Address, Amount: stakeAmt},
			{Type: core.TxStake, From: staker.Address, To: w1.Address, Amount: 5_000 * core.OneONXC},
		},
	}
	res1 := []*state.TxResult{
		{Success: true},
		{Success: false}, // reverted tx must not alter delegation state
	}
	dm.ApplyCommittedBlock(blk1, res1, 2)
	// Replay of height 1 must be strictly idempotent.
	dm.ApplyCommittedBlock(blk1, res1, 2)

	if got := dm.TotalDelegatedStake(); got != stakeAmt {
		t.Fatalf("total delegated after blk1: want %d, got %d", stakeAmt, got)
	}

	// Height 2 triggers epoch rebalance (2 % 2 == 0).
	blk2 := &core.Block{
		Header: core.BlockHeader{Height: 2},
		Txs: []*core.Transaction{
			{Type: core.TxUnstake, From: staker.Address, To: w0.Address, Amount: unstakeAmt},
		},
	}
	dm.ApplyCommittedBlock(blk2, []*state.TxResult{{Success: true}}, 2)

	// Remaining 2500 ONXC / 1000 ONXC = +2 bonus + 1 base = 3 voting power.
	if got := vs.Get(w0.Address).VotingPower; got != 3 {
		t.Fatalf("epoch-rebalanced voting power for w0: want 3, got %d", got)
	}

	// Marshal and restore into fresh instances.
	raw, err := MarshalConsensusSnapshot(vs, dm)
	if err != nil {
		t.Fatalf("MarshalConsensusSnapshot: %v", err)
	}
	vs2, _ := NewValidatorSet([]*Validator{
		{Address: w0.Address, PublicKey: w0.PublicKey, VotingPower: 1},
		{Address: w1.Address, PublicKey: w1.PublicKey, VotingPower: 1},
	})
	dm2 := NewDelegationManager(vs2, 50)
	if err := ApplyConsensusSnapshot(raw, vs2, dm2); err != nil {
		t.Fatalf("ApplyConsensusSnapshot: %v", err)
	}
	if vs2.Get(w0.Address).VotingPower != 3 || dm2.LastAppliedHeight() != 2 {
		t.Fatalf("restored mismatch: power=%d height=%d", vs2.Get(w0.Address).VotingPower, dm2.LastAppliedHeight())
	}
	dels := dm2.GetDelegations(staker.Address)
	if len(dels) != 1 || dels[0].Amount != stakeAmt-unstakeAmt {
		t.Fatalf("restored delegations mismatch: %+v", dels)
	}
}
