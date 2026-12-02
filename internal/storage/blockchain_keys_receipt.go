package storage

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/oenexa/oenexa/internal/crypto"
)

func blockKey(hash [crypto.HashSize]byte) []byte {
	k := make([]byte, len(keyPrefixBlock)+crypto.HashSize)
	copy(k, keyPrefixBlock)
	copy(k[len(keyPrefixBlock):], hash[:])
	return k
}

func heightKey(h uint64) []byte {
	k := make([]byte, len(keyPrefixHeight)+8)
	copy(k, keyPrefixHeight)
	binary.BigEndian.PutUint64(k[len(keyPrefixHeight):], h)
	return k
}

func txKey(txHash [crypto.HashSize]byte) []byte {
	k := make([]byte, len(keyPrefixTxLoc)+crypto.HashSize)
	copy(k, keyPrefixTxLoc)
	copy(k[len(keyPrefixTxLoc):], txHash[:])
	return k
}

func receiptKey(txHash [crypto.HashSize]byte) []byte {
	k := make([]byte, len(keyPrefixReceipt)+crypto.HashSize)
	copy(k, keyPrefixReceipt)
	copy(k[len(keyPrefixReceipt):], txHash[:])
	return k
}

func encodeTxLocation(blkHash [crypto.HashSize]byte, height uint64, idx uint32) []byte {
	out := make([]byte, crypto.HashSize+8+4)
	copy(out[:crypto.HashSize], blkHash[:])
	binary.BigEndian.PutUint64(out[crypto.HashSize:crypto.HashSize+8], height)
	binary.BigEndian.PutUint32(out[crypto.HashSize+8:], idx)
	return out
}

func decodeTxLocation(data []byte) ([crypto.HashSize]byte, uint64, uint32, error) {
	var blkHash [crypto.HashSize]byte
	if len(data) != crypto.HashSize+8+4 {
		return blkHash, 0, 0, fmt.Errorf("storage: corrupt tx location length %d", len(data))
	}
	copy(blkHash[:], data[:crypto.HashSize])
	height := binary.BigEndian.Uint64(data[crypto.HashSize : crypto.HashSize+8])
	idx := binary.BigEndian.Uint32(data[crypto.HashSize+8:])
	return blkHash, height, idx, nil
}

func encodeReceipt(rcpt *TxReceipt) []byte {
	var buf bytes.Buffer
	buf.Write(rcpt.TxHash[:])
	buf.Write(rcpt.BlockHash[:])
	var b8 [8]byte
	var b4 [4]byte
	binary.BigEndian.PutUint64(b8[:], rcpt.BlockHeight)
	buf.Write(b8[:])
	binary.BigEndian.PutUint32(b4[:], rcpt.TxIndex)
	buf.Write(b4[:])
	binary.BigEndian.PutUint64(b8[:], rcpt.GasUsed)
	buf.Write(b8[:])
	binary.BigEndian.PutUint64(b8[:], rcpt.FeeCollected)
	buf.Write(b8[:])
	binary.BigEndian.PutUint64(b8[:], rcpt.BurnedFee)
	buf.Write(b8[:])
	binary.BigEndian.PutUint64(b8[:], rcpt.ValidatorTip)
	buf.Write(b8[:])
	if rcpt.Success {
		buf.WriteByte(1)
	} else {
		buf.WriteByte(0)
	}
	_ = encodeBytesField(&buf, []byte(rcpt.Error))
	_ = encodeBytesField(&buf, rcpt.ReturnData)
	return buf.Bytes()
}

func decodeReceipt(data []byte) (*TxReceipt, error) {
	const fixedLen = crypto.HashSize*2 + 8 + 4 + 8*4 + 1
	if len(data) < fixedLen {
		return nil, errors.New("storage: truncated tx receipt")
	}
	rcpt := &TxReceipt{}
	off := 0
	copy(rcpt.TxHash[:], data[off:off+crypto.HashSize])
	off += crypto.HashSize
	copy(rcpt.BlockHash[:], data[off:off+crypto.HashSize])
	off += crypto.HashSize
	rcpt.BlockHeight = binary.BigEndian.Uint64(data[off : off+8])
	off += 8
	rcpt.TxIndex = binary.BigEndian.Uint32(data[off : off+4])
	off += 4
	rcpt.GasUsed = binary.BigEndian.Uint64(data[off : off+8])
	off += 8
	rcpt.FeeCollected = binary.BigEndian.Uint64(data[off : off+8])
	off += 8
	rcpt.BurnedFee = binary.BigEndian.Uint64(data[off : off+8])
	off += 8
	rcpt.ValidatorTip = binary.BigEndian.Uint64(data[off : off+8])
	off += 8
	rcpt.Success = data[off] == 1
	off++

	r := bytes.NewReader(data[off:])
	errBytes, err := readBytesField(r)
	if err != nil {
		return nil, fmt.Errorf("storage: receipt error field: %w", err)
	}
	rcpt.Error = string(errBytes)
	ret, err := readBytesField(r)
	if err != nil {
		return nil, fmt.Errorf("storage: receipt return data: %w", err)
	}
	rcpt.ReturnData = ret
	if r.Len() != 0 {
		return nil, errors.New("storage: trailing bytes in tx receipt")
	}
	return rcpt, nil
}
