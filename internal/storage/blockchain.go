package storage

import (
	"bytes"
	"encoding/binary"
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
	putBlockAddressIndexes(batch, blk)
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
		putBlockAddressIndexes(batch, blk)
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
		putBlockAddressIndexes(batch, blk)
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
	prunedBelow, err := s.PrunedBelow()
	if err != nil {
		return err
	}
	var prevHash [crypto.HashSize]byte
	for h := uint64(0); h <= tipH; h++ {
		if h > 0 && h < prunedBelow {
			continue
		}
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
		if ((prunedBelow == 0 && h > 0) || h > prunedBelow) && blk.Header.PrevHash != prevHash {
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
