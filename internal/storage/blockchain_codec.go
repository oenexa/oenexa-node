package storage

import (
	"bytes"
	"encoding/binary"
	"encoding/gob"
	"errors"
	"fmt"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

func encodeBytesField(buf *bytes.Buffer, b []byte) error {
	if len(b) > maxStoredBlobBytes {
		return fmt.Errorf("storage: blob size %d exceeds max %d", len(b), maxStoredBlobBytes)
	}
	var b4 [4]byte
	binary.BigEndian.PutUint32(b4[:], uint32(len(b))) // #nosec G115 -- guarded <= maxStoredBlobBytes
	buf.Write(b4[:])
	buf.Write(b)
	return nil
}

func readBytesField(r *bytes.Reader) ([]byte, error) {
	var b4 [4]byte
	if _, err := r.Read(b4[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(b4[:])
	if n > maxStoredBlobBytes {
		return nil, fmt.Errorf("storage: stored field size %d exceeds limit %d", n, maxStoredBlobBytes)
	}
	if int64(n) > int64(r.Len()) {
		return nil, errors.New("storage: truncated field payload")
	}
	if n == 0 {
		return nil, nil
	}
	out := make([]byte, n)
	if _, err := r.Read(out); err != nil {
		return nil, err
	}
	return out, nil
}

func encodeBlock(blk *core.Block) ([]byte, error) {
	if len(blk.Txs) > maxStoredTxsPerBlock {
		return nil, fmt.Errorf("storage: block tx count %d exceeds cap %d", len(blk.Txs), maxStoredTxsPerBlock)
	}
	if len(blk.Evidence) > maxStoredEvidencePerBlock {
		return nil, fmt.Errorf("storage: block evidence count %d exceeds cap %d", len(blk.Evidence), maxStoredEvidencePerBlock)
	}

	var buf bytes.Buffer
	buf.Write(blockMagicV2)
	buf.Write(blk.Header.Encode())
	buf.Write(blk.Hash[:])
	if err := encodeBytesField(&buf, blk.Signature); err != nil {
		return nil, err
	}

	var b4 [4]byte
	var b8 [8]byte
	binary.BigEndian.PutUint32(b4[:], uint32(len(blk.Txs))) // #nosec G115 -- capped above
	buf.Write(b4[:])
	for _, tx := range blk.Txs {
		if tx == nil {
			return nil, errors.New("storage: nil transaction in block")
		}
		buf.WriteByte(tx.Version)
		buf.WriteByte(uint8(tx.Type))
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
		binary.BigEndian.PutUint64(b8[:], uint64(tx.Timestamp)) // #nosec G115 -- canonical two's-complement bit pattern
		buf.Write(b8[:])
		if err := encodeBytesField(&buf, tx.Data); err != nil {
			return nil, err
		}
		if err := encodeBytesField(&buf, tx.PublicKey); err != nil {
			return nil, err
		}
		if err := encodeBytesField(&buf, tx.Signature); err != nil {
			return nil, err
		}
		buf.Write(tx.Hash[:])
	}

	binary.BigEndian.PutUint32(b4[:], uint32(len(blk.Evidence))) // #nosec G115 -- capped above
	buf.Write(b4[:])
	for _, ev := range blk.Evidence {
		binary.BigEndian.PutUint64(b8[:], ev.Height)
		buf.Write(b8[:])
		binary.BigEndian.PutUint32(b4[:], ev.Round)
		buf.Write(b4[:])
		buf.WriteByte(ev.VoteType)
		buf.Write(ev.Voter[:])
		if err := encodeBytesField(&buf, ev.PublicKey); err != nil {
			return nil, err
		}
		buf.Write(ev.HashA[:])
		if err := encodeBytesField(&buf, ev.SigA); err != nil {
			return nil, err
		}
		buf.Write(ev.HashB[:])
		if err := encodeBytesField(&buf, ev.SigB); err != nil {
			return nil, err
		}
	}

	if len(blk.CommitVotes) > 0 {
		buf.Write([]byte("OENEXA_COMMIT_V1"))
		binary.BigEndian.PutUint32(b4[:], uint32(len(blk.CommitVotes))) // #nosec G115 -- validator count bounded
		buf.Write(b4[:])
		for _, cv := range blk.CommitVotes {
			binary.BigEndian.PutUint64(b8[:], cv.Height)
			buf.Write(b8[:])
			binary.BigEndian.PutUint32(b4[:], cv.Round)
			buf.Write(b4[:])
			buf.Write(cv.Voter[:])
			if err := encodeBytesField(&buf, cv.PublicKey); err != nil {
				return nil, err
			}
			if err := encodeBytesField(&buf, cv.Signature); err != nil {
				return nil, err
			}
		}
	}

	return buf.Bytes(), nil
}

func decodeBlock(data []byte) (*core.Block, error) {
	if !bytes.HasPrefix(data, blockMagicV2) {
		return nil, errors.New("storage: unsupported block encoding magic (run Migrate if upgrading)")
	}
	r := bytes.NewReader(data[len(blockMagicV2):])
	var hdrBuf [160]byte
	if n, err := r.Read(hdrBuf[:]); err != nil || n != 160 {
		return nil, errors.New("storage: truncated block header")
	}

	blk := &core.Block{}
	blk.Header.Version = binary.BigEndian.Uint32(hdrBuf[0:4])
	blk.Header.Height = binary.BigEndian.Uint64(hdrBuf[4:12])
	copy(blk.Header.PrevHash[:], hdrBuf[12:44])
	copy(blk.Header.MerkleRoot[:], hdrBuf[44:76])
	copy(blk.Header.StateRoot[:], hdrBuf[76:108])
	blk.Header.Timestamp = int64(binary.BigEndian.Uint64(hdrBuf[108:116])) // #nosec G115 -- canonical two's-complement bit restore
	copy(blk.Header.ValidatorAddr[:], hdrBuf[116:148])
	blk.Header.GasUsed = binary.BigEndian.Uint64(hdrBuf[148:156])
	var b8 [8]byte
	if r.Len() < 24+crypto.HashSize {
		return nil, errors.New("storage: truncated block header tail")
	}
	// BlockHeader.Encode() is 184 bytes (headerBuf was fixed at 160 above; read remaining 24 bytes: GasLimit, BaseFee, BurnedFees).
	// Note: 4 + 8 + 32 + 32 + 32 + 8 + 32 + 8 + 8 + 8 + 8 = 180 bytes total!
	_ = b8
	return decodeBlockV2FromStart(data[len(blockMagicV2):])
}

func decodeBlockV2FromStart(payload []byte) (*core.Block, error) {
	const headerEncodedLen = 180
	if len(payload) < headerEncodedLen+crypto.HashSize {
		return nil, errors.New("storage: truncated v2 block header")
	}
	blk := &core.Block{}
	blk.Header.Version = binary.BigEndian.Uint32(payload[0:4])
	blk.Header.Height = binary.BigEndian.Uint64(payload[4:12])
	copy(blk.Header.PrevHash[:], payload[12:44])
	copy(blk.Header.MerkleRoot[:], payload[44:76])
	copy(blk.Header.StateRoot[:], payload[76:108])
	blk.Header.Timestamp = int64(binary.BigEndian.Uint64(payload[108:116])) // #nosec G115 -- canonical two's-complement bit restore
	copy(blk.Header.ValidatorAddr[:], payload[116:148])
	blk.Header.GasUsed = binary.BigEndian.Uint64(payload[148:156])
	blk.Header.GasLimit = binary.BigEndian.Uint64(payload[156:164])
	blk.Header.BaseFee = binary.BigEndian.Uint64(payload[164:172])
	blk.Header.BurnedFees = binary.BigEndian.Uint64(payload[172:180])

	r := bytes.NewReader(payload[headerEncodedLen:])
	if n, err := r.Read(blk.Hash[:]); err != nil || n != crypto.HashSize {
		return nil, errors.New("storage: truncated block hash")
	}
	sig, err := readBytesField(r)
	if err != nil {
		return nil, fmt.Errorf("storage: block signature: %w", err)
	}
	blk.Signature = sig

	var b4 [4]byte
	if n, err := r.Read(b4[:]); err != nil || n != 4 {
		return nil, errors.New("storage: truncated tx count")
	}
	txCount := binary.BigEndian.Uint32(b4[:])
	if txCount > maxStoredTxsPerBlock {
		return nil, fmt.Errorf("storage: tx count %d exceeds limit %d", txCount, maxStoredTxsPerBlock)
	}
	if txCount > 0 {
		blk.Txs = make([]*core.Transaction, txCount)
		var fixed [1 + 1 + 8 + 8 + crypto.AddressSize*2 + 8*4]byte
		for i := uint32(0); i < txCount; i++ {
			if n, err := r.Read(fixed[:]); err != nil || n != len(fixed) {
				return nil, fmt.Errorf("storage: truncated tx %d fixed fields", i)
			}
			tx := &core.Transaction{}
			tx.Version = fixed[0]
			tx.Type = core.TxType(fixed[1])
			off := 2
			tx.ChainID = binary.BigEndian.Uint64(fixed[off : off+8])
			off += 8
			tx.Nonce = binary.BigEndian.Uint64(fixed[off : off+8])
			off += 8
			copy(tx.From[:], fixed[off:off+crypto.AddressSize])
			off += crypto.AddressSize
			copy(tx.To[:], fixed[off:off+crypto.AddressSize])
			off += crypto.AddressSize
			tx.Amount = binary.BigEndian.Uint64(fixed[off : off+8])
			off += 8
			tx.GasLimit = binary.BigEndian.Uint64(fixed[off : off+8])
			off += 8
			tx.GasPrice = binary.BigEndian.Uint64(fixed[off : off+8])
			off += 8
			tx.Timestamp = int64(binary.BigEndian.Uint64(fixed[off : off+8])) // #nosec G115 -- canonical bit restore
			if tx.Data, err = readBytesField(r); err != nil {
				return nil, fmt.Errorf("storage: tx %d data: %w", i, err)
			}
			if tx.PublicKey, err = readBytesField(r); err != nil {
				return nil, fmt.Errorf("storage: tx %d pubkey: %w", i, err)
			}
			if tx.Signature, err = readBytesField(r); err != nil {
				return nil, fmt.Errorf("storage: tx %d signature: %w", i, err)
			}
			if n, err := r.Read(tx.Hash[:]); err != nil || n != crypto.HashSize {
				return nil, fmt.Errorf("storage: tx %d hash truncated", i)
			}
			blk.Txs[i] = tx
		}
	}

	if n, err := r.Read(b4[:]); err != nil || n != 4 {
		return nil, errors.New("storage: truncated evidence count")
	}
	evCount := binary.BigEndian.Uint32(b4[:])
	if evCount > maxStoredEvidencePerBlock {
		return nil, fmt.Errorf("storage: evidence count %d exceeds limit %d", evCount, maxStoredEvidencePerBlock)
	}
	if evCount > 0 {
		blk.Evidence = make([]core.EquivocationEvidence, evCount)
		var evHdr [8 + 4 + 1 + crypto.AddressSize]byte
		for i := uint32(0); i < evCount; i++ {
			if n, err := r.Read(evHdr[:]); err != nil || n != len(evHdr) {
				return nil, fmt.Errorf("storage: truncated evidence %d", i)
			}
			ev := core.EquivocationEvidence{
				Height:   binary.BigEndian.Uint64(evHdr[0:8]),
				Round:    binary.BigEndian.Uint32(evHdr[8:12]),
				VoteType: evHdr[12],
			}
			copy(ev.Voter[:], evHdr[13:13+crypto.AddressSize])
			if ev.PublicKey, err = readBytesField(r); err != nil {
				return nil, err
			}
			if n, err := r.Read(ev.HashA[:]); err != nil || n != crypto.HashSize {
				return nil, errors.New("storage: truncated evidence HashA")
			}
			if ev.SigA, err = readBytesField(r); err != nil {
				return nil, err
			}
			if n, err := r.Read(ev.HashB[:]); err != nil || n != crypto.HashSize {
				return nil, errors.New("storage: truncated evidence HashB")
			}
			if ev.SigB, err = readBytesField(r); err != nil {
				return nil, err
			}
			blk.Evidence[i] = ev
		}
	}

	if r.Len() > 0 {
		const commitTag = "OENEXA_COMMIT_V1"
		var tag [len(commitTag)]byte
		if n, err := r.Read(tag[:]); err != nil || n != len(commitTag) || string(tag[:]) != commitTag {
			return nil, fmt.Errorf("storage: trailing %d unparsed bytes in block", r.Len()+n)
		}
		if n, err := r.Read(b4[:]); err != nil || n != 4 {
			return nil, errors.New("storage: truncated commit vote count")
		}
		cvCount := binary.BigEndian.Uint32(b4[:])
		if cvCount > maxStoredEvidencePerBlock*16 {
			return nil, fmt.Errorf("storage: commit vote count %d exceeds limit", cvCount)
		}
		blk.CommitVotes = make([]core.CommitVote, cvCount)
		var cvHdr [8 + 4 + crypto.AddressSize]byte
		for i := uint32(0); i < cvCount; i++ {
			if n, err := r.Read(cvHdr[:]); err != nil || n != len(cvHdr) {
				return nil, fmt.Errorf("storage: truncated commit vote %d", i)
			}
			cv := core.CommitVote{
				Height: binary.BigEndian.Uint64(cvHdr[0:8]),
				Round:  binary.BigEndian.Uint32(cvHdr[8:12]),
			}
			copy(cv.Voter[:], cvHdr[12:])
			if cv.PublicKey, err = readBytesField(r); err != nil {
				return nil, err
			}
			if cv.Signature, err = readBytesField(r); err != nil {
				return nil, err
			}
			blk.CommitVotes[i] = cv
		}
	}

	if r.Len() != 0 {
		return nil, fmt.Errorf("storage: trailing %d unparsed bytes in block", r.Len())
	}
	return blk, nil
}

func decodeBlockLegacyGob(data []byte) (*core.Block, error) {
	var blk core.Block
	if err := gob.NewDecoder(bytes.NewReader(data)).Decode(&blk); err != nil {
		return nil, fmt.Errorf("decode legacy block: %w", err)
	}
	return &blk, nil
}
