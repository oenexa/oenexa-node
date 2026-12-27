package core

import (
	"bytes"
	"encoding/binary"
	"encoding/gob"
	"errors"
	"fmt"

	"github.com/oenexa/oenexa/internal/crypto"
)

// TxBinaryMagicV1 identifies canonical cross-language ONX Chain transaction wire encoding.
var TxBinaryMagicV1 = []byte("ONXTX01")

const (
	maxWirePublicKeyBytes = crypto.PublicKeySize
	maxWireSignatureBytes = crypto.SignatureSize
	txFixedHeaderSize     = 1 + 1 + 8 + 8 + crypto.AddressSize*2 + 8*4 // 114 bytes
)

// EncodeCanonicalBinary encodes tx in the deterministic, language-independent ONXTX01 wire format.
// Deliberately NOT named MarshalBinary so Go's encoding/gob preserves legacy struct wire compatibility.
//
// Wire layout:
//   - Magic:     7 bytes ("ONXTX01")
//   - Version:   1 byte  (uint8)
//   - Type:      1 byte  (uint8)
//   - ChainID:   8 bytes (uint64 BE)
//   - Nonce:     8 bytes (uint64 BE)
//   - From:     32 bytes ([32]byte)
//   - To:       32 bytes ([32]byte)
//   - Amount:    8 bytes (uint64 BE)
//   - GasLimit:  8 bytes (uint64 BE)
//   - GasPrice:  8 bytes (uint64 BE)
//   - Timestamp: 8 bytes (int64 two's-complement BE)
//   - Data:      4-byte u32 BE length + raw bytes (<= MaxTxDataSize)
//   - PublicKey: 4-byte u32 BE length + raw bytes (<= 1952)
//   - Signature: 4-byte u32 BE length + raw bytes (<= 3309)
//   - Hash:     32 bytes ([32]byte)
func (tx *Transaction) EncodeCanonicalBinary() ([]byte, error) {
	if tx == nil {
		return nil, errors.New("nil transaction")
	}
	if len(tx.Data) > MaxTxDataSize {
		return nil, fmt.Errorf("tx data size %d exceeds max %d", len(tx.Data), MaxTxDataSize)
	}
	if len(tx.PublicKey) > maxWirePublicKeyBytes {
		return nil, fmt.Errorf("tx public key size %d exceeds max %d", len(tx.PublicKey), maxWirePublicKeyBytes)
	}
	if len(tx.Signature) > maxWireSignatureBytes {
		return nil, fmt.Errorf("tx signature size %d exceeds max %d", len(tx.Signature), maxWireSignatureBytes)
	}

	totalLen := len(TxBinaryMagicV1) + txFixedHeaderSize + 12 + len(tx.Data) + len(tx.PublicKey) + len(tx.Signature) + crypto.HashSize
	buf := bytes.NewBuffer(make([]byte, 0, totalLen))
	buf.Write(TxBinaryMagicV1)
	buf.WriteByte(tx.Version)
	buf.WriteByte(uint8(tx.Type))

	var b8 [8]byte
	binary.BigEndian.PutUint64(b8[:], tx.ChainID)
	buf.Write(b8[:])
	binary.BigEndian.PutUint64(b8[:], tx.Nonce)
	buf.Write(b8[:])
	buf.Write(tx.From[:])
	buf.Write(tx.To[:])
	binary.BigEndian.PutUint64(b8[:], tx.Amount)
	buf.Write(b8[:])
	binary.BigEndian.PutUint64(b8[:], tx.GasLimit)
	buf.Write(b8[:])
	binary.BigEndian.PutUint64(b8[:], tx.GasPrice)
	buf.Write(b8[:])
	binary.BigEndian.PutUint64(b8[:], uint64(tx.Timestamp)) // #nosec G115 -- canonical two's-complement bit layout
	buf.Write(b8[:])

	writeTxBytesField(buf, tx.Data)
	writeTxBytesField(buf, tx.PublicKey)
	writeTxBytesField(buf, tx.Signature)
	buf.Write(tx.Hash[:])
	return buf.Bytes(), nil
}

