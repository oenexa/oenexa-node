package rollup_test

import (
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/rollup"
	"github.com/oenexa/oenexa/internal/state"
)

func TestRollup_RejectsForgedTxAndEmptyRootAdvance(t *testing.T) {
	w1, _ := crypto.NewWallet()
	w2, _ := crypto.NewWallet()
	st := state.NewStateDB()
	st.SetAccount(w1.Address, &state.Account{Balance: 1000})
	genRoot := st.CommitRoot()

	seq := rollup.NewSequencer()
	seq.SetLastRoot(genRoot)
	seq.GetL2State().SetAccount(w1.Address, &state.Account{Balance: 1000})

	// Wrong non-zero ChainID must be rejected by sequencer.
	badChainTx := core.NewTransfer(w1.Address, w2.Address, w1.PublicKey, 0, 10, core.InitialBaseFee)
	badChainTx.ChainID = 999999
	_ = badChainTx.Sign(w1.PrivateKey)
	if err := seq.SubmitTransaction(badChainTx); err == nil {
		t.Fatal("expected sequencer to reject wrong non-zero ChainID")
	}

	// Production bridge requires an authorized sequencer pubkey and an audited STARK verifier.
	prodBridge := rollup.NewProductionL1Bridge(genRoot, w1.PublicKey, nil)
	if err := prodBridge.SubmitBatch(&rollup.Batch{BatchID: 1, PreRoot: genRoot, PostRoot: crypto.Hash256([]byte("forged"))}); err == nil {
		t.Fatal("expected production L1Bridge without audited STARK verifier to fail closed")
	}

	// Standard bridge must also reject a batch whose tx signature is invalid even if proof commitment matches.
	bridge := rollup.NewL1Bridge(genRoot)
	forgedTx := core.NewTransfer(w1.Address, w2.Address, w1.PublicKey, 0, 100, core.InitialBaseFee)
	forgedTx.Timestamp = time.Now().Unix()
	// Leave forgedTx unsigned!
	fakeBatch := &rollup.Batch{
		BatchID:      1,
		PreRoot:      genRoot,
		PostRoot:     crypto.Hash256([]byte("stolen-root")),
		Transactions: []*core.Transaction{forgedTx},
	}
	fakeBatch.ZkStarkProof = rollup.ComputeDevBatchProof(fakeBatch.PreRoot, fakeBatch.PostRoot, fakeBatch.Transactions)
	if err := bridge.SubmitBatch(fakeBatch); err == nil {
		t.Fatal("expected L1Bridge to reject batch containing unsigned transaction")
	}
}
