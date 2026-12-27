package core

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"

	"github.com/oenexa/oenexa/internal/crypto"
)

// EquivocationEvidence proves that a validator signed two conflicting votes
// for different block hashes at the same height, round, and vote type.
type EquivocationEvidence struct {
	Height    uint64
	Round     uint32
	VoteType  uint8
	Voter     [crypto.AddressSize]byte
	PublicKey []byte
	HashA     [crypto.HashSize]byte
	SigA      []byte
	HashB     [crypto.HashSize]byte
	SigB      []byte
}

// BlockHeader contains all consensus-critical header fields.
type BlockHeader struct {
	Version       uint32
	Height        uint64
	PrevHash      [crypto.HashSize]byte
	MerkleRoot    [crypto.HashSize]byte
	StateRoot     [crypto.HashSize]byte
	Timestamp     int64
	ValidatorAddr [crypto.AddressSize]byte
	GasUsed       uint64
	GasLimit      uint64
	BaseFee       uint64 // nano-ONXC per gas — burned portion of the fee
	BurnedFees    uint64 // total nano-ONXC burned in this block (BaseFee × GasUsed)
}

// CommitVote is a validator precommit signature attesting to a committed block.
type CommitVote struct {
	Height    uint64
	Round     uint32
	Voter     [crypto.AddressSize]byte
	PublicKey []byte
	Signature []byte
}

// Block is a header plus its transactions, equivocation evidence, optional BFT commit
// certificate votes, and proposer signature. CommitVotes are NOT part of ComputeHash().
type Block struct {
	Header      BlockHeader
	Txs         []*Transaction
	Evidence    []EquivocationEvidence
	CommitVotes []CommitVote
	Signature   []byte // ML-DSA-65 signature over signingBytes()
	Hash        [crypto.HashSize]byte
}

// Encode returns the canonical byte encoding of the header (for hashing / signing).
func (h *BlockHeader) Encode() []byte {
	buf := make([]byte, 0, 160)
	b4 := make([]byte, 4)
	b8 := make([]byte, 8)

	binary.BigEndian.PutUint32(b4, h.Version)
	buf = append(buf, b4...)
	binary.BigEndian.PutUint64(b8, h.Height)
	buf = append(buf, b8...)
	buf = append(buf, h.PrevHash[:]...)
	buf = append(buf, h.MerkleRoot[:]...)
	buf = append(buf, h.StateRoot[:]...)
	// #nosec G115 -- canonical 64-bit two's-complement bit representation prevents negative/zero collisions
	binary.BigEndian.PutUint64(b8, uint64(h.Timestamp))
	buf = append(buf, b8...)
	buf = append(buf, h.ValidatorAddr[:]...)
	binary.BigEndian.PutUint64(b8, h.GasUsed)
	buf = append(buf, b8...)
	binary.BigEndian.PutUint64(b8, h.GasLimit)
	buf = append(buf, b8...)
	binary.BigEndian.PutUint64(b8, h.BaseFee)
	buf = append(buf, b8...)
	binary.BigEndian.PutUint64(b8, h.BurnedFees)
	buf = append(buf, b8...)
	return buf
}

func u32LenChecked(n int) uint32 {
	if n <= 0 {
		return 0
	}
	if n > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(n) // #nosec G115 -- clamped to [0, MaxUint32]
}

// signingBytes returns the canonical block payload covered by ComputeHash and validator signatures.
func (b *Block) signingBytes() []byte {
	hdrBytes := b.Header.Encode()
	if len(b.Evidence) == 0 {
		return hdrBytes
	}
	buf := make([]byte, 0, len(hdrBytes)+16+len(b.Evidence)*256)
	buf = append(buf, hdrBytes...)
	buf = append(buf, []byte("OENEXA_BLK_EVIDENCE_V1")...)
	b4 := make([]byte, 4)
	b8 := make([]byte, 8)
	binary.BigEndian.PutUint32(b4, u32LenChecked(len(b.Evidence)))
	buf = append(buf, b4...)
	for _, ev := range b.Evidence {
		binary.BigEndian.PutUint64(b8, ev.Height)
		buf = append(buf, b8...)
		binary.BigEndian.PutUint32(b4, ev.Round)
		buf = append(buf, b4...)
		buf = append(buf, ev.VoteType)
		buf = append(buf, ev.Voter[:]...)
		binary.BigEndian.PutUint32(b4, u32LenChecked(len(ev.PublicKey)))
		buf = append(buf, b4...)
		buf = append(buf, ev.PublicKey...)
		buf = append(buf, ev.HashA[:]...)
		binary.BigEndian.PutUint32(b4, u32LenChecked(len(ev.SigA)))
		buf = append(buf, b4...)
		buf = append(buf, ev.SigA...)
		buf = append(buf, ev.HashB[:]...)
		binary.BigEndian.PutUint32(b4, u32LenChecked(len(ev.SigB)))
		buf = append(buf, b4...)
		buf = append(buf, ev.SigB...)
	}
	return buf
}

