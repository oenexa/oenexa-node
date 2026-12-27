package consensus

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

const (
	VotePrevote   uint8 = 0x01
	VotePrecommit uint8 = 0x02

	voteDomainSeparator = "OENEXA_VOTE_V1"
)

// Vote is a signed BFT vote from a validator.
type Vote struct {
	ChainID   uint64
	Type      uint8
	Height    uint64
	Round     uint32
	BlockHash [crypto.HashSize]byte
	Voter     [crypto.AddressSize]byte
	PublicKey []byte // ML-DSA-65 public key
	Signature []byte
}

func (v *Vote) effectiveChainID() uint64 {
	if v == nil || v.ChainID == 0 {
		return core.ChainID
	}
	return v.ChainID
}

// EvidenceKey returns the deterministic deduplication key for a validator equivocation proof.
func EvidenceKey(ev core.EquivocationEvidence) string {
	return fmt.Sprintf("%s:%d:%d:%d", crypto.ToHex(ev.Voter), ev.Height, ev.Round, ev.VoteType)
}

// payload returns the domain-separated canonical bytes that are signed.
func (v *Vote) payload() []byte {
	buf := make([]byte, 0, len(voteDomainSeparator)+8+1+8+4+crypto.HashSize+crypto.AddressSize)
	buf = append(buf, []byte(voteDomainSeparator)...)
	b8 := make([]byte, 8)
	binary.BigEndian.PutUint64(b8, v.effectiveChainID())
	buf = append(buf, b8...)
	buf = append(buf, v.Type)
	binary.BigEndian.PutUint64(b8, v.Height)
	buf = append(buf, b8...)
	b4 := make([]byte, 4)
	binary.BigEndian.PutUint32(b4, v.Round)
	buf = append(buf, b4...)
	buf = append(buf, v.BlockHash[:]...)
	buf = append(buf, v.Voter[:]...)
	return buf
}

// Sign signs the vote with the given ML-DSA-65 private key bytes.
func (v *Vote) Sign(privKeyBytes []byte) error {
	sig, err := crypto.Sign(privKeyBytes, v.payload())
	if err != nil {
		return err
	}
	v.Signature = sig
	return nil
}

// VerifyForChain checks the vote's ChainID, type, key binding, and ML-DSA-65 signature.
func (v *Vote) VerifyForChain(expectedChainID uint64) error {
	if v == nil {
		return errors.New("nil vote")
	}
	if expectedChainID == 0 {
		expectedChainID = core.ChainID
	}
	if v.effectiveChainID() != expectedChainID {
		return fmt.Errorf("vote chain id mismatch: got %d, want %d", v.effectiveChainID(), expectedChainID)
	}
	return v.Verify()
}

// Verify checks the vote's ML-DSA-65 signature and type validity.
func (v *Vote) Verify() error {
	if v == nil {
		return errors.New("nil vote")
	}
	if v.Type != VotePrevote && v.Type != VotePrecommit {
		return errors.New("invalid vote type")
	}
	if len(v.PublicKey) != crypto.PublicKeySize {
		return errors.New("invalid public key size in a vote")
	}
	if len(v.Signature) != crypto.SignatureSize {
		return errors.New("invalid signature size in a vote")
	}
	derivedAddr := crypto.DeriveAddress(v.PublicKey)
	if derivedAddr != v.Voter {
		return errors.New("vote public key does not match voter address")
	}
	ok, err := crypto.Verify(v.PublicKey, v.payload(), v.Signature)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("invalid vote signature")
	}
	return nil
}
