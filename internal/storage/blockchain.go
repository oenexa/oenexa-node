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

// CurrentStorageSchemaVersion identifies the on-disk LevelDB storage layout version.
const CurrentStorageSchemaVersion uint32 = 2

// ErrNotFound is returned when a requested record is absent.
var ErrNotFound = errors.New("storage: not found")

var (
	blockMagicV2 = []byte("ONXBLK02")

	keyPrefixBlock   = []byte("b:")  // "b:" + 32-byte hash   → canonical binary Block
	keyPrefixHeight  = []byte("h:")  // "h:" + 8-byte height  → 32-byte block hash
	keyPrefixTxLoc   = []byte("tx:") // "tx:" + 32-byte txHash → blockHash[32] || height[8] || txIdx[4]
	keyPrefixReceipt = []byte("rx:") // "rx:" + 32-byte txHash → canonical binary TxReceipt
	keyTip           = []byte("tip")
	keySchemaVersion = []byte("meta:schema_version")
)

const (
	maxStoredTxsPerBlock      = 100_000
	maxStoredEvidencePerBlock = 4096
	maxStoredBlobBytes        = 16 * 1024 * 1024 // 16 MiB cap on any single var-length stored field
)

// TxReceipt records the committed execution outcome of a single transaction.
type TxReceipt struct {
	TxHash       [crypto.HashSize]byte
	BlockHash    [crypto.HashSize]byte
	BlockHeight  uint64
	TxIndex      uint32
	GasUsed      uint64
	FeeCollected uint64
	BurnedFee    uint64
	ValidatorTip uint64
	Success      bool
	Error        string
	ReturnData   []byte
}

// BlockStore persists and retrieves blocks, tx locations, receipts, and tip pointers.
type BlockStore struct{ db *DB }

// NewBlockStore wraps db in a BlockStore.
func NewBlockStore(db *DB) *BlockStore { return &BlockStore{db: db} }

// DB returns the underlying storage handle.
func (s *BlockStore) DB() *DB { return s.db }

// HasTip reports whether an explicit chain tip (including height 0 genesis) has been persisted.
func (s *BlockStore) HasTip() (bool, error) {
	return s.db.Has(keyTip)
}

func (s *BlockStore) getSchemaVersion() (uint32, bool, error) {
	raw, err := s.db.Get(keySchemaVersion)
	if err != nil || raw == nil {
		return 0, false, err
	}
	if len(raw) != 4 {
		return 0, false, fmt.Errorf("storage: corrupt schema version record length %d", len(raw))
	}
	return binary.BigEndian.Uint32(raw), true, nil
}

func (s *BlockStore) setSchemaVersion(v uint32) error {
	var b4 [4]byte
	binary.BigEndian.PutUint32(b4[:], v)
	return s.db.PutSync(keySchemaVersion, b4[:])
}

// PutBlock writes a block, its height index, and transaction lookup indexes atomically.
func (s *BlockStore) PutBlock(blk *core.Block) error {
	return s.PutBlockWithReceipts(blk, nil)
}

// PutBlockWithReceipts writes a block, height index, transaction indexes, and receipts atomically with fsync.
func (s *BlockStore) PutBlockWithReceipts(blk *core.Block, receipts []*TxReceipt) error {
	if blk == nil {
		return errors.New("storage: cannot persist nil block")
	}
	data, err := encodeBlock(blk)
	if err != nil {
		return err
	}
	batch := s.db.NewBatch()
	batch.Put(blockKey(blk.Hash), data)
	batch.Put(heightKey(blk.Header.Height), blk.Hash[:])

	for i, tx := range blk.Txs {
		if tx == nil {
			continue
		}
		batch.Put(txKey(tx.Hash), encodeTxLocation(blk.Hash, blk.Header.Height, uint32(i))) // #nosec G115 -- block tx count bounded
	}
	for _, rcpt := range receipts {
		if rcpt == nil {
			continue
		}
		batch.Put(receiptKey(rcpt.TxHash), encodeReceipt(rcpt))
	}
	var verBuf [4]byte
	binary.BigEndian.PutUint32(verBuf[:], CurrentStorageSchemaVersion)
	batch.Put(keySchemaVersion, verBuf[:])

	return s.db.WriteSync(batch)
}

