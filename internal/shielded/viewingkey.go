package shielded

import (
	"bytes"
	"crypto/sha3"
	"crypto/subtle"
	"encoding/binary"
	"errors"

	"github.com/oenexa/oenexa/internal/crypto"
)

// ViewingKey represents a read-only audit key that allows selective inspection of notes.
type ViewingKey [32]byte

// DeriveViewingKey creates a viewing key from a spending private key:
// vk = SHA-3-256("OENEXA_VIEWING_KEY" || spendingKey)
func DeriveViewingKey(spendingKey []byte) ViewingKey {
	h := sha3.New256()
	_, _ = h.Write([]byte("OENEXA_VIEWING_KEY"))
	_, _ = h.Write(spendingKey)
	var vk ViewingKey
	copy(vk[:], h.Sum(nil))
	return vk
}

// PaymentDisclosureProof is an exportable cryptographic proof verifying a specific shielded payment.
type PaymentDisclosureProof struct {
	TxHash      [32]byte
	Value       uint64
	RecipientPK []byte
	Commitment  [32]byte
	ProofSig    [32]byte // SHA-3-256("OENEXA_PAYMENT_PROOF" || vk || txHash || cm || value)
}

// CreatePaymentProof generates a proof that a payment was made to a recipient.
func CreatePaymentProof(note *Note, spendingKey []byte, txHash [32]byte) (*PaymentDisclosureProof, error) {
	if note == nil {
		return nil, errors.New("shielded: nil note")
	}
	if len(spendingKey) == 0 {
		return nil, errors.New("shielded: empty spending key")
	}

	vk := DeriveViewingKey(spendingKey)
	cm := note.Commitment()

	h := sha3.New256()
	_, _ = h.Write([]byte("OENEXA_PAYMENT_PROOF"))
	_, _ = h.Write(vk[:])
	_, _ = h.Write(txHash[:])
	_, _ = h.Write(cm[:])
	var b8 [8]byte
	binary.BigEndian.PutUint64(b8[:], note.Value)
	_, _ = h.Write(b8[:])
	var proofSig [32]byte
	copy(proofSig[:], h.Sum(nil))

	return &PaymentDisclosureProof{
		TxHash:      txHash,
		Value:       note.Value,
		RecipientPK: note.RecipientPK,
		Commitment:  cm,
		ProofSig:    proofSig,
	}, nil
}

// VerifyPaymentProof verifies that a payment proof matches the expected transaction, recipient, and value.
func VerifyPaymentProof(proof *PaymentDisclosureProof, vk ViewingKey, expectedTxHash [32]byte, expectedRecipientPK []byte, expectedValue uint64) bool {
	if proof == nil || len(expectedRecipientPK) == 0 || proof.Commitment == ([32]byte{}) {
		return false
	}
	if proof.TxHash != expectedTxHash || proof.Value != expectedValue {
		return false
	}
	if !bytes.Equal(proof.RecipientPK, expectedRecipientPK) {
		return false
	}

	h := sha3.New256()
	_, _ = h.Write([]byte("OENEXA_PAYMENT_PROOF"))
	_, _ = h.Write(vk[:])
	_, _ = h.Write(expectedTxHash[:])
	_, _ = h.Write(proof.Commitment[:])
	var b8 [8]byte
	binary.BigEndian.PutUint64(b8[:], expectedValue)
	_, _ = h.Write(b8[:])
	var expectedSig [32]byte
	copy(expectedSig[:], h.Sum(nil))

	return subtle.ConstantTimeCompare(proof.ProofSig[:], expectedSig[:]) == 1
}

// AsymmetricPaymentProof binds a note's SHA-3-256 commitment preimage (Rho, Rcm)
// with an ML-DSA-65 payer signature so a viewing-key holder cannot forge proofs.
type AsymmetricPaymentProof struct {
	TxHash      [32]byte
	Value       uint64
	RecipientPK []byte
	Rho         [32]byte
	Rcm         [32]byte
	Commitment  [32]byte
	SignerPK    []byte
	Signature   []byte
}

func asymmetricDisclosureDigest(txHash, cm [32]byte, vk ViewingKey, value uint64) [32]byte {
	h := sha3.New256()
	_, _ = h.Write([]byte("OENEXA_ASYMMETRIC_PAYMENT_PROOF_V1:"))
	_, _ = h.Write(txHash[:])
	_, _ = h.Write(cm[:])
	_, _ = h.Write(vk[:])
	var b8 [8]byte
	binary.BigEndian.PutUint64(b8[:], value)
	_, _ = h.Write(b8[:])
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

// CreateAsymmetricPaymentProof proves payment to an auditor without giving them forgery capability.
func CreateAsymmetricPaymentProof(note *Note, signerPubKey, signerPrivKey, spendingKey []byte, txHash [32]byte) (*AsymmetricPaymentProof, error) {
	if note == nil || len(note.RecipientPK) == 0 {
		return nil, errors.New("shielded: invalid note")
	}
	if len(spendingKey) == 0 {
		return nil, errors.New("shielded: empty spending key")
	}
	if len(signerPubKey) != crypto.PublicKeySize || len(signerPrivKey) != crypto.PrivateKeySize {
		return nil, errors.New("shielded: invalid ML-DSA-65 signer key")
	}
	cm := note.Commitment()
	vk := DeriveViewingKey(spendingKey)
	digest := asymmetricDisclosureDigest(txHash, cm, vk, note.Value)
	sig, err := crypto.Sign(signerPrivKey, digest[:])
	if err != nil {
		return nil, err
	}
	return &AsymmetricPaymentProof{
		TxHash:      txHash,
		Value:       note.Value,
		RecipientPK: append([]byte(nil), note.RecipientPK...),
		Rho:         note.Rho,
		Rcm:         note.Rcm,
		Commitment:  cm,
		SignerPK:    append([]byte(nil), signerPubKey...),
		Signature:   sig,
	}, nil
}

// VerifyAsymmetricPaymentProof verifies both the disclosed note preimage commitment
// and the payer's ML-DSA-65 signature over the viewing-key disclosure digest.
func VerifyAsymmetricPaymentProof(p *AsymmetricPaymentProof, vk ViewingKey, expectedTxHash [32]byte, expectedRecipientPK []byte, expectedValue uint64) bool {
	if p == nil || p.TxHash != expectedTxHash || p.Value != expectedValue {
		return false
	}
	if !bytes.Equal(p.RecipientPK, expectedRecipientPK) || len(p.SignerPK) != crypto.PublicKeySize {
		return false
	}
	reconstructed := Note{
		Value:       p.Value,
		RecipientPK: p.RecipientPK,
		Rho:         p.Rho,
		Rcm:         p.Rcm,
	}
	if reconstructed.Commitment() != p.Commitment {
		return false
	}
	digest := asymmetricDisclosureDigest(expectedTxHash, p.Commitment, vk, expectedValue)
	ok, err := crypto.Verify(p.SignerPK, digest[:], p.Signature)
	return err == nil && ok
}
