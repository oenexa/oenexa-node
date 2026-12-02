package state

import (
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

func TestState_ApplyTransaction_CallInsufficientBalanceForValue(t *testing.T) {
	st := NewStateDB()
	var alice, contract [crypto.AddressSize]byte
	alice[0] = 0xAA
	contract[0] = 0xCC

	st.SetAccount(alice, &Account{Balance: 100000, Nonce: 1})
	st.SetAccount(contract, &Account{CodeHash: crypto.Hash256([]byte{0x1})})

	// Overflow maxCost + tx.Amount to bypass pre-check
	// maxCost = 5000 * 10 = 50000
	var amount uint64 = 0xFFFFFFFFFFFFFFFF - 50000 + 1

	tx := &core.Transaction{
		Type:     core.TxCall,
		From:     alice,
		To:       contract,
		GasLimit: 5000,
		GasPrice: 10,
		Nonce:    1,
		Amount:   amount,
	}
	_, err := ApplyTransaction(st, tx, 200000, nil, 10)
	if err == nil || err.Error() != "integer overflow in required balance" {
		t.Fatalf("expected integer overflow in required balance, got %v", err)
	}
}

func TestState_ApplyTransaction_TransferInsufficientBalanceForValue(t *testing.T) {
	st := NewStateDB()
	var alice, bob [crypto.AddressSize]byte
	alice[0] = 0xAA
	bob[0] = 0xBB

	st.SetAccount(alice, &Account{Balance: 100000, Nonce: 1})

	// maxCost = 210
	var amount uint64 = 0xFFFFFFFFFFFFFFFF - 210 + 1

	tx := &core.Transaction{
		Type:     core.TxTransfer,
		From:     alice,
		To:       bob,
		GasLimit: core.GasTransfer,
		GasPrice: 10,
		Nonce:    1,
		Amount:   amount,
	}
	_, err := ApplyTransaction(st, tx, 200000, nil, 10)
	if err == nil || err.Error() != "integer overflow in required balance" {
		t.Fatalf("expected integer overflow in required balance, got %v", err)
	}
}

func TestState_IntrinsicGas(t *testing.T) {
	if g := IntrinsicGas(&core.Transaction{Type: core.TxTransfer}); g != core.GasTransfer {
		t.Errorf("transfer gas: got %d", g)
	}
	if g := IntrinsicGas(&core.Transaction{Type: core.TxDeploy, Data: make([]byte, 10)}); g != core.GasDeploy+680 {
		t.Errorf("deploy gas: got %d", g)
	}
	if g := IntrinsicGas(&core.Transaction{Type: core.TxCall, Data: make([]byte, 10)}); g != core.GasCall+160 {
		t.Errorf("call gas: got %d", g)
	}
	if g := IntrinsicGas(&core.Transaction{Type: 99}); g != core.GasTransfer {
		t.Errorf("unknown gas: got %d", g)
	}
}

func TestState_ApplyBlock_EmptyTxs(t *testing.T) {
	st := NewStateDB()
	var valAddr [crypto.AddressSize]byte
	valAddr[0] = 0x11

	blk := &core.Block{
		Header: core.BlockHeader{
			Height:  1,
			BaseFee: 10,
		},
		Txs: nil,
	}

	res, err := ApplyBlock(st, blk, valAddr, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.GasUsed != 0 || res.FeeCollected != 0 {
		t.Errorf("expected zero gas and fees")
	}
	if res.BlockReward != core.InitialBlockReward {
		t.Errorf("expected initial block reward")
	}
	if res.TotalValidatorIncome() != core.InitialBlockReward {
		t.Errorf("expected income = reward")
	}

	// Check validator balance
	vAcct := st.GetAccount(valAddr)
	if vAcct.Balance != core.InitialBlockReward {
		t.Errorf("validator balance mismatch")
	}

	// 2. Add bad tx to block
	var alice [crypto.AddressSize]byte
	alice[0] = 0xAA
	w, _ := crypto.NewWallet()
	alice = w.Address
	st.SetAccount(alice, &Account{Balance: 1000000, Nonce: 1})

	// will fail pre-check due to nonce
	badTx := core.NewTransfer(alice, alice, w.PublicKey, 999, 0, 10)
	_ = badTx.Sign(w.PrivateKey)

	goodTx := core.NewTransfer(alice, alice, w.PublicKey, 1, 0, 10)
	_ = goodTx.Sign(w.PrivateKey)

	blk2, err := core.NewBlock(2, [32]byte{}, [32]byte{}, time.Now().UnixNano(), valAddr, []*core.Transaction{badTx, goodTx}, 0, 10, 0)
	if err != nil {
		t.Fatalf("failed to create block: %v", err)
	}
	_, err = ApplyBlock(st, blk2, valAddr, nil)
	if err == nil {
		t.Errorf("expected error from ApplyBlock due to bad tx")
	}
}

func TestState_ForEach(t *testing.T) {
	st := NewStateDB()
	var a1, a2 [crypto.AddressSize]byte
	a1[0] = 1
	a2[0] = 2
	st.SetAccount(a1, &Account{})
	st.SetAccount(a2, &Account{})
	count := 0
	st.ForEach(func(addr [crypto.AddressSize]byte, acct *Account) {
		count++
	})
	if count != 2 {
		t.Errorf("expected 2, got %d", count)
	}
}
