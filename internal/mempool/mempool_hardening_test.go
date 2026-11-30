package mempool

import (
	"testing"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/state"
)

func TestMempool_NilSafety(t *testing.T) {
	var nilMP *Mempool
	tx := signedTx(t, walletA, walletB.Address, 0, core.MinGasPrice)

	if err := nilMP.Add(tx); err == nil {
		t.Fatal("expected error adding to nil mempool")
	}
	if len(nilMP.Pending(10)) != 0 {
		t.Fatal("expected empty pending from nil mempool")
	}
	if len(nilMP.PendingForBlock(nil, core.MinGasPrice, 10)) != 0 {
		t.Fatal("expected empty PendingForBlock from nil mempool")
	}
	if nilMP.Size() != 0 || nilMP.Len() != 0 || nilMP.Bytes() != 0 {
		t.Fatal("expected 0 stats from nil mempool")
	}
	nilMP.Remove(tx.Hash)
	nilMP.PurgeCommitted([]*core.Transaction{nil, tx})

	mp := New(10)
	if err := mp.Add(nil); err == nil {
		t.Fatal("expected error adding nil tx")
	}
	mp.PurgeCommitted([]*core.Transaction{nil})
}

func TestMempool_ByteLimitAndEviction(t *testing.T) {
	// Cap total mempool memory at 100 KiB regardless of transaction count limit.
	mp := NewWithConfig(Config{
		MaxSize:        100,
		MaxBytes:       100 * 1024,
		MaxSenderQueue: 100,
	})

	// Add two 35 KiB txs at low gas price (~70-80 KiB used).
	tx1 := signedTx(t, walletA, walletB.Address, 0, core.MinGasPrice)
	tx1.Data = make([]byte, 35*1024)
	_ = tx1.Sign(walletA.PrivateKey)
	if err := mp.Add(tx1); err != nil {
		t.Fatalf("add tx1: %v", err)
	}

	tx2 := signedTx(t, walletA, walletB.Address, 1, core.MinGasPrice*2)
	tx2.Data = make([]byte, 35*1024)
	_ = tx2.Sign(walletA.PrivateKey)
	if err := mp.Add(tx2); err != nil {
		t.Fatalf("add tx2: %v", err)
	}

	// Lower-fee 45 KiB tx must be rejected without evicting higher/existing pool beyond cap.
	txLowBig := signedTx(t, walletB, walletA.Address, 0, core.MinGasPrice)
	txLowBig.Data = make([]byte, 45*1024)
	_ = txLowBig.Sign(walletB.PrivateKey)
	if err := mp.Add(txLowBig); err == nil {
		t.Fatal("expected low-fee large tx exceeding byte limit to be rejected")
	}
	if _, ok := mp.Get(tx1.Hash); !ok {
		t.Fatal("tx1 should still be in mempool after rejected txLowBig")
	}

	// Higher-fee 45 KiB tx must evict tx1 (and if needed tx2) to respect MaxBytes.
	txHighBig := signedTx(t, walletB, walletA.Address, 1, core.MinGasPrice*10)
	txHighBig.Data = make([]byte, 45*1024)
	_ = txHighBig.Sign(walletB.PrivateKey)
	if err := mp.Add(txHighBig); err != nil {
		t.Fatalf("expected high-fee large tx to evict lower-fee txs: %v", err)
	}
	if mp.Bytes() > 100*1024 {
		t.Fatalf("mempool byte limit exceeded: %d > %d", mp.Bytes(), 100*1024)
	}
	if _, ok := mp.Get(txHighBig.Hash); !ok {
		t.Fatal("expected txHighBig in mempool")
	}
	if _, ok := mp.Get(tx1.Hash); ok {
		t.Fatal("expected lowest-fee tx1 to have been evicted")
	}
}