func writeTxBytesField(buf *bytes.Buffer, b []byte) {
	var b4 [4]byte
	binary.BigEndian.PutUint32(b4[:], u32LenChecked(len(b)))
	buf.Write(b4[:])
	if len(b) > 0 {
		buf.Write(b)
	}
}

func readTxBytesField(r *bytes.Reader, maxLen uint32, field string) ([]byte, error) {
	var b4 [4]byte
	if n, err := r.Read(b4[:]); err != nil || n != 4 {
		return nil, fmt.Errorf("truncated %s length", field)
	}
	n := binary.BigEndian.Uint32(b4[:])
	if n > maxLen {
		return nil, fmt.Errorf("%s length %d exceeds max %d", field, n, maxLen)
	}
	if int64(n) > int64(r.Len()) {
		return nil, fmt.Errorf("truncated %s payload", field)
	}
	if n == 0 {
		return nil, nil
	}
	out := make([]byte, n)
	if _, err := r.Read(out); err != nil {
		return nil, fmt.Errorf("read %s payload: %w", field, err)
	}
	return out, nil
}

// UnmarshalTransactionBinary decodes a canonical ONXTX01 binary transaction.
func UnmarshalTransactionBinary(data []byte) (*Transaction, error) {
	if !bytes.HasPrefix(data, TxBinaryMagicV1) {
		return nil, errors.New("invalid transaction binary magic")
	}
	payload := data[len(TxBinaryMagicV1):]
	if len(payload) < txFixedHeaderSize+12+crypto.HashSize {
		return nil, errors.New("truncated binary transaction")
	}

	tx := &Transaction{
		Version: payload[0],
		Type:    TxType(payload[1]),
	}
	off := 2
	tx.ChainID = binary.BigEndian.Uint64(payload[off : off+8])
	off += 8
	tx.Nonce = binary.BigEndian.Uint64(payload[off : off+8])
	off += 8
	copy(tx.From[:], payload[off:off+crypto.AddressSize])
	off += crypto.AddressSize
	copy(tx.To[:], payload[off:off+crypto.AddressSize])
	off += crypto.AddressSize
	tx.Amount = binary.BigEndian.Uint64(payload[off : off+8])
	off += 8
	tx.GasLimit = binary.BigEndian.Uint64(payload[off : off+8])
	off += 8
	tx.GasPrice = binary.BigEndian.Uint64(payload[off : off+8])
	off += 8
	tx.Timestamp = int64(binary.BigEndian.Uint64(payload[off : off+8])) // #nosec G115 -- canonical two's-complement bit restore
	off += 8

	r := bytes.NewReader(payload[off:])
	var err error
	if tx.Data, err = readTxBytesField(r, uint32(MaxTxDataSize), "data"); err != nil { // #nosec G115 -- MaxTxDataSize is 1 MiB
		return nil, err
	}
	if tx.PublicKey, err = readTxBytesField(r, maxWirePublicKeyBytes, "public_key"); err != nil {
		return nil, err
	}
	if tx.Signature, err = readTxBytesField(r, maxWireSignatureBytes, "signature"); err != nil {
		return nil, err
	}
	if n, err := r.Read(tx.Hash[:]); err != nil || n != crypto.HashSize {
		return nil, errors.New("truncated transaction hash")
	}
	if r.Len() != 0 {
		return nil, fmt.Errorf("trailing %d bytes in binary transaction", r.Len())
	}
	return tx, nil
}

// DecodeRawTransaction decodes either canonical ONXTX01 binary encoding or legacy
// Go gob encoding for backward compatibility with existing Go/WASM clients.
func DecodeRawTransaction(data []byte) (*Transaction, error) {
	if len(data) == 0 {
		return nil, errors.New("empty raw transaction")
	}
	if bytes.HasPrefix(data, TxBinaryMagicV1) {
		return UnmarshalTransactionBinary(data)
	}
	var tx Transaction
	if err := gob.NewDecoder(bytes.NewReader(data)).Decode(&tx); err != nil {
		return nil, fmt.Errorf("decode raw transaction: %w", err)
	}
	return &tx, nil
}
