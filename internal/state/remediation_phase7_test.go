package state

import (
	"testing"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/shielded"
	"github.com/oenexa/oenexa/internal/zk"
)

func TestPhase7_ShieldedGroth16StateTransitionLifecycle(t *testing.T) {
	keys, err := zk.SetupDevShieldedKeys()
	if err != nil {
		t.Fatalf("SetupDevShieldedKeys: %v", err)
	}

	alice, _ := crypto.NewWallet()
	bob, _ := crypto.NewWallet()
	eve, _ := crypto.NewWallet()

	st := NewStateDB()
	st.SetAccount(alice.Address, &Account{Balance: 100_000, Nonce: 0})
	st.SetShieldedVerifier(NewStrictShieldedVerifier(zk.NewShieldedZKVerifier(keys.VK)))

	aliceSK, _ := zk.SecretScalarFromBytes(alice.PrivateKey)
	aliceOwner, _ := zk.OwnerHashFromSpendingKey(aliceSK)
	bobSK, _ := zk.SecretScalarFromBytes(bob.PrivateKey)
	bobOwner, _ := zk.OwnerHashFromSpendingKey(bobSK)
	rho1, _ := zk.RandomCanonicalScalar()
	rcm1, _ := zk.RandomCanonicalScalar()

	// 1. Shield 2,000 nano-ONXC with Groth16 proof.
	cm1, sProof, err := zk.ProveShield(keys, 2000, alice.Address, core.ChainID, aliceOwner, rho1, rcm1)
	if err != nil {
		t.Fatalf("ProveShield: %v", err)
	}
	sData, err := shielded.EncodeShieldData(cm1, 2000, sProof)
	if err != nil {
		t.Fatal(err)
	}

	// Forged inflated deposit fails without mutating pool.
	badShield := &core.Transaction{
		Version: 1, ChainID: core.ChainID, Type: core.TxShield,
		Nonce: 0, From: alice.Address, Amount: 5000,
		GasLimit: core.GasShield, GasPrice: core.MinGasPrice,
		PublicKey: alice.PublicKey, Data: sData,
	}
	_ = badShield.Sign(alice.PrivateKey)
	if res, err := ApplyTransaction(st, badShield, 100_000, nil, core.MinBaseFee); err != nil {
		t.Fatalf("ApplyTransaction badShield transport err: %v", err)
	} else if res.Success {
		t.Fatal("expected forged TxShield amount to fail Groth16 verification")
	}

	goodShield := *badShield
	goodShield.Nonce = 1
	goodShield.Amount = 2000
	_ = goodShield.Sign(alice.PrivateKey)
	if res, err := ApplyTransaction(st, &goodShield, 100_000, nil, core.MinBaseFee); err != nil || !res.Success {
		t.Fatalf("ApplyTransaction goodShield failed: res=%+v err=%v", res, err)
	}
	if st.GetShieldedBalance() != 2000 {
		t.Fatalf("expected shielded balance 2000, got %d", st.GetShieldedBalance())
	}

	// 2. Private shielded transfer of 2,000 from Alice to Bob (amount hidden on-chain).
	outRho, _ := zk.RandomCanonicalScalar()
	outRcm, _ := zk.RandomCanonicalScalar()
	root1 := st.CommitmentTreeRoot()
	path1Slice, err := st.CommitmentTree().Witness(0)
	if err != nil {
		t.Fatal(err)
	}
	var path1 [shielded.TreeDepth][32]byte
	copy(path1[:], path1Slice)

	_, nf1, cm2, tProof, err := zk.ProveShieldedTransfer(
		keys, aliceSK, 2000, rho1, rcm1, bobOwner, outRho, outRcm, root1, core.ChainID,
	)
	if err != nil {
		t.Fatalf("ProveShieldedTransfer: %v", err)
	}
	tData, err := shielded.EncodeTransferData(&shielded.TransferWitness{
		Nullifier:     nf1,
		NewCommitment: cm2,
		Commitment:    cm1,
		LeafIndex:     0,
		Root:          root1,
		MerklePath:    path1,
		ZKProof:       tProof,
	})
	if err != nil {
		t.Fatal(err)
	}
	trTx := &core.Transaction{
		Version: 1, ChainID: core.ChainID, Type: core.TxShieldedTransfer,
		Nonce: 2, From: alice.Address,
		GasLimit: core.GasShieldedTransfer, GasPrice: core.MinGasPrice,
		PublicKey: alice.PublicKey, Data: tData,
	}
	_ = trTx.Sign(alice.PrivateKey)
	if res, err := ApplyTransaction(st, trTx, 100_000, nil, core.MinBaseFee); err != nil || !res.Success {
		t.Fatalf("ApplyTransaction TxShieldedTransfer failed: res=%+v err=%v", res, err)
	}

	// Replay attempt with spent nullifier fails.
	replayTr := *trTx
	replayTr.Nonce = 3
	_ = replayTr.Sign(alice.PrivateKey)
	if res, err := ApplyTransaction(st, &replayTr, 100_000, nil, core.MinBaseFee); err != nil {
		t.Fatalf("replay transport err: %v", err)
	} else if res.Success {
		t.Fatal("expected spent-nullifier replay to fail")
	}

	// 3. Unshield 2,000 to Bob succeeds; recipient hijack to Eve fails.
	root2 := st.CommitmentTreeRoot()
	path2Slice, err := st.CommitmentTree().Witness(1)
	if err != nil {
		t.Fatal(err)
	}
	var path2 [shielded.TreeDepth][32]byte
	copy(path2[:], path2Slice)

	_, nf2, uProof, err := zk.ProveUnshield(keys, bobSK, outRho, outRcm, 2000, root2, bob.Address, core.ChainID)
	if err != nil {
		t.Fatalf("ProveUnshield: %v", err)
	}
	uData, err := shielded.EncodeUnshieldData(&shielded.UnshieldWitness{
		Nullifier:  nf2,
		Commitment: cm2,
		LeafIndex:  1,
		Root:       root2,
		MerklePath: path2,
		Value:      2000,
		ZKProof:    uProof,
	})
	if err != nil {
		t.Fatal(err)
	}

	hijackUnshield := &core.Transaction{
		Version: 1, ChainID: core.ChainID, Type: core.TxUnshield,
		Nonce: 4, From: alice.Address, To: eve.Address, Amount: 2000,
		GasLimit: core.GasUnshield, GasPrice: core.MinGasPrice,
		PublicKey: alice.PublicKey, Data: uData,
	}
	_ = hijackUnshield.Sign(alice.PrivateKey)
	if res, err := ApplyTransaction(st, hijackUnshield, 100_000, nil, core.MinBaseFee); err != nil {
		t.Fatalf("hijack transport err: %v", err)
	} else if res.Success {
		t.Fatal("expected TxUnshield recipient hijack to fail Groth16 verification")
	}

	goodUnshield := *hijackUnshield
	goodUnshield.Nonce = 5
	goodUnshield.To = bob.Address
	_ = goodUnshield.Sign(alice.PrivateKey)
	if res, err := ApplyTransaction(st, &goodUnshield, 100_000, nil, core.MinBaseFee); err != nil || !res.Success {
		t.Fatalf("ApplyTransaction goodUnshield failed: res=%+v err=%v", res, err)
	}
	if st.GetShieldedBalance() != 0 || st.GetBalance(bob.Address) != 2000 {
		t.Fatalf("unexpected post-unshield state: pool=%d bob=%d", st.GetShieldedBalance(), st.GetBalance(bob.Address))
	}
}
