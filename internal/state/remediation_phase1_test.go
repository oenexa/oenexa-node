package state

import (
	"sync"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

func TestPhase1_ApplyBlockRollbackAndConcurrentApplySafety(t *testing.T) {
	st := stateWithBalance(addrA, 1_000_000*core.OneONXC)
	validTx0 := makeTx(core.TxTransfer, addrA, addrB, 0, 50*core.OneONXC, core.GasTransfer, core.MinGasPrice, nil)
	badTx1 := makeTx(core.TxTransfer, addrA, addrB, 99, 50*core.OneONXC, core.GasTransfer, core.MinGasPrice, nil)

	blk := &core.Block{
		Header: core.BlockHeader{Height: 1, BaseFee: core.MinBaseFee},
		Txs:    []*core.Transaction{validTx0, badTx1},
	}

	if _, err := ApplyBlock(st, blk, addrB, nil); err == nil {
		t.Fatal("expected ApplyBlock error on nonce mismatch tx1")
	}
	// Transaction 0 must NOT leave partial balance or nonce mutations in caller's state DB.
	if st.GetAccount(addrA).Nonce != 0 || st.GetBalance(addrB) != 0 {
		t.Fatalf("ApplyBlock leaked partial mutation: addrA.Nonce=%d addrB.Balance=%d",
			st.GetAccount(addrA).Nonce, st.GetBalance(addrB))
	}

	// Deploy intrinsic bytecode gas must NOT be refunded.
	bytecode := make([]byte, 200)
	copy(bytecode, []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00})
	deployTx := makeTx(core.TxDeploy, addrA, [crypto.AddressSize]byte{}, 0, 0, core.GasDeploy+uint64(len(bytecode))*68+1000, core.MinGasPrice, bytecode)
	res, err := ApplyTransaction(st, deployTx, core.BlockGasLimit, nil, core.MinBaseFee)
	if err != nil {
		t.Fatalf("ApplyTransaction TxDeploy: %v", err)
	}
	wantIntrinsic := core.GasDeploy + uint64(len(bytecode))*68
	if res.GasUsed != wantIntrinsic {
		t.Fatalf("TxDeploy GasUsed = %d, want intrinsic %d", res.GasUsed, wantIntrinsic)
	}

	// Concurrent A.Apply(B) & B.Apply(A) must not deadlock and must sync shieldedVerifier cleanly.
	dbA := NewStateDB()
	dbB := NewStateDB()
	dbA.SetShieldedVerifier(func(_ *DB, _ *core.Transaction) error { return nil })

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); dbA.Apply(dbB) }()
	go func() { defer wg.Done(); dbB.Apply(dbA) }()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("concurrent StateDB.Apply deadlocked (AB-BA lock inversion)")
	}

	// Applying a verifier-less snapshot onto a verifier-enabled DB deterministically resets it.
	dbC := NewStateDB()
	dbC.SetShieldedVerifier(func(_ *DB, _ *core.Transaction) error { return nil })
	emptySnap := NewStateDB()
	dbC.Apply(emptySnap)
	if dbC.shieldedVerifier != nil {
		t.Fatal("expected dbC.shieldedVerifier to reset when applying snapshot without verifier")
	}
}
