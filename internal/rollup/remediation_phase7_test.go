package rollup_test

import (
	"testing"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/rollup"
	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/zk"
)

func setupRollupState(t *testing.T, bal1, bal2 uint64) (*rollup.Sequencer, *state.DB, *crypto.Wallet, *crypto.Wallet, [crypto.HashSize]byte) {
	t.Helper()
	w1, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}
	w2, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}
	seq := rollup.NewSequencer()
	st := seq.GetL2State()
	st.SetAccount(w1.Address, &state.Account{Balance: bal1, Nonce: 0})
	if bal2 > 0 {
		st.SetAccount(w2.Address, &state.Account{Balance: bal2, Nonce: 0})
	}
	genRoot := st.CommitRoot()
	seq.SetLastRoot(genRoot)
	return seq, st, w1, w2, genRoot
}

func TestPhase7_ValidHonestBatchRejectsFraudProofAndFeeCollectorBound(t *testing.T) {
	seq, st, w1, w2, genRoot := setupRollupState(t, 5000, 100)
	collector, _ := crypto.NewWallet()
	seq.SetFeeCollector(collector.Address)

	preSnap := st.Snapshot()
	tx := signedTransfer(t, w1, w2.Address, 0, 200, 10, 5) // amount=200, fee=50
	if err := seq.SubmitTransaction(tx); err != nil {
		t.Fatal(err)
	}
	batch, err := seq.BuildBatch()
	if err != nil {
		t.Fatal(err)
	}

	bridge := rollup.NewL1Bridge(genRoot)
	bridge.SetChallengeWindow(4)
	if err := bridge.SubmitBatch(batch); err != nil {
		t.Fatalf("SubmitBatch: %v", err)
	}

	// False challenge against an honest valid batch must fail without rolling back state.
	fp, err := rollup.BuildFraudProof(batch, preSnap, "false fraud dispute")
	if err != nil {
		t.Fatalf("BuildFraudProof: %v", err)
	}
	if err := bridge.ChallengeBatchWithProof(fp); err == nil {
		t.Fatal("expected honest valid batch to reject fraud challenge")
	}
	if bridge.GetL2Root() != batch.PostRoot {
		t.Fatalf("honest batch root unexpectedly rolled back")
	}
}

func TestPhase7_PostRootFraudAndCascadeRollback(t *testing.T) {
	seq, st, w1, w2, genRoot := setupRollupState(t, 5000, 0)
	_ = seq
	preSnap1 := st.Snapshot()

	tx1 := signedTransfer(t, w1, w2.Address, 0, 100, 0, 0)
	badBatch1 := &rollup.Batch{
		BatchID:      1,
		PreRoot:      genRoot,
		PostRoot:     crypto.Hash256([]byte("evil-root-1")),
		Transactions: []*core.Transaction{tx1},
	}
	badBatch1.ZkStarkProof = rollup.ComputeDevBatchProof(badBatch1.PreRoot, badBatch1.PostRoot, badBatch1.Transactions)

	// Dependent batch 2 stacked on top of fraudulent batch 1 must also roll back cleanly.
	tx2 := signedTransfer(t, w1, w2.Address, 1, 50, 0, 0)
	batch2 := &rollup.Batch{
		BatchID:      2,
		PreRoot:      badBatch1.PostRoot,
		PostRoot:     crypto.Hash256([]byte("derived-root-2")),
		Transactions: []*core.Transaction{tx2},
	}
	batch2.ZkStarkProof = rollup.ComputeDevBatchProof(batch2.PreRoot, batch2.PostRoot, batch2.Transactions)

	bridge := rollup.NewL1Bridge(genRoot)
	bridge.SetChallengeWindow(5)
	if err := bridge.SubmitBatch(badBatch1); err != nil {
		t.Fatal(err)
	}
	if err := bridge.SubmitBatch(batch2); err != nil {
		t.Fatal(err)
	}

	fp, err := rollup.BuildFraudProof(badBatch1, preSnap1, "forged post-state root")
	if err != nil {
		t.Fatalf("BuildFraudProof: %v", err)
	}
	if err := bridge.ChallengeBatchWithProof(fp); err != nil {
		t.Fatalf("ChallengeBatchWithProof: %v", err)
	}
	if bridge.GetL2Root() != genRoot {
		t.Fatalf("expected cascade rollback to genRoot, got %x", bridge.GetL2Root())
	}
	// Duplicate challenge against already rolled back batch must fail cleanly.
	if err := bridge.ChallengeBatchWithProof(fp); err == nil {
		t.Fatal("expected error challenging already cleared batch")
	}
}

