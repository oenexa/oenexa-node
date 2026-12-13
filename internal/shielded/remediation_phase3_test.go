package shielded

import (
	"math"
	"testing"

	"github.com/oenexa/oenexa/internal/crypto"
)

func TestPhase3_TurnstileOverflowGuard(t *testing.T) {
	ts := &Turnstile{
		transparentSupply: math.MaxUint64,
		shieldedSupply:    5,
	}
	if err := ts.VerifyInvariant(4); err == nil {
		t.Fatal("expected VerifyInvariant to fail on uint64 wraparound sum")
	}
	if err := ts.Unshield(1); err == nil {
		t.Fatal("expected Unshield to reject transparentSupply overflow")
	}
}

func TestPhase3_AsymmetricPaymentProofResistsAuditorForgery(t *testing.T) {
	payer, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}
	merchant, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}
	sk := []byte("spending-key-secret")
	vk := DeriveViewingKey(sk)

	note, err := NewNote(merchant.PublicKey, 2500, []byte("inv-42"))
	if err != nil {
		t.Fatal(err)
	}
	txHash := crypto.Hash256([]byte("shielded-tx-42"))

	proof, err := CreateAsymmetricPaymentProof(note, payer.PublicKey, payer.PrivateKey, sk, txHash)
	if err != nil {
		t.Fatalf("CreateAsymmetricPaymentProof: %v", err)
	}
	if !VerifyAsymmetricPaymentProof(proof, vk, txHash, merchant.PublicKey, 2500) {
		t.Fatal("expected valid asymmetric disclosure proof to verify")
	}

	// Adversary holding ONLY vk cannot forge a proof for an inflated amount.
	forged := *proof
	forged.Value = 999999
	if VerifyAsymmetricPaymentProof(&forged, vk, txHash, merchant.PublicKey, 999999) {
		t.Fatal("auditor with viewing key forged higher payment value")
	}

	// Mutating note commitment without recomputing preimage fails cleanly.
	tamperedCm := *proof
	tamperedCm.Commitment[0] ^= 0xff
	if VerifyAsymmetricPaymentProof(&tamperedCm, vk, txHash, merchant.PublicKey, 2500) {
		t.Fatal("tampered commitment passed asymmetric verification")
	}
}

func TestPhase3_StructuredWitnessRoundtrip(t *testing.T) {
	cm := crypto.Hash256([]byte("note-cm"))
	sData, err := EncodeShieldData(cm, 500, []byte("zk-stub"))
	if err != nil {
		t.Fatalf("EncodeShieldData: %v", err)
	}
	gotCm, gotTag, zk, err := DecodeShieldData(sData)
	if err != nil || gotCm != cm || gotTag != ComputeValueBinding(cm, 500) || string(zk) != "zk-stub" {
		t.Fatalf("unexpected DecodeShieldData: cm=%x err=%v", gotCm[:4], err)
	}

	nf := crypto.Hash256([]byte("nf-1"))
	tree := NewNoteCommitmentTree()
	idx, _ := tree.Append(cm)
	pathSlice, _ := tree.Witness(idx)
	var path [TreeDepth][32]byte
	copy(path[:], pathSlice)

	uBytes, err := EncodeUnshieldData(&UnshieldWitness{
		Nullifier:  nf,
		Commitment: cm,
		LeafIndex:  idx,
		Root:       tree.Root(),
		MerklePath: path,
		Value:      500,
	})
	if err != nil {
		t.Fatalf("EncodeUnshieldData: %v", err)
	}
	uw, err := DecodeUnshieldData(uBytes)
	if err != nil || uw.Nullifier != nf || uw.Value != 500 || uw.Root != tree.Root() {
		t.Fatalf("unexpected DecodeUnshieldData: %+v err=%v", uw, err)
	}

	newCm := crypto.Hash256([]byte("note-cm-2"))
	tBytes, err := EncodeTransferData(&TransferWitness{
		Nullifier:     nf,
		NewCommitment: newCm,
		Commitment:    cm,
		LeafIndex:     idx,
		Root:          tree.Root(),
		MerklePath:    path,
	})
	if err != nil {
		t.Fatalf("EncodeTransferData: %v", err)
	}
	tw, err := DecodeTransferData(tBytes)
	if err != nil || tw.NewCommitment != newCm || tw.Commitment != cm {
		t.Fatalf("unexpected DecodeTransferData: %+v err=%v", tw, err)
	}
}