// UpdateTip atomically records height + hash as the chain tip with fsync.
func (s *BlockStore) UpdateTip(height uint64, hash [crypto.HashSize]byte) error {
	buf := make([]byte, 8+crypto.HashSize)
	binary.BigEndian.PutUint64(buf[:8], height)
	copy(buf[8:], hash[:])
	return s.db.PutSync(keyTip, buf)
}

// GetTip returns the persisted chain tip (height, hash).
// Returns (0, zero, nil) when the database is empty.
func (s *BlockStore) GetTip() (height uint64, hash [crypto.HashSize]byte, err error) {
	val, err := s.db.Get(keyTip)
	if err != nil || val == nil {
		return 0, [crypto.HashSize]byte{}, err
	}
	if len(val) != 8+crypto.HashSize {
		return 0, [crypto.HashSize]byte{}, fmt.Errorf("storage: corrupt tip record length %d", len(val))
	}
	height = binary.BigEndian.Uint64(val[:8])
	copy(hash[:], val[8:])
	return height, hash, nil
}

// GetBlock retrieves a block by its hash.
func (s *BlockStore) GetBlock(hash [crypto.HashSize]byte) (*core.Block, error) {
	val, err := s.db.Get(blockKey(hash))
	if err != nil {
		return nil, err
	}
	if val == nil {
		return nil, ErrNotFound
	}
	return decodeBlock(val)
}

// GetBlockByHeight retrieves a block by height.
func (s *BlockStore) GetBlockByHeight(height uint64) (*core.Block, error) {
	hashBytes, err := s.db.Get(heightKey(height))
	if err != nil {
		return nil, err
	}
	if hashBytes == nil {
		return nil, ErrNotFound
	}
	if len(hashBytes) != crypto.HashSize {
		return nil, fmt.Errorf("storage: corrupt height index hash length %d", len(hashBytes))
	}
	var hash [crypto.HashSize]byte
	copy(hash[:], hashBytes)
	return s.GetBlock(hash)
}

// HasBlock reports whether a block with hash is stored.
func (s *BlockStore) HasBlock(hash [crypto.HashSize]byte) (bool, error) {
	return s.db.Has(blockKey(hash))
}

// GetTransaction resolves txHash in O(1) via the transaction index and loads it from its block.
func (s *BlockStore) GetTransaction(txHash [crypto.HashSize]byte) (*core.Transaction, uint64, error) {
	loc, err := s.db.Get(txKey(txHash))
	if err != nil {
		return nil, 0, err
	}
	if loc == nil {
		return nil, 0, ErrNotFound
	}
	blkHash, height, idx, err := decodeTxLocation(loc)
	if err != nil {
		return nil, 0, err
	}
	blk, err := s.GetBlock(blkHash)
	if err != nil {
		return nil, 0, err
	}
	if int(idx) >= len(blk.Txs) {
		return nil, 0, fmt.Errorf("storage: tx index %d out of bounds in block %d", idx, height)
	}
	tx := blk.Txs[idx]
	if tx == nil || tx.Hash != txHash {
		return nil, 0, errors.New("storage: tx hash mismatch at indexed position")
	}
	return tx, height, nil
}

// GetReceipt retrieves a stored transaction execution receipt in O(1).
func (s *BlockStore) GetReceipt(txHash [crypto.HashSize]byte) (*TxReceipt, error) {
	raw, err := s.db.Get(receiptKey(txHash))
	if err != nil {
		return nil, err
	}
	if raw == nil {
		return nil, ErrNotFound
	}
	return decodeReceipt(raw)
}

