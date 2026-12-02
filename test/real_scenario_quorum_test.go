package test_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mempool"
	"github.com/oenexa/oenexa/internal/state"
)

func callRPC(t *testing.T, endpoint, method string, params interface{}) interface{} {
	t.Helper()
	reqBody, err := json.Marshal(map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		t.Fatalf("callRPC marshal: %v", err)
	}

	resp, err := http.Post(endpoint, "application/json", bytes.NewReader(reqBody))
	if err != nil {
		t.Fatalf("callRPC POST %s: %v", method, err)
	}
	defer resp.Body.Close()

	var r struct {
		Result interface{} `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		t.Fatalf("callRPC decode: %v", err)
	}
	if r.Error != nil {
		t.Fatalf("RPC error in %s: [%d] %s", method, r.Error.Code, r.Error.Message)
	}
	return r.Result
}

func reencodeJSON(in, out interface{}) {
	b, _ := json.Marshal(in)
	_ = json.Unmarshal(b, out)
}

// TestRealScenario_UnshieldAndDoubleSpendPrevention tests:
// 1. Unshielding funds from the shielded pool back to a transparent address.
// 2. Rejecting duplicate unshield attempts with the same nullifier (anti-double-spend).
// 3. Rejecting transactions with invalid/replayed nonces.
// 4. Rejecting transactions with tampered signatures.
func TestRealScenario_UnshieldAndDoubleSpendPrevention(t *testing.T) {
	valWallet, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}
	userWallet, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}

	st := state.NewStateDB()
	st.SetShieldedVerifier(func(_ *state.DB, _ *core.Transaction) error { return nil })
	st.SetAccount(userWallet.Address, &state.Account{
		Balance: 1_000 * core.OneONXC,
		Nonce:   0,
	})
	// Fund shielded pool directly with 500 ONXC
	st.CreditShieldedPool(500 * core.OneONXC)

	vs, err := consensus.NewValidatorSet([]*consensus.Validator{
		{Address: valWallet.Address, PublicKey: valWallet.PublicKey, VotingPower: 100},
	})
	if err != nil {
		t.Fatal(err)
	}

	genesisBlk, _ := core.NewBlock(0, crypto.ZeroHash, st.CommitRoot(), time.Now().Add(-10*time.Second).UnixNano(), valWallet.Address, nil, 0, core.InitialBaseFee, 0)
	pool := mempool.New(1000)
	engine := consensus.NewEngine(valWallet.Address, valWallet.PublicKey, valWallet.PrivateKey, vs, st, pool, genesisBlk, nil, nil)

	// 1. Prepare valid unshield transaction
	unshieldAmount := 200 * core.OneONXC
	var nullifier [crypto.HashSize]byte
	h := crypto.Hash256([]byte("unique_secret_nullifier_001"))
	copy(nullifier[:], h[:])

	txUnshield := core.NewUnshield(
		userWallet.Address,
		userWallet.PublicKey,
		0,
		unshieldAmount,
		core.InitialBaseFee,
		nullifier,
		[]byte("valid_zk_proof_bytes"),
	)
	if err := txUnshield.Sign(userWallet.PrivateKey); err != nil {
		t.Fatalf("failed to sign unshield tx: %v", err)
	}

	if err := pool.Add(txUnshield); err != nil {
		t.Fatalf("failed to add unshield tx: %v", err)
	}

	// Produce Block 1
	blk1, snap1, err := engine.BuildBlock(1)
	if err != nil {
		t.Fatalf("build block failed: %v", err)
	}
	if err := engine.Commit(blk1, snap1); err != nil {
		t.Fatalf("commit block failed: %v", err)
	}

	// Verify user received unshielded funds
	userAcc := st.GetAccount(userWallet.Address)
	expectedUserBal := 1_000*core.OneONXC + unshieldAmount - (core.GasUnshield * core.InitialBaseFee)
	if userAcc.Balance != expectedUserBal {
		t.Errorf("user balance mismatch after unshield: want %d, got %d", expectedUserBal, userAcc.Balance)
	}

	// Verify shielded pool balance decreased by exactly unshieldAmount
	if st.GetShieldedBalance() != 300*core.OneONXC {
		t.Errorf("shielded pool balance: want %d, got %d", 300*core.OneONXC, st.GetShieldedBalance())
	}

	// 2. Anti-Double-Spend: Attempt to reuse the exact same nullifier in a new tx
	txDoubleSpend := core.NewUnshield(
		userWallet.Address,
		userWallet.PublicKey,
		1, // Next nonce
		unshieldAmount,
		core.InitialBaseFee,
		nullifier, // Same nullifier!
		[]byte("fake_duplicate_zk_proof"),
	)
	_ = txDoubleSpend.Sign(userWallet.PrivateKey)

	// Block builder should skip or reject the double-spend tx
	_ = pool.Add(txDoubleSpend)
	blk2, snap2, err := engine.BuildBlock(2)
	if err != nil {
		t.Fatalf("build block 2 failed: %v", err)
	}
	if len(blk2.Txs) != 0 {
		t.Errorf("double-spend tx was incorrectly included in block 2!")
	}
	_ = engine.Commit(blk2, snap2)
	// Purge the rejected double spend from mempool
	pool.PurgeCommitted([]*core.Transaction{txDoubleSpend})

	// 3. Nonce Replay attack: Submit tx with already used nonce
	txReplay := core.NewTransfer(
		userWallet.Address,
		valWallet.Address,
		userWallet.PublicKey,
		0, // Already used nonce 0!
		10*core.OneONXC,
		core.InitialBaseFee,
	)
	_ = txReplay.Sign(userWallet.PrivateKey)
	if err := pool.Add(txReplay); err == nil {
		// Even if mempool accepted, block builder must skip it
		blk3, snap3, err := engine.BuildBlock(3)
		if err != nil {
			t.Fatalf("build block 3 failed: %v", err)
		}
		if len(blk3.Txs) != 0 {
			t.Errorf("replayed nonce tx was incorrectly included in block!")
		}
		_ = engine.Commit(blk3, snap3)
	}

	// 4. Tampered Signature attack: Tamper with transaction amount
	txTampered := core.NewTransfer(
		userWallet.Address,
		valWallet.Address,
		userWallet.PublicKey,
		1,
		10*core.OneONXC,
		core.InitialBaseFee,
	)
	_ = txTampered.Sign(userWallet.PrivateKey)
	txTampered.Amount = 999_999 * core.OneONXC // Tamper after signing!
	if err := txTampered.Verify(); err == nil {
		t.Error("tampered tx should fail cryptographic signature verification")
	}
}

// TestRealScenario_MultiValidatorQuorumAndSlashing tests:
// 1. 4-validator BFT consensus.
// 2. Successful block commit when > 2/3 (3 of 4) validators vote.
// 3. Equivocation detection when a rogue validator signs two different block hashes at the same round.
// 4. Automatic slashing of the rogue validator's stake and voting power.
func TestRealScenario_MultiValidatorQuorumAndSlashing(t *testing.T) {
	// Create 4 validators
	validators := make([]*crypto.Wallet, 4)
	valSetList := make([]*consensus.Validator, 4)
	for i := 0; i < 4; i++ {
		w, err := crypto.NewWallet()
		if err != nil {
			t.Fatal(err)
		}
		validators[i] = w
		valSetList[i] = &consensus.Validator{
			Address:     w.Address,
			PublicKey:   w.PublicKey,
			VotingPower: 10,
		}
	}

	vs, err := consensus.NewValidatorSet(valSetList)
	if err != nil {
		t.Fatal(err)
	}

	st := state.NewStateDB()
	for _, w := range validators {
		st.SetAccount(w.Address, &state.Account{
			Balance: 10_000 * core.OneONXC,
		})
	}

	genesisBlk, _ := core.NewBlock(0, crypto.ZeroHash, st.CommitRoot(), time.Now().Add(-10*time.Second).UnixNano(), validators[0].Address, nil, 0, core.InitialBaseFee, 0)
	pool := mempool.New(100)

	// Engine runs as validator 1 (since Proposer for height 1 is 1 % 4 = validators[1])
	engine := consensus.NewEngine(
		validators[1].Address,
		validators[1].PublicKey,
		validators[1].PrivateKey,
		vs,
		st,
		pool,
		genesisBlk,
		nil,
		nil,
	)

	// Propose Block 1
	blk1, snap1, err := engine.BuildBlock(1)
	if err != nil {
		t.Fatalf("build block 1 failed: %v", err)
	}

	// Process proposal in engine
	err = engine.ProcessProposal(blk1)
	if err != nil {
		t.Fatalf("process proposal: %v", err)
	}

	// Validator 0 and 2 cast prevotes (Total: Val1 (local) + Val0 + Val2 = 30/40 power = 75% > 66.7% quorum!)
	v0Prevote := &consensus.Vote{
		Type:      consensus.VotePrevote,
		Height:    1,
		Round:     0,
		BlockHash: blk1.Hash,
		Voter:     validators[0].Address,
		PublicKey: validators[0].PublicKey,
	}
	_ = v0Prevote.Sign(validators[0].PrivateKey)
	if err := engine.ProcessVote(v0Prevote); err != nil {
		t.Fatalf("v0 prevote failed: %v", err)
	}

	v2Prevote := &consensus.Vote{
		Type:      consensus.VotePrevote,
		Height:    1,
		Round:     0,
		BlockHash: blk1.Hash,
		Voter:     validators[2].Address,
		PublicKey: validators[2].PublicKey,
	}
	_ = v2Prevote.Sign(validators[2].PrivateKey)
	if err := engine.ProcessVote(v2Prevote); err != nil {
		t.Fatalf("v2 prevote failed: %v", err)
	}

	// Now test Equivocation: Validator 3 votes for a DIFFERENT block hash at the same round
	fakeHash := crypto.Hash256([]byte("fake_conflicting_block"))
	v3VoteA := &consensus.Vote{
		Type:      consensus.VotePrevote,
		Height:    1,
		Round:     0,
		BlockHash: blk1.Hash,
		Voter:     validators[3].Address,
		PublicKey: validators[3].PublicKey,
	}
	_ = v3VoteA.Sign(validators[3].PrivateKey)
	_ = engine.ProcessVote(v3VoteA)

	// Equivocation vote from Validator 3
	v3VoteB := &consensus.Vote{
		Type:      consensus.VotePrevote,
		Height:    1,
		Round:     0,
		BlockHash: fakeHash,
		Voter:     validators[3].Address,
		PublicKey: validators[3].PublicKey,
	}
	_ = v3VoteB.Sign(validators[3].PrivateKey)

	// Processing the conflicting vote MUST detect equivocation without mutating state prior to commit.
	slashErr := engine.ProcessVote(v3VoteB)
	if slashErr == nil {
		t.Error("expected equivocation error, got nil")
	}

	// Build and commit a block that includes the queued equivocation evidence -> deterministic slashing.
	if err := engine.Commit(blk1, snap1); err != nil {
		t.Fatalf("commit blk1: %v", err)
	}
	blk2, snap2, err := engine.BuildBlock(2)
	if err != nil {
		t.Fatalf("build block 2 with evidence: %v", err)
	}
	if err := engine.Commit(blk2, snap2); err != nil {
		t.Fatalf("commit blk2: %v", err)
	}

	// Check that Validator 3 was slashed deterministically:
	// Initial balance was 10,000 ONXC -> 10% penalty slashed (9,000 ONXC remaining)
	val3Acc := st.GetAccount(validators[3].Address)
	expectedVal3Bal := 9_000 * core.OneONXC
	if val3Acc.Balance != expectedVal3Bal {
		t.Errorf("val3 slashed balance: want %d, got %d", expectedVal3Bal, val3Acc.Balance)
	}

	// Check that Validator 3 voting power was slashed in validator set
	v3Entry := vs.Get(validators[3].Address)
	if v3Entry.VotingPower >= 10 {
		t.Errorf("val3 voting power not slashed: %d", v3Entry.VotingPower)
	}
}
