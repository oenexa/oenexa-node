package state

import (
	"testing"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

func TestTransition_IntrinsicGas_Shielded(t *testing.T) {
	txShield := &core.Transaction{Type: core.TxShield}
	if IntrinsicGas(txShield) != core.GasShield {
		t.Errorf("IntrinsicGas(TxShield): want %d, got %d", core.GasShield, IntrinsicGas(txShield))
	}

	txUnshield := &core.Transaction{Type: core.TxUnshield}
	if IntrinsicGas(txUnshield) != core.GasUnshield {
		t.Errorf("IntrinsicGas(TxUnshield): want %d, got %d", core.GasUnshield, IntrinsicGas(txUnshield))
	}

	txShieldedTransfer := &core.Transaction{Type: core.TxShieldedTransfer}
	if IntrinsicGas(txShieldedTransfer) != core.GasShieldedTransfer {
		t.Errorf("IntrinsicGas(TxShieldedTransfer): want %d, got %d", core.GasShieldedTransfer, IntrinsicGas(txShieldedTransfer))
	}
}

func TestApplyBlock_ShieldedTransactions(t *testing.T) {
	st := NewStateDB()
	st.SetShieldedVerifier(func(_ *DB, _ *core.Transaction) error { return nil })
	validatorAddr := makeAddr(90)
	senderAddr := makeAddr(91)
	recipientAddr := makeAddr(92)
	st.SetAccount(senderAddr, &Account{Balance: 100_000, Nonce: 0})

	var cm [32]byte
	cm[0] = 0x88
	dummyPK := make([]byte, crypto.PublicKeySize)
	tx1 := core.NewShield(senderAddr, dummyPK, 0, 10_000, 1, cm, nil)
	tx1.GasLimit = core.GasShield + 1000

	var nf [32]byte
	nf[0] = 0x99
	tx2 := core.NewUnshield(recipientAddr, dummyPK, 1, 4000, 1, nf, nil)
	tx2.From = senderAddr
	tx2.GasLimit = core.GasUnshield + 1000

	blk := &core.Block{
		Header: core.BlockHeader{Height: 1, BaseFee: 1},
		Txs:    []*core.Transaction{tx1, tx2},
	}

	res, err := ApplyBlock(st, blk, validatorAddr, nil)
	if err != nil {
		t.Fatalf("ApplyBlock failed: %v", err)
	}
	if res.ShieldedBalance != 6000 {
		t.Fatalf("expected 6000 shielded balance in block result, got %d", res.ShieldedBalance)
	}
	if st.GetShieldedBalance() != 6000 {
		t.Fatalf("expected 6000 shielded balance in state, got %d", st.GetShieldedBalance())
	}
	if st.GetBalance(recipientAddr) != 4000 {
		t.Fatalf("expected 4000 recipient balance, got %d", st.GetBalance(recipientAddr))
	}
}
