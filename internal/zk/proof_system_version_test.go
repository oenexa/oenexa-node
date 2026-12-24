package zk

import (
	"crypto/sha3"
	"testing"
)

func TestVersionedShieldedProof_GivenV2PQStark_WhenProvedAndVerified_ThenSucceedsAndRejectsTampering(t *testing.T) {
	// Given
	root := sha3.Sum256([]byte("smt-root-1000"))
	nullifier := sha3.Sum256([]byte("nullifier-secret-1"))
	commitment := sha3.Sum256([]byte("note-commitment-1"))
	witness := []byte("shielded-transfer-witness-amount-1000-blinding-xyz")
	policy := DefaultPQCVerifierPolicy()

	// When: generate transparent V2_PQ_STARK proof and verify
	proof, err := ProveV2PQStark(root, nullifier, commitment, witness, 32)
	if err != nil {
		t.Fatalf("ProveV2PQStark failed: %v", err)
	}
	if err := VerifyVersionedShieldedProof(proof, policy, nil); err != nil {
		t.Fatalf("Expected valid V2_PQ_STARK proof to verify, got: %v", err)
	}

	// Then: tampering nullifier or proof bytes fails closed
	tamperedNullifier := *proof
	tamperedNullifier.Nullifier[0] ^= 0xFF
	if err := VerifyVersionedShieldedProof(&tamperedNullifier, policy, nil); err == nil {
		t.Fatal("Expected tampered nullifier to fail verification")
	}

	tamperedBytes := *proof
	tamperedBytes.ProofBytes = append([]byte(nil), proof.ProofBytes...)
	tamperedBytes.ProofBytes[10] ^= 0x01
	if err := VerifyVersionedShieldedProof(&tamperedBytes, policy, nil); err == nil {
		t.Fatal("Expected tampered FRI proof bytes to fail verification")
	}

	// V1_GROTH16_BN254 must be rejected when governance sunset disables V1
	v1Proof := &VersionedShieldedProof{Version: ProofSystemV1Groth16BN254}
	if err := VerifyVersionedShieldedProof(v1Proof, policy, func(*VersionedShieldedProof) error { return nil }); err == nil {
		t.Fatal("Expected V1_GROTH16_BN254 to be blocked under PQC-only policy")
	}

	// V1_GROTH16_BN254 allowed during transition window when explicitly enabled
	transitionPolicy := VersionedVerifierPolicy{AllowV1Groth16: true, MinPQQueryRounds: 32}
	if err := VerifyVersionedShieldedProof(v1Proof, transitionPolicy, func(*VersionedShieldedProof) error { return nil }); err != nil {
		t.Fatalf("Expected V1 proof to delegate during transition window, got: %v", err)
	}
}