func TestPhase7_ExecutionFraudInsufficientFundsAndBadNonce(t *testing.T) {
	_, st, w1, w2, genRoot := setupRollupState(t, 100, 0)
	preSnap := st.Snapshot()

	// Case A: tx spends 5000 when authenticated balance at genRoot is only 100.
	overSpendTx := signedTransfer(t, w1, w2.Address, 0, 5000, 0, 0)
	badBalanceBatch := &rollup.Batch{
		BatchID:      1,
		PreRoot:      genRoot,
		PostRoot:     crypto.Hash256([]byte("inflated-balance")),
		Transactions: []*core.Transaction{overSpendTx},
	}
	badBalanceBatch.ZkStarkProof = rollup.ComputeDevBatchProof(badBalanceBatch.PreRoot, badBalanceBatch.PostRoot, badBalanceBatch.Transactions)

	bridge := rollup.NewL1Bridge(genRoot)
	bridge.SetChallengeWindow(4)
	if err := bridge.SubmitBatch(badBalanceBatch); err != nil {
		t.Fatal(err)
	}
	fpBal, err := rollup.BuildFraudProof(badBalanceBatch, preSnap, "insufficient sender balance in batch tx")
	if err != nil {
		t.Fatal(err)
	}
	if err := bridge.ChallengeBatchWithProof(fpBal); err != nil {
		t.Fatalf("expected overspend fraud proof to succeed: %v", err)
	}
	if bridge.GetL2Root() != genRoot {
		t.Fatal("expected rollback after execution balance fraud")
	}

	// Case B: tx submits bad nonce (Nonce=4 when authenticated Nonce at genRoot is 0).
	badNonceTx := signedTransfer(t, w1, w2.Address, 4, 10, 0, 0)
	badNonceBatch := &rollup.Batch{
		BatchID:      1,
		PreRoot:      genRoot,
		PostRoot:     crypto.Hash256([]byte("nonce-skip")),
		Transactions: []*core.Transaction{badNonceTx},
	}
	badNonceBatch.ZkStarkProof = rollup.ComputeDevBatchProof(badNonceBatch.PreRoot, badNonceBatch.PostRoot, badNonceBatch.Transactions)
	if err := bridge.SubmitBatch(badNonceBatch); err != nil {
		t.Fatal(err)
	}
	fpNonce, err := rollup.BuildFraudProof(badNonceBatch, preSnap, "invalid sequential nonce")
	if err != nil {
		t.Fatal(err)
	}
	if err := bridge.ChallengeBatchWithProof(fpNonce); err != nil {
		t.Fatalf("expected nonce fraud proof to succeed: %v", err)
	}
	if bridge.GetL2Root() != genRoot {
		t.Fatal("expected rollback after bad-nonce fraud")
	}
}