// SigningPayload returns the canonical bytes covered by validator signatures and block hashes.
func (b *Block) SigningPayload() []byte {
	return b.signingBytes()
}

// ComputeHash returns SHA-3-256 of the canonical block signing payload.
func (b *Block) ComputeHash() [crypto.HashSize]byte {
	return crypto.Hash256(b.signingBytes())
}

// ValidateTransactions verifies there are no nil/duplicate transactions and that
// Header.MerkleRoot matches the canonical transaction Merkle root.
func (b *Block) ValidateTransactions() error {
	if b == nil {
		return errors.New("nil block")
	}
	if len(b.Txs) == 0 {
		if b.Header.MerkleRoot != EmptyMerkleRoot() {
			return errors.New("empty block merkle root mismatch")
		}
		return nil
	}
	txHashes := make([][crypto.HashSize]byte, len(b.Txs))
	seen := make(map[[crypto.HashSize]byte]bool, len(b.Txs))
	for i, tx := range b.Txs {
		if tx == nil {
			return fmt.Errorf("nil transaction at index %d", i)
		}
		h := tx.Hash
		if h == [crypto.HashSize]byte{} {
			h = tx.ComputeHash()
		}
		if seen[h] {
			return fmt.Errorf("duplicate transaction hash at index %d", i)
		}
		seen[h] = true
		txHashes[i] = h
	}
	if ComputeMerkleRoot(txHashes) != b.Header.MerkleRoot {
		return errors.New("block merkle root does not match transactions")
	}
	return nil
}

// ValidateBasic verifies stateless structural invariants of the block header, body commitment, and hash.
func (b *Block) ValidateBasic() error {
	if b == nil {
		return errors.New("nil block")
	}
	if b.Header.Version != ProtocolVersion {
		return fmt.Errorf("unsupported block version %d (expected %d)", b.Header.Version, ProtocolVersion)
	}
	if b.Header.GasLimit != BlockGasLimit {
		return fmt.Errorf("invalid block gas limit %d (expected %d)", b.Header.GasLimit, BlockGasLimit)
	}
	if b.Header.GasUsed > b.Header.GasLimit {
		return fmt.Errorf("block gas used %d exceeds gas limit %d", b.Header.GasUsed, b.Header.GasLimit)
	}
	if b.Header.BaseFee < MinBaseFee {
		return fmt.Errorf("block base fee %d below minimum %d", b.Header.BaseFee, MinBaseFee)
	}
	if err := b.ValidateTransactions(); err != nil {
		return err
	}
	if b.Hash != b.ComputeHash() {
		return errors.New("block hash does not match header contents")
	}
	return nil
}

// SignHeader signs the canonical header with the validator's ML-DSA-65 private key.
func (b *Block) SignHeader(privKeyBytes []byte) error {
	sig, err := crypto.Sign(privKeyBytes, b.signingBytes())
	if err != nil {
		return err
	}
	b.Signature = sig
	b.Hash = b.ComputeHash()
	return nil
}

// VerifyValidatorSig verifies the block's validator signature.
func (b *Block) VerifyValidatorSig(pubKeyBytes []byte) error {
	ok, err := crypto.Verify(pubKeyBytes, b.signingBytes(), b.Signature)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("invalid block validator signature")
	}
	return nil
}

// NewBlock constructs a block, validates all transactions, and computes the Merkle root.
// stateRoot must be computed by the caller after applying transactions.
// baseFee is the current block's base fee (nano-ONXC per gas).
// burnedFees is the total base fee burned across all transactions.
func NewBlock(
	height uint64,
	prevHash, stateRoot [crypto.HashSize]byte,
	timestamp int64,
	validatorAddr [crypto.AddressSize]byte,
	txs []*Transaction,
	gasUsed, baseFee, burnedFees uint64,
) (*Block, error) {

	txHashes := make([][crypto.HashSize]byte, len(txs))
	seen := make(map[[crypto.HashSize]byte]bool, len(txs))
	for i, tx := range txs {
		if err := tx.BasicValidate(); err != nil {
			return nil, err
		}
		if seen[tx.Hash] {
			return nil, fmt.Errorf("duplicate transaction at index %d", i)
		}
		seen[tx.Hash] = true
		txHashes[i] = tx.Hash
	}

	merkleRoot := ComputeMerkleRoot(txHashes)

	hdr := BlockHeader{
		Version:       ProtocolVersion,
		Height:        height,
		PrevHash:      prevHash,
		MerkleRoot:    merkleRoot,
		StateRoot:     stateRoot,
		Timestamp:     timestamp,
		ValidatorAddr: validatorAddr,
		GasUsed:       gasUsed,
		GasLimit:      BlockGasLimit,
		BaseFee:       baseFee,
		BurnedFees:    burnedFees,
	}
	blk := &Block{Header: hdr, Txs: txs}
	blk.Hash = blk.ComputeHash()
	return blk, nil
}
