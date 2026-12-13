package shielded

import (
	"bytes"
	"crypto/sha3"
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	proofMagic = "ONXZK1"
	// MaxExternalZKProofBytes caps external SNARK/STARK proof blobs inside shielded transactions.
	MaxExternalZKProofBytes = 64 * 1024

	// UnshieldProofOffset marks the start of structured proof metadata after the 32-byte nullifier.
	UnshieldProofOffset = 32
	// TransferProofOffset marks the start of structured proof metadata after (nf || newCm).
	TransferProofOffset = 64
)

// UnshieldWitness proves note membership in CommitmentTreeRoot without revealing the note preimage.
type UnshieldWitness struct {
	Nullifier  [32]byte
	Commitment [32]byte
	LeafIndex  uint32
	Root       [32]byte
	MerklePath [TreeDepth][32]byte
	Value      uint64
	ZKProof    []byte
}

// TransferWitness proves input note membership and distinct nullifier/commitment transition.
type TransferWitness struct {
	Nullifier     [32]byte
	NewCommitment [32]byte
	Commitment    [32]byte
	LeafIndex     uint32
	Root          [32]byte
	MerklePath    [TreeDepth][32]byte
	ZKProof       []byte
}

// ComputeValueBinding derives a domain-separated SHA-3-256 tag binding a shield
// note commitment and transparent amount for TxShield validation.
func ComputeValueBinding(cm [32]byte, amount uint64) [32]byte {
	h := sha3.New256()
	_, _ = h.Write([]byte("OENEXA_SHIELD_VALUE_V1:"))
	_, _ = h.Write(cm[:])
	var b8 [8]byte
	binary.BigEndian.PutUint64(b8[:], amount)
	_, _ = h.Write(b8[:])
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

// EncodeShieldData builds TxShield payload: cm[32] || "ONXZK1" || valueTag[32] || zkProofLen[4] || zkProof.
func EncodeShieldData(cm [32]byte, amount uint64, zkProof []byte) ([]byte, error) {
	if cm == ([32]byte{}) {
		return nil, errors.New("shielded: zero commitment")
	}
	if len(zkProof) > MaxExternalZKProofBytes {
		return nil, fmt.Errorf("shielded: zk proof size %d exceeds %d", len(zkProof), MaxExternalZKProofBytes)
	}
	tag := ComputeValueBinding(cm, amount)
	var buf bytes.Buffer
	buf.Write(cm[:])
	buf.WriteString(proofMagic)
	buf.Write(tag[:])
	var b4 [4]byte
	binary.BigEndian.PutUint32(b4[:], lenToUint32(len(zkProof)))
	buf.Write(b4[:])
	buf.Write(zkProof)
	return buf.Bytes(), nil
}

func parseTailZKProof(data []byte, off int) ([]byte, error) {
	if off < 0 || len(data) < off+4 {
		return nil, errors.New("shielded: truncated zk proof length")
	}
	zkLen := binary.BigEndian.Uint32(data[off : off+4])
	off += 4
	if zkLen > MaxExternalZKProofBytes || len(data)-off != int(zkLen) {
		return nil, errors.New("shielded: invalid zk proof length")
	}
	if zkLen == 0 {
		return nil, nil
	}
	return append([]byte(nil), data[off:]...), nil
}

// DecodeShieldData parses and checks a TxShield value-binding payload.
func DecodeShieldData(data []byte) (cm, valueTag [32]byte, zkProof []byte, err error) {
	minLen := 32 + len(proofMagic) + 32 + 4
	if len(data) < minLen || string(data[32:32+len(proofMagic)]) != proofMagic {
		return cm, valueTag, nil, errors.New("shielded: missing structured shield proof header")
	}
	copy(cm[:], data[:32])
	off := 32 + len(proofMagic)
	copy(valueTag[:], data[off:off+32])
	off += 32
	zkProof, err = parseTailZKProof(data, off)
	if err != nil {
		return cm, valueTag, nil, errors.New("shielded: invalid shield zk proof length")
	}
	return cm, valueTag, zkProof, nil
}

// EncodeUnshieldData encodes TxUnshield payload starting with Nullifier[:32] followed by Merkle witness.
func EncodeUnshieldData(w *UnshieldWitness) ([]byte, error) {
	if w == nil || w.Nullifier == ([32]byte{}) || w.Commitment == ([32]byte{}) {
		return nil, errors.New("shielded: invalid unshield witness parameters")
	}
	if len(w.ZKProof) > MaxExternalZKProofBytes {
		return nil, fmt.Errorf("shielded: zk proof size %d exceeds %d", len(w.ZKProof), MaxExternalZKProofBytes)
	}
	var buf bytes.Buffer
	buf.Write(w.Nullifier[:])
	buf.WriteString(proofMagic)
	buf.Write(w.Commitment[:])
	var b4 [4]byte
	binary.BigEndian.PutUint32(b4[:], w.LeafIndex)
	buf.Write(b4[:])
	buf.Write(w.Root[:])
	for i := 0; i < TreeDepth; i++ {
		buf.Write(w.MerklePath[i][:])
	}
	var b8 [8]byte
	binary.BigEndian.PutUint64(b8[:], w.Value)
	buf.Write(b8[:])
	binary.BigEndian.PutUint32(b4[:], lenToUint32(len(w.ZKProof)))
	buf.Write(b4[:])
	buf.Write(w.ZKProof)
	return buf.Bytes(), nil
}

// DecodeUnshieldData parses a TxUnshield witness payload.
func DecodeUnshieldData(data []byte) (*UnshieldWitness, error) {
	minLen := UnshieldProofOffset + len(proofMagic) + 32 + 4 + 32 + (TreeDepth * 32) + 8 + 4
	if len(data) < minLen || string(data[UnshieldProofOffset:UnshieldProofOffset+len(proofMagic)]) != proofMagic {
		return nil, errors.New("shielded: invalid unshield proof header")
	}
	w := &UnshieldWitness{}
	copy(w.Nullifier[:], data[:32])
	off := UnshieldProofOffset + len(proofMagic)
	copy(w.Commitment[:], data[off:off+32])
	off += 32
	w.LeafIndex = binary.BigEndian.Uint32(data[off : off+4])
	off += 4
	copy(w.Root[:], data[off:off+32])
	off += 32
	for i := 0; i < TreeDepth; i++ {
		copy(w.MerklePath[i][:], data[off:off+32])
		off += 32
	}
	w.Value = binary.BigEndian.Uint64(data[off : off+8])
	off += 8
	zkProof, err := parseTailZKProof(data, off)
	if err != nil {
		return nil, errors.New("shielded: invalid unshield zk proof length")
	}
	w.ZKProof = zkProof
	return w, nil
}

// EncodeTransferData encodes TxShieldedTransfer payload: nf[32] || newCm[32] || "ONXZK1" || witness.
func EncodeTransferData(w *TransferWitness) ([]byte, error) {
	if w == nil || w.Nullifier == ([32]byte{}) || w.NewCommitment == ([32]byte{}) || w.Commitment == ([32]byte{}) {
		return nil, errors.New("shielded: invalid transfer witness parameters")
	}
	if w.Nullifier == w.NewCommitment {
		return nil, errors.New("shielded: nullifier and output commitment must differ")
	}
	if len(w.ZKProof) > MaxExternalZKProofBytes {
		return nil, fmt.Errorf("shielded: zk proof size %d exceeds %d", len(w.ZKProof), MaxExternalZKProofBytes)
	}
	var buf bytes.Buffer
	buf.Write(w.Nullifier[:])
	buf.Write(w.NewCommitment[:])
	buf.WriteString(proofMagic)
	buf.Write(w.Commitment[:])
	var b4 [4]byte
	binary.BigEndian.PutUint32(b4[:], w.LeafIndex)
	buf.Write(b4[:])
	buf.Write(w.Root[:])
	for i := 0; i < TreeDepth; i++ {
		buf.Write(w.MerklePath[i][:])
	}
	binary.BigEndian.PutUint32(b4[:], lenToUint32(len(w.ZKProof)))
	buf.Write(b4[:])
	buf.Write(w.ZKProof)
	return buf.Bytes(), nil
}

// DecodeTransferData parses a TxShieldedTransfer witness payload.
func DecodeTransferData(data []byte) (*TransferWitness, error) {
	minLen := TransferProofOffset + len(proofMagic) + 32 + 4 + 32 + (TreeDepth * 32) + 4
	if len(data) < minLen || string(data[TransferProofOffset:TransferProofOffset+len(proofMagic)]) != proofMagic {
		return nil, errors.New("shielded: invalid shielded transfer proof header")
	}
	w := &TransferWitness{}
	copy(w.Nullifier[:], data[:32])
	copy(w.NewCommitment[:], data[32:64])
	off := TransferProofOffset + len(proofMagic)
	copy(w.Commitment[:], data[off:off+32])
	off += 32
	w.LeafIndex = binary.BigEndian.Uint32(data[off : off+4])
	off += 4
	copy(w.Root[:], data[off:off+32])
	off += 32
	for i := 0; i < TreeDepth; i++ {
		copy(w.MerklePath[i][:], data[off:off+32])
		off += 32
	}
	zkProof, err := parseTailZKProof(data, off)
	if err != nil {
		return nil, errors.New("shielded: invalid shielded transfer zk proof length")
	}
	w.ZKProof = zkProof
	return w, nil
}