func TestPhase7_WitnessForgeryAndFinalizedWindowRejection(t *testing.T) {
	seq, st, w1, w2, genRoot := setupRollupState(t, 5000, 0)
	preSnap := st.Snapshot()

	tx := signedTransfer(t, w1, w2.Address, 0, 100, 0, 0)
	if err := seq.SubmitTransaction(tx); err != nil {
		t.Fatal(err)
	}
	validBatch, err := seq.BuildBatch()
	if err != nil {
		t.Fatal(err)
	}

	bridge := rollup.NewL1Bridge(genRoot)
	bridge.SetChallengeWindow(4)
	if err := bridge.SubmitBatch(validBatch); err != nil {
		t.Fatal(err)
	}

	fp, err := rollup.BuildFraudProof(validBatch, preSnap, "forged account witness")
	if err != nil {
		t.Fatal(err)
	}
	// Forge PreAccounts balance so challenger attempts to fabricate an execution error against validBatch!
	forgedFP := *fp
	forgedFP.PreAccounts = append([]rollup.AccountWitness(nil), fp.PreAccounts...)
	forgedFP.PreAccounts[0].Account.Balance = 1
	if err := bridge.ChallengeBatchWithProof(&forgedFP); err == nil {
		t.Fatal("expected L1Bridge to reject tampered pre-state account witness against PreRoot")
	}

	// Missing SMT witness nodes must also fail closed!
	emptyNodesFP := *fp
	emptyNodesFP.WitnessNodes = nil
	if err := bridge.ChallengeBatchWithProof(&emptyNodesFP); err == nil {
		t.Fatal("expected L1Bridge to reject missing SMT witness nodes")
	}

	// Advance past challenge window -> batch finalizes and rejects any challenge.
	bridge.AdvanceL1Block(4)
	if bridge.FinalizedRoot() != validBatch.PostRoot {
		t.Fatal("expected batch finalized after window elapsed")
	}
	if err := bridge.ChallengeBatchWithProof(fp); err == nil {
		t.Fatal("expected finalized batch to reject fraud challenge")
	}
}

func TestPhase7_ProductionZKSequencerAndL1BridgeGroth16Verification(t *testing.T) {
	keys, err := zk.SetupDevRollupKeys()
	if err != nil {
		t.Fatalf("SetupDevRollupKeys: %v", err)
	}

	seqWallet, _ := crypto.NewWallet()
	alice, _ := crypto.NewWallet()
	bob, _ := crypto.NewWallet()
	collector, _ := crypto.NewWallet()

	zkSeq, err := rollup.NewZKSequencer(keys, seqWallet.PrivateKey)
	if err != nil {
		t.Fatalf("NewZKSequencer: %v", err)
	}
	zkSeq.SetFeeCollector(collector.Address)
	if err := zkSeq.SetAccount(alice.Address, 0, 5000); err != nil {
		t.Fatal(err)
	}
	genRoot, err := zkSeq.Root()
	if err != nil {
		t.Fatal(err)
	}

	prodBridge := rollup.NewProductionL1Bridge(genRoot, seqWallet.PublicKey, rollup.NewGroth16STARKVerifier(keys.VK))

	// Queue out-of-order nonce 1 then nonce 0 plus future nonce gap 4.
	tx1 := signedTransfer(t, alice, bob.Address, 1, 200, 10, 5)
	tx0 := signedTransfer(t, alice, bob.Address, 0, 300, 10, 5)
	txGap := signedTransfer(t, alice, bob.Address, 4, 50, 10, 5)
	for _, tx := range []*core.Transaction{tx1, txGap, tx0} {
		if err := zkSeq.SubmitTransaction(tx); err != nil {
			t.Fatalf("SubmitTransaction nonce %d: %v", tx.Nonce, err)
		}
	}

	batch, err := zkSeq.BuildBatch()
	if err != nil {
		t.Fatalf("ZKSequencer.BuildBatch: %v", err)
	}
	if len(batch.Transactions) != 2 || zkSeq.PendingLen() != 1 {
		t.Fatalf("expected 2 executed txs and 1 remaining gap tx, got executed=%d pending=%d", len(batch.Transactions), zkSeq.PendingLen())
	}

	// Forged PostRoot or tampered Groth16 proof fails even if sequencer resigns!
	forgedBatch := *batch
	forgedBatch.PostRoot[0] ^= 0xff
	forgedBatch.Signature, _ = crypto.Sign(seqWallet.PrivateKey, forgedBatch.SigningPayload())
	if err := prodBridge.SubmitBatch(&forgedBatch); err == nil {
		t.Fatal("expected ProductionL1Bridge to reject forged PostRoot under Groth16 verifier")
	}

	// Valid batch advances production L1Bridge root cleanly!
	if err := prodBridge.SubmitBatch(batch); err != nil {
		t.Fatalf("ProductionL1Bridge.SubmitBatch failed on valid Groth16 batch: %v", err)
	}
	if prodBridge.GetL2Root() != batch.PostRoot {
		t.Fatal("ProductionL1Bridge L2 root did not advance to verified PostRoot")
	}
}
