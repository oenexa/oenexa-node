package rollup

import (
	"encoding/binary"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

// Batch represents a bundle of L2 transactions compressed into a single L1 payload.
type Batch struct {
	BatchID      uint64
	PreRoot      [crypto.HashSize]byte
	PostRoot     [crypto.HashSize]byte
	FeeCollector [crypto.AddressSize]byte
	Transactions []*core.Transaction

	// Execution proof / commitment tying PreRoot -> PostRoot over Transactions.
	ZkStarkProof []byte

	// Optional ML-DSA-65 signature by the authorized L2 sequencer.
	Signature []byte
}

// SigningPayload returns the canonical domain-separated digest signed by the L2 sequencer.
func (b *Batch) SigningPayload() []byte {
	var idBytes [8]byte
	binary.BigEndian.PutUint64(idBytes[:], b.BatchID)
	parts := make([][]byte, 0, 6+len(b.Transactions))
	parts = append(parts, []byte("OENEXA_ROLLUP_BATCH_V1:"), idBytes[:], b.PreRoot[:], b.PostRoot[:], b.FeeCollector[:], b.ZkStarkProof)
	for _, tx := range b.Transactions {
		if tx != nil {
			h := tx.ComputeHash()
			parts = append(parts, h[:])
		}
	}
	digest := crypto.HashMany(parts...)
	return digest[:]
}

// Hash computes the unique identifier of the batch.
func (b *Batch) Hash() [crypto.HashSize]byte {
	var buf []byte

	idBytes := make([]byte, 8)
	binary.BigEndian.PutUint64(idBytes, b.BatchID)
	buf = append(buf, idBytes...)
	buf = append(buf, b.PreRoot[:]...)
	buf = append(buf, b.PostRoot[:]...)
	buf = append(buf, b.FeeCollector[:]...)

	for _, tx := range b.Transactions {
		if tx != nil {
			buf = append(buf, tx.Hash[:]...)
		}
	}

	buf = append(buf, b.ZkStarkProof...)
	buf = append(buf, b.Signature...)

	return crypto.Hash256(buf)
}
