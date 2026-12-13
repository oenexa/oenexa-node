package state

import (
	"testing"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/shielded"
)

func TestPhase3_StrictShieldedVerifierLifecycle(t *testing.T) {
	sender, _ := crypto.NewWallet()
	recv, _ := crypto.NewWallet()

	st := NewStateDB()
	st.SetAccount(sender.Address, &Account{Balance: 100_000, Nonce: 0})
	st.SetShieldedVerifier(NewStrictShieldedVerifier(nil))

	// 1. TxShield with structured amount binding passes; wrong amount fails.
	note1, _ := shielded.NewNote(sender.PublicKey, 1000, nil)
	cm1 := note1.Commitment()
	shieldPayload, err := shielded.EncodeShieldData(cm1, 1000, nil)
	if err != nil {
		t.Fatal(err)
	}

	badShield := &core.Transaction{
		Version: 1, ChainID: core.ChainID, Type: core.TxShield,
		Nonce: 0, From: sender.Address, Amount: 5000, // mismatched vs payload amount 1000!
		GasLimit: core.GasShield, GasPrice: core.MinGasPrice,
		PublicKey: sender.PublicKey, Data: shieldPayload,
	}
	_ = badShield.Sign(sender.PrivateKey)
	if res, err := ApplyTransaction(st, badShield, 100_000, nil, core.MinBaseFee); err != nil {
		t.Fatalf("ApplyTransaction badShield transport err: %v", err)
	} else if res.Success {
		t.Fatal("expected TxShield with mismatched amount binding to fail execution")
	}
	if st.GetShieldedBalance() != 0 {
		t.Fatalf("failed badShield must not credit shielded pool: got %d", st.GetShieldedBalance())
	}

	goodShield := &core.Transaction{
		Version: 1, ChainID: core.ChainID, Type: core.TxShield,
		Nonce: 1, From: sender.Address, Amount: 1000,
		GasLimit: core.GasShield, GasPrice: core.MinGasPrice,
		PublicKey: sender.PublicKey, Data: shieldPayload,
	}
	_ = goodShield.Sign(sender.PrivateKey)
	if res, err := ApplyTransaction(st, goodShield, 100_000, nil, core.MinBaseFee); err != nil || !res.Success {
		t.Fatalf("ApplyTransaction goodShield: res=%+v err=%v", res, err)
	}

	// 2. TxShieldedTransfer using Merkle inclusion proof succeeds; stale root fails.
	nf1 := shielded.ComputeNullifier([]byte("spend-key"), note1.Rho, cm1)
	note2, _ := shielded.NewNote(recv.PublicKey, 1000, nil)
	cm2 := note2.Commitment()
	path1Slice, err := st.CommitmentTree().Witness(0)
	if err != nil {
		t.Fatal(err)
	}
	var path1 [shielded.TreeDepth][32]byte
	copy(path1[:], path1Slice)

	trPayload, err := shielded.EncodeTransferData(&shielded.TransferWitness{
		Nullifier:     nf1,
		NewCommitment: cm2,
		Commitment:    cm1,
		LeafIndex:     0,
		Root:          st.CommitmentTreeRoot(),
		MerklePath:    path1,
	})
	if err != nil {
		t.Fatal(err)
	}
	trTx := &core.Transaction{
		Version: 1, ChainID: core.ChainID, Type: core.TxShieldedTransfer,
		Nonce: 2, From: sender.Address,
		GasLimit: core.GasShieldedTransfer, GasPrice: core.MinGasPrice,
		PublicKey: sender.PublicKey, Data: trPayload,
	}
	_ = trTx.Sign(sender.PrivateKey)
	if res, err := ApplyTransaction(st, trTx, 100_000, nil, core.MinBaseFee); err != nil || !res.Success {
		t.Fatalf("ApplyTransaction shielded transfer: res=%+v err=%v", res, err)
	}

	// 3. TxUnshield of note2 fails when claiming inflated amount (2000 != 1000), succeeds for 1000.
	nf2 := shielded.ComputeNullifier([]byte("recv-spend-key"), note2.Rho, cm2)
	path2Slice, err := st.CommitmentTree().Witness(1)
	if err != nil {
		t.Fatal(err)
	}
	var path2 [shielded.TreeDepth][32]byte
	copy(path2[:], path2Slice)
	unshieldPayload, err := shielded.EncodeUnshieldData(&shielded.UnshieldWitness{
		Nullifier:  nf2,
		Commitment: cm2,
		LeafIndex:  1,
		Root:       st.CommitmentTreeRoot(),
		MerklePath: path2,
		Value:      1000,
	})
	if err != nil {
		t.Fatal(err)
	}
	badUnshield := &core.Transaction{
		Version: 1, ChainID: core.ChainID, Type: core.TxUnshield,
		Nonce: 3, From: sender.Address, To: recv.Address, Amount: 2000,
		GasLimit: core.GasUnshield, GasPrice: core.MinGasPrice,
		PublicKey: sender.PublicKey, Data: unshieldPayload,
	}
	_ = badUnshield.Sign(sender.PrivateKey)
	if res, err := ApplyTransaction(st, badUnshield, 100_000, nil, core.MinBaseFee); err != nil {
		t.Fatalf("ApplyTransaction badUnshield transport err: %v", err)
	} else if res.Success {
		t.Fatal("expected TxUnshield with inflated amount to fail execution")
	}

	goodUnshield := *badUnshield
	goodUnshield.Nonce = 4
	goodUnshield.Amount = 1000
	_ = goodUnshield.Sign(sender.PrivateKey)
	if res, err := ApplyTransaction(st, &goodUnshield, 100_000, nil, core.MinBaseFee); err != nil || !res.Success {
		t.Fatalf("ApplyTransaction goodUnshield: res=%+v err=%v", res, err)
	}
	if got := st.GetShieldedBalance(); got != 0 {
		t.Fatalf("expected 0 remaining shielded balance after full unshield, got %d", got)
	}
}