func TestMempool_SenderQueueCheckedBeforeEviction(t *testing.T) {
	mp := NewWithConfig(Config{
		MaxSize:        3,
		MaxBytes:       DefaultMaxMempoolBytes,
		MaxSenderQueue: 2,
	})

	a0 := signedTx(t, walletA, walletB.Address, 0, core.MinGasPrice*5)
	a1 := signedTx(t, walletA, walletB.Address, 1, core.MinGasPrice*5)
	b0 := signedTx(t, walletB, walletA.Address, 0, core.MinGasPrice)

	if err := mp.Add(a0); err != nil {
		t.Fatal(err)
	}
	if err := mp.Add(a1); err != nil {
		t.Fatal(err)
	}
	if err := mp.Add(b0); err != nil {
		t.Fatal(err)
	}

	// Alice exceeds MaxSenderQueue with a huge fee; Bob's honest tx must NOT be evicted!
	a2 := signedTx(t, walletA, walletB.Address, 2, core.MinGasPrice*100)
	if err := mp.Add(a2); err == nil {
		t.Fatal("expected sender queue full error")
	}
	if _, ok := mp.Get(b0.Hash); !ok {
		t.Fatal("honest peer tx b0 was wrongly evicted before sender queue check")
	}
}

func TestMempool_ReplaceByFeeAndDuplicateNonce(t *testing.T) {
	mp := New(10)

	orig := signedTx(t, walletA, walletB.Address, 0, 100)
	if err := mp.Add(orig); err != nil {
		t.Fatal(err)
	}

	// Same nonce with insufficient bump (+5%, below 10%) must be rejected.
	underpriced := signedTx(t, walletA, walletB.Address, 0, 105)
	if err := mp.Add(underpriced); err == nil {
		t.Fatal("expected replacement underpriced error")
	}

	// Same nonce with >= 10% bump (110) must replace orig atomically.
	rbf := signedTx(t, walletA, walletB.Address, 0, 110)
	if err := mp.Add(rbf); err != nil {
		t.Fatalf("expected valid RBF replacement to succeed: %v", err)
	}
	if mp.Size() != 1 {
		t.Fatalf("expected size 1 after RBF replacement, got %d", mp.Size())
	}
	if _, ok := mp.Get(orig.Hash); ok {
		t.Fatal("replaced tx should be removed")
	}
	if _, ok := mp.Get(rbf.Hash); !ok {
		t.Fatal("replacement tx should be present")
	}
}

func TestMempool_PendingForBlock_NonceOrderAndStateValidation(t *testing.T) {
	wCharlie, _ := crypto.NewWallet()
	st := state.NewStateDB()
	st.SetAccount(walletA.Address, &state.Account{Balance: 100_000, Nonce: 0})
	st.SetAccount(walletB.Address, &state.Account{Balance: 500, Nonce: 0})
	st.SetAccount(wCharlie.Address, &state.Account{Balance: 100_000, Nonce: 0})
	_ = st.CommitRoot()

	mp := New(50)

	// Alice sequential nonces 0 (low fee), 1 (high fee), 2 (higher fee), plus gap nonce 4.
	a0 := signedTx(t, walletA, walletB.Address, 0, 10)
	a1 := signedTx(t, walletA, walletB.Address, 1, 100)
	a2 := signedTx(t, walletA, walletB.Address, 2, 200)
	a4 := signedTx(t, walletA, walletB.Address, 4, 300) // gapped (missing 3)

	// Bob unaffordable tx (Amount=5000 > Balance=500) despite high gas price.
	b0 := core.NewTransfer(walletB.Address, walletA.Address, walletB.PublicKey, 0, 5000, 500)
	_ = b0.Sign(walletB.PrivateKey)

	// Charlie below baseFee (=10).
	c0 := signedTx(t, wCharlie, walletA.Address, 0, 9)

	for _, tx := range []*core.Transaction{a4, a2, a1, a0, b0, c0} {
		if err := mp.Add(tx); err != nil {
			t.Fatalf("Add(%d): %v", tx.Nonce, err)
		}
	}

	if err := ValidateTxState(c0, st, 10); err == nil {
		t.Fatal("expected ValidateTxState to reject below-baseFee tx")
	}
	if err := ValidateTxState(b0, st, 10); err == nil {
		t.Fatal("expected ValidateTxState to reject insufficient balance tx")
	}

	selected := mp.PendingForBlock(st, 10, 10)
	if len(selected) != 3 {
		t.Fatalf("expected 3 executable txs [a0, a1, a2], got %d", len(selected))
	}
	for i, tx := range selected {
		if tx.From != walletA.Address || tx.Nonce != uint64(i) {
			t.Fatalf("selected[%d] mismatch: from=%x nonce=%d", i, tx.From[:4], tx.Nonce)
		}
	}
}
