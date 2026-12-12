package mempool

import (
	"math"
	"testing"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/state"
)

func TestPhase2_CumulativePendingSpendAndRBFExclusion(t *testing.T) {
	sender, _ := crypto.NewWallet()
	recv, _ := crypto.NewWallet()

	st := state.NewStateDB()
	st.SetAccount(sender.Address, &state.Account{Balance: 100, Nonce: 0})
	_ = st.CommitRoot()

	mp := New(50)

	// GasTransfer=21: tx0 requires 21*1 + Amount(40) = 61 <= 100.
	tx0 := core.NewTransfer(sender.Address, recv.Address, sender.PublicKey, 0, 40, 1)
	_ = tx0.Sign(sender.PrivateKey)
	if err := mp.ValidateTxStateForPool(tx0, st, 1); err != nil {
		t.Fatalf("ValidateTxStateForPool tx0: %v", err)
	}
	if err := mp.Add(tx0); err != nil {
		t.Fatalf("Add tx0: %v", err)
	}

	// tx1 alone requires 21*1 + 25 = 46 <= 100, but cumulatively 61 + 46 = 107 > 100.
	tx1TooMuch := core.NewTransfer(sender.Address, recv.Address, sender.PublicKey, 1, 25, 1)
	_ = tx1TooMuch.Sign(sender.PrivateKey)
	if err := mp.ValidateTxStateForPool(tx1TooMuch, st, 1); err == nil {
		t.Fatal("expected cumulative pending spend to reject overdraft tx1")
	}

	// tx1 requiring 21 + 18 = 39 fits cleanly (61 + 39 = 100).
	tx1OK := core.NewTransfer(sender.Address, recv.Address, sender.PublicKey, 1, 18, 1)
	_ = tx1OK.Sign(sender.PrivateKey)
	if err := mp.ValidateTxStateForPool(tx1OK, st, 1); err != nil {
		t.Fatalf("ValidateTxStateForPool tx1OK: %v", err)
	}
	if err := mp.Add(tx1OK); err != nil {
		t.Fatalf("Add tx1OK: %v", err)
	}

	spend, err := mp.PendingSpend(sender.Address)
	if err != nil || spend != 100 {
		t.Fatalf("PendingSpend = (%d, %v), want (100, nil)", spend, err)
	}

	// Same-nonce RBF replacement for nonce 0 excludes old nonce 0 (61),
	// so raising GasPrice=2 (cost 42) with Amount=15 (total 57 + 39 = 96 <= 100) succeeds.
	tx0RBF := core.NewTransfer(sender.Address, recv.Address, sender.PublicKey, 0, 15, 2)
	_ = tx0RBF.Sign(sender.PrivateKey)
	if err := mp.ValidateTxStateForPool(tx0RBF, st, 1); err != nil {
		t.Fatalf("expected valid RBF replacement excluding old nonce spend: %v", err)
	}
}

func TestPhase2_ZeroHashFastDedupAndMaxUint64RBFNoOverflow(t *testing.T) {
	sender, _ := crypto.NewWallet()
	recv, _ := crypto.NewWallet()
	mp := New(10)

	// Use max valid gas price for GasTransfer (no GasLimit*GasPrice overflow).
	tx := core.NewTransfer(sender.Address, recv.Address, sender.PublicKey, 0, 100, core.MinGasPrice)
	_ = tx.Sign(sender.PrivateKey)
	if err := mp.Add(tx); err != nil {
		t.Fatalf("Add initial tx: %v", err)
	}

	// Resubmitting an unhashed copy (Hash == zero) must hit fast duplicate check.
	dup := *tx
	dup.Hash = [crypto.HashSize]byte{}
	if err := mp.Add(&dup); err == nil {
		t.Fatal("expected duplicate detection even with zero tx.Hash")
	}

	// minRBFGasPrice must never wrap when old price approaches or equals math.MaxUint64.
	minP, ok := minRBFGasPrice(math.MaxUint64 - 5)
	if !ok || minP != math.MaxUint64 {
		t.Fatalf("minRBFGasPrice near MaxUint64 = (%d, %v), want (MaxUint64, true)", minP, ok)
	}
	if _, ok := minRBFGasPrice(math.MaxUint64); ok {
		t.Fatal("expected minRBFGasPrice(MaxUint64) to report replacement impossible")
	}

	// Inject a direct MaxUint64 price entry to verify Add rejects replacement cleanly without wrap.
	maxTx := &core.Transaction{
		Version:  1,
		ChainID:  core.ChainID,
		Type:     core.TxTransfer,
		Nonce:    1,
		From:     sender.Address,
		To:       recv.Address,
		GasLimit: core.GasTransfer,
		GasPrice: math.MaxUint64,
		Hash:     crypto.Hash256([]byte("max-fee-entry")),
	}
	mp.mu.Lock()
	mp.insertEntryLocked(&poolEntry{tx: maxTx, size: txMemoryBytes(maxTx)})
	mp.mu.Unlock()

	rbfDup := core.NewTransfer(sender.Address, recv.Address, sender.PublicKey, 1, 100, math.MaxUint64)
	_ = rbfDup.Sign(sender.PrivateKey)
	if err := mp.Add(rbfDup); err == nil {
		t.Fatal("expected rejection when replacing MaxUint64 gas price tx")
	}
}
