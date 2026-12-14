package rollup_test

import (
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/rollup"
	"github.com/oenexa/oenexa/internal/state"
)

func signedTransfer(t *testing.T, w *crypto.Wallet, to [crypto.AddressSize]byte, nonce, amount, gasLimit, gasPrice uint64) *core.Transaction {
	t.Helper()
	tx := &core.Transaction{
		Version: core.ProtocolVersion, ChainID: core.ChainID, Type: core.TxTransfer,
		Nonce: nonce, From: w.Address, To: to,
		Amount: amount, GasLimit: gasLimit, GasPrice: gasPrice,
		Timestamp: time.Now().UnixNano(), PublicKey: w.PublicKey,
	}
	if err := tx.Sign(w.PrivateKey); err != nil {
		t.Fatal(err)
	}
	return tx
}

func TestPhase3_RollupGasSettlementStrictNonceAndQueuePreserve(t *testing.T) {
	w1, _ := crypto.NewWallet()
	w2, _ := crypto.NewWallet()
	collector, _ := crypto.NewWallet()

	seq := rollup.NewSequencer()
	seq.SetFeeCollector(collector.Address)
	st := seq.GetL2State()
	st.SetAccount(w1.Address, &state.Account{Balance: 1000, Nonce: 0})
	genRoot := st.CommitRoot()
	seq.SetLastRoot(genRoot)

	// Out-of-order nonce 1 followed by nonce 0: both execute sequentially and settle gas fees!
	// Cost per tx: Amount=100 + GasLimit(10)*GasPrice(5) = 150.
	tx1 := signedTransfer(t, w1, w2.Address, 1, 100, 10, 5)
	tx0 := signedTransfer(t, w1, w2.Address, 0, 100, 10, 5)
	// Nonce skip (nonce 5) must stay queued and NOT execute prematurely!
	txGap := signedTransfer(t, w1, w2.Address, 5, 50, 10, 5)

	for _, tx := range []*core.Transaction{tx1, txGap, tx0} {
		if err := seq.SubmitTransaction(tx); err != nil {
			t.Fatalf("SubmitTransaction nonce %d: %v", tx.Nonce, err)
		}
	}

	batch, err := seq.BuildBatch()
	if err != nil {
		t.Fatalf("BuildBatch: %v", err)
	}
	if len(batch.Transactions) != 2 || batch.Transactions[0].Nonce != 0 || batch.Transactions[1].Nonce != 1 {
		t.Fatalf("expected [nonce0, nonce1], got %d txs", len(batch.Transactions))
	}
	// Verify gas fees (2 * 50 = 100) + transfers (200) were deducted from w1 and credited to collector.
	if bal := st.GetBalance(w1.Address); bal != 700 {
		t.Fatalf("expected w1 balance 700 after gas deduction, got %d", bal)
	}
	if cBal := st.GetBalance(collector.Address); cBal != 100 {
		t.Fatalf("expected fee collector balance 100, got %d", cBal)
	}
	// Verify waiting future nonce txGap was preserved in sequencer queue rather than dropped!
	if seq.PendingLen() != 1 {
		t.Fatalf("expected gapped tx preserved in mempool (PendingLen=1), got %d", seq.PendingLen())
	}
}

func TestPhase3_BridgeForcedInclusionAndChallengeWindow(t *testing.T) {
	w1, _ := crypto.NewWallet()
	w2, _ := crypto.NewWallet()

	seq := rollup.NewSequencer()
	st := seq.GetL2State()
	st.SetAccount(w1.Address, &state.Account{Balance: 5000, Nonce: 0})
	genRoot := st.CommitRoot()
	seq.SetLastRoot(genRoot)

	bridge := rollup.NewL1Bridge(genRoot)
	bridge.SetForcedInclusionWindow(2)
	bridge.SetChallengeWindow(4)

	forcedTx := signedTransfer(t, w1, w2.Address, 0, 100, 0, 0)
	if err := bridge.ForceTransaction(forcedTx); err != nil {
		t.Fatalf("ForceTransaction: %v", err)
	}
	bridge.AdvanceL1Block(2) // forcedTx is now overdue!

	// Build a censoring batch containing only a non-forced tx from w2? Wait w1 nonce 0 is forced; use another user.
	w3, _ := crypto.NewWallet()
	st.SetAccount(w3.Address, &state.Account{Balance: 1000, Nonce: 0})
	otherTx := signedTransfer(t, w3, w2.Address, 0, 50, 0, 0)
	_ = seq.SubmitTransaction(otherTx)
	censorBatch, err := seq.BuildBatch()
	if err != nil {
		t.Fatal(err)
	}
	if err := bridge.SubmitBatch(censorBatch); err == nil {
		t.Fatal("expected bridge to block censoring batch omitting overdue forced transaction")
	}

	// Now include forcedTx -> bridge accepts and clears forced queue!
	_ = seq.SubmitTransaction(forcedTx)
	goodBatch, err := seq.BuildBatch()
	if err != nil {
		t.Fatal(err)
	}
	goodBatch.BatchID = 1
	goodBatch.PreRoot = genRoot
	goodBatch.ZkStarkProof = rollup.ComputeDevBatchProof(goodBatch.PreRoot, goodBatch.PostRoot, goodBatch.Transactions)
	if err := bridge.SubmitBatch(goodBatch); err != nil {
		t.Fatalf("expected bridge to accept batch including forced tx: %v", err)
	}
	if bridge.ForcedQueueLen() != 0 {
		t.Fatalf("expected forced queue cleared, got %d", bridge.ForcedQueueLen())
	}

	// Take pre-state snapshot before executing fraudulent batch 2.
	preFraudSnap := st.Snapshot()

	// Within challenge window, valid batch 1 stays unfinalized and rejects unverified string challenges.
	if bridge.FinalizedRoot() != genRoot {
		t.Fatal("batch should not be finalized before challenge window elapses")
	}
	if err := bridge.ChallengeBatch(1, "invalid state witness"); err == nil {
		t.Fatal("expected unverified string-only ChallengeBatch to fail closed")
	}
	if bridge.GetL2Root() != goodBatch.PostRoot {
		t.Fatal("unverified ChallengeBatch must not revert valid L2 root")
	}

	// Valid batch 1 finalizes cleanly once challenge window passes, while fraudulent batch 2 is rolled back via FraudProof.
	w4, _ := crypto.NewWallet()
	fraudTx := signedTransfer(t, w3, w4.Address, 0, 50, 0, 0)
	badBatch := &rollup.Batch{
		BatchID:      2,
		PreRoot:      goodBatch.PostRoot,
		PostRoot:     crypto.Hash256([]byte("forged-post-root")),
		Transactions: []*core.Transaction{fraudTx},
	}
	badBatch.ZkStarkProof = rollup.ComputeDevBatchProof(badBatch.PreRoot, badBatch.PostRoot, badBatch.Transactions)
	if err := bridge.SubmitBatch(badBatch); err != nil {
		t.Fatalf("SubmitBatch badBatch: %v", err)
	}
	fp, err := rollup.BuildFraudProof(badBatch, preFraudSnap, "post-state root mismatch")
	if err != nil {
		t.Fatalf("BuildFraudProof: %v", err)
	}
	if err := bridge.ChallengeBatchWithProof(fp); err != nil {
		t.Fatalf("ChallengeBatchWithProof: %v", err)
	}
	if bridge.GetL2Root() != goodBatch.PostRoot {
		t.Fatal("verified fraud challenge did not revert L2 root back to batch 1 post-root")
	}
}