// Migrate upgrades legacy schema v0/v1 databases (including gob blocks) to schema v2
// with canonical binary block encoding and O(1) tx/height indexes, refusing downgrades.
func (s *BlockStore) Migrate() error {
	ver, hasVer, err := s.getSchemaVersion()
	if err != nil {
		return err
	}
	if hasVer {
		if ver > CurrentStorageSchemaVersion {
			return fmt.Errorf("storage: database schema version %d is newer than supported %d (refusing unsafe downgrade)", ver, CurrentStorageSchemaVersion)
		}
		if ver == CurrentStorageSchemaVersion {
			return nil
		}
	}

	batch := s.db.NewBatch()
	err = s.db.IterPrefix(keyPrefixBlock, func(key, val []byte) error {
		var blk *core.Block
		var err error
		if bytes.HasPrefix(val, blockMagicV2) {
			blk, err = decodeBlock(val)
		} else {
			blk, err = decodeBlockLegacyGob(val)
		}
		if err != nil {
			return fmt.Errorf("migrate block %x: %w", key[len(keyPrefixBlock):], err)
		}
		reencoded, err := encodeBlock(blk)
		if err != nil {
			return err
		}
		batch.Put(blockKey(blk.Hash), reencoded)
		batch.Put(heightKey(blk.Header.Height), blk.Hash[:])
		for i, tx := range blk.Txs {
			if tx != nil {
				batch.Put(txKey(tx.Hash), encodeTxLocation(blk.Hash, blk.Header.Height, uint32(i))) // #nosec G115 -- block tx count bounded
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	var verBuf [4]byte
	binary.BigEndian.PutUint32(verBuf[:], CurrentStorageSchemaVersion)
	batch.Put(keySchemaVersion, verBuf[:])
	return s.db.WriteSync(batch)
}

// RebuildIndexes scans every persisted block header and rebuilds height->hash and tx->location indexes.
func (s *BlockStore) RebuildIndexes() error {
	batch := s.db.NewBatch()
	err := s.db.IterPrefix(keyPrefixBlock, func(_, val []byte) error {
		blk, err := decodeBlock(val)
		if err != nil {
			return err
		}
		if err := blk.ValidateBasic(); err != nil {
			return fmt.Errorf("corrupt block at height %d during reindex: %w", blk.Header.Height, err)
		}
		batch.Put(heightKey(blk.Header.Height), blk.Hash[:])
		for i, tx := range blk.Txs {
			if tx != nil {
				batch.Put(txKey(tx.Hash), encodeTxLocation(blk.Hash, blk.Header.Height, uint32(i))) // #nosec G115 -- block tx count bounded
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return s.db.WriteSync(batch)
}

// VerifyChainIntegrity validates contiguous block storage from genesis (0) through persisted tip,
// verifying header hash integrity and PrevHash chain linkage.
func (s *BlockStore) VerifyChainIntegrity() error {
	hasTip, err := s.HasTip()
	if err != nil {
		return err
	}
	if !hasTip {
		return nil
	}
	tipH, tipHash, err := s.GetTip()
	if err != nil {
		return err
	}
	var prevHash [crypto.HashSize]byte
	for h := uint64(0); h <= tipH; h++ {
		blk, err := s.GetBlockByHeight(h)
		if err != nil {
			return fmt.Errorf("missing or corrupt block at height %d: %w", h, err)
		}
		if blk.Header.Height != h {
			return fmt.Errorf("height mismatch at index %d: block claims %d", h, blk.Header.Height)
		}
		if err := blk.ValidateBasic(); err != nil {
			return fmt.Errorf("block validation failed at height %d: %w", h, err)
		}
		if h > 0 && blk.Header.PrevHash != prevHash {
			return fmt.Errorf("broken PrevHash link at height %d", h)
		}
		prevHash = blk.Hash
	}
	if prevHash != tipHash {
		return fmt.Errorf("tip hash mismatch: expected %x, chain ended at %x", tipHash[:8], prevHash[:8])
	}
	return nil
}

// ─────────────────────────────────────────────────────────────────────────────
// Key constructors & bounded binary codecs
// ─────────────────────────────────────────────────────────────────────────────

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
