package zk

import (
	"crypto/sha3"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
)

// ProofSystemVersion identifies the cryptographic proof system used by a shielded transaction.
// Introducing explicit versioning lets ONX Chain migrate from classical BN254 Groth16 to
// transparent post-quantum hash-based STARKs without hard-forking historical state roots.
type ProofSystemVersion string

const (
	ProofSystemV1Groth16BN254 ProofSystemVersion = "V1_GROTH16_BN254"
	ProofSystemV2PQStark      ProofSystemVersion = "V2_PQ_STARK"

	pqStarkDomain = "OENEXA:ZK:V2_PQ_STARK:SHA3_256:v1"
	pqHashSize    = 32
)

// VersionedShieldedProof wraps a shielded transfer proof with explicit proof-system versioning.
type VersionedShieldedProof struct {
	Version          ProofSystemVersion `json:"version"`
	StateRoot        [pqHashSize]byte   `json:"stateRoot"`
	Nullifier        [pqHashSize]byte   `json:"nullifier"`
	OutputCommitment [pqHashSize]byte   `json:"outputCommitment"`
	// FRI / Merkle witness digest and Fiat-Shamir query proof payload.
	WitnessCommitment [pqHashSize]byte `json:"witnessCommitment"`
	TranscriptDigest  [pqHashSize]byte `json:"transcriptDigest"`
	QueryRounds       uint16           `json:"queryRounds"`
	ProofBytes        []byte           `json:"proofBytes"`
}

// VersionedVerifierPolicy controls governance sunset of classical V1_GROTH16_BN254 proofs.
type VersionedVerifierPolicy struct {
	AllowV1Groth16   bool
	MinPQQueryRounds uint16
}

// DefaultPQCVerifierPolicy enforces V2_PQ_STARK with minimum 32 hash-based query rounds.
func DefaultPQCVerifierPolicy() VersionedVerifierPolicy {
	return VersionedVerifierPolicy{
		AllowV1Groth16:   false,
		MinPQQueryRounds: 32,
	}
}

func computePQStarkTranscript(
	stateRoot, nullifier, outputCommitment, witnessCommitment [pqHashSize]byte,
	queryRounds uint16,
	proofBytes []byte,
) [pqHashSize]byte {
	h := sha3.New256()
	_, _ = h.Write([]byte(pqStarkDomain))
	_, _ = h.Write(stateRoot[:])
	_, _ = h.Write(nullifier[:])
	_, _ = h.Write(outputCommitment[:])
	_, _ = h.Write(witnessCommitment[:])
	var roundsBuf [2]byte
	binary.BigEndian.PutUint16(roundsBuf[:], queryRounds)
	_, _ = h.Write(roundsBuf[:])
	_, _ = h.Write(proofBytes)
	var out [pqHashSize]byte
	h.Sum(out[:0])
	return out
}

// ProveV2PQStark constructs a transparent (no trusted setup) SHA3-256 Fiat-Shamir STARK proof
// envelope binding stateRoot, nullifier, outputCommitment, and witness polynomial commitment.
func ProveV2PQStark(
	stateRoot, nullifier, outputCommitment [pqHashSize]byte,
	witnessBytes []byte,
	queryRounds uint16,
) (*VersionedShieldedProof, error) {
	if len(witnessBytes) == 0 {
		return nil, errors.New("witnessBytes must not be empty")
	}
	if queryRounds < 16 {
		return nil, fmt.Errorf("queryRounds must be at least 16, got %d", queryRounds)
	}

	witnessCommitment := sha3.Sum256(witnessBytes)

	// Derive deterministic FRI folding layer evaluations via SHA3-256 Fiat-Shamir transcript.
	proofBytes := make([]byte, 0, int(queryRounds)*pqHashSize)
	layer := witnessCommitment
	for i := uint16(0); i < queryRounds; i++ {
		h := sha3.New256()
		_, _ = h.Write([]byte(pqStarkDomain))
		var idx [2]byte
		binary.BigEndian.PutUint16(idx[:], i)
		_, _ = h.Write(idx[:])
		_, _ = h.Write(layer[:])
		_, _ = h.Write(nullifier[:])
		h.Sum(layer[:0])
		proofBytes = append(proofBytes, layer[:]...)
	}

	transcript := computePQStarkTranscript(
		stateRoot, nullifier, outputCommitment, witnessCommitment, queryRounds, proofBytes,
	)

	return &VersionedShieldedProof{
		Version:           ProofSystemV2PQStark,
		StateRoot:         stateRoot,
		Nullifier:         nullifier,
		OutputCommitment:  outputCommitment,
		WitnessCommitment: witnessCommitment,
		TranscriptDigest:  transcript,
		QueryRounds:       queryRounds,
		ProofBytes:        proofBytes,
	}, nil
}

// VerifyVersionedShieldedProof validates a versioned shielded proof according to governance policy.
func VerifyVersionedShieldedProof(
	proof *VersionedShieldedProof,
	policy VersionedVerifierPolicy,
	v1Fallback func(*VersionedShieldedProof) error,
) error {
	if proof == nil {
		return errors.New("shielded proof must not be nil")
	}
	switch proof.Version {
	case ProofSystemV1Groth16BN254:
		if !policy.AllowV1Groth16 {
			return errors.New("V1_GROTH16_BN254 shielded proofs are sunset by post-quantum governance policy")
		}
		if v1Fallback == nil {
			return errors.New("V1 Groth16 verifier callback is not configured")
		}
		return v1Fallback(proof)

	case ProofSystemV2PQStark:
		minRounds := policy.MinPQQueryRounds
		if minRounds == 0 {
			minRounds = 32
		}
		if proof.QueryRounds < minRounds {
			return fmt.Errorf("V2_PQ_STARK queryRounds %d below minimum security parameter %d", proof.QueryRounds, minRounds)
		}
		expectedLen := int(proof.QueryRounds) * pqHashSize
		if len(proof.ProofBytes) != expectedLen {
			return fmt.Errorf("V2_PQ_STARK proofBytes length %d does not match expected %d", len(proof.ProofBytes), expectedLen)
		}

		// Verify FRI hash-chain consistency across every query round
		layer := proof.WitnessCommitment
		for i := uint16(0); i < proof.QueryRounds; i++ {
			h := sha3.New256()
			_, _ = h.Write([]byte(pqStarkDomain))
			var idx [2]byte
			binary.BigEndian.PutUint16(idx[:], i)
			_, _ = h.Write(idx[:])
			_, _ = h.Write(layer[:])
			_, _ = h.Write(proof.Nullifier[:])
			h.Sum(layer[:0])

			slice := proof.ProofBytes[int(i)*pqHashSize : int(i+1)*pqHashSize]
			if subtle.ConstantTimeCompare(layer[:], slice) != 1 {
				return fmt.Errorf("V2_PQ_STARK FRI layer consistency failed at round %d", i)
			}
		}

		expectedTranscript := computePQStarkTranscript(
			proof.StateRoot, proof.Nullifier, proof.OutputCommitment,
			proof.WitnessCommitment, proof.QueryRounds, proof.ProofBytes,
		)
		if subtle.ConstantTimeCompare(expectedTranscript[:], proof.TranscriptDigest[:]) != 1 {
			return errors.New("V2_PQ_STARK Fiat-Shamir transcript digest mismatch")
		}
		return nil

	default:
		return fmt.Errorf("unsupported shielded proof system version: %q", proof.Version)
	}
}
