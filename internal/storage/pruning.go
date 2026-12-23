package storage

import (
	"encoding/binary"
	"fmt"

	"github.com/oenexa/oenexa/internal/crypto"
)

var keyPrunedBelow = []byte("meta:pruned_below")

// PrunedBelow returns the lowest historical block height (> 0) guaranteed to remain
// contiguous on disk. Returns 0 when operating in full archive mode without pruning.
func (s *BlockStore) PrunedBelow() (uint64, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	raw, err := s.db.Get(keyPrunedBelow)
	if err != nil {
		return 0, err
	}
	if len(raw) == 0 {
		return 0, nil
	}
	if len(raw) != 8 {
		return 0, fmt.Errorf("storage: corrupt pruned_below record length %d", len(raw))
	}
	return binary.BigEndian.Uint64(raw), nil
}

// SetPrunedBelow records height as the lowest contiguous post-genesis block height
// (never regressing below an existing higher pruned boundary).
func (s *BlockStore) SetPrunedBelow(height uint64) error {
	if s == nil || s.db == nil || height <= 1 {
		return nil
	}
	prev, err := s.PrunedBelow()
	if err != nil {
		return err
	}
	if prev >= height {
		return nil
	}
	var b8 [8]byte
	binary.BigEndian.PutUint64(b8[:], height)
	return s.db.PutSync(keyPrunedBelow, b8[:])
}

// PruneOldBlocks removes historical block bodies, height indexes, tx locations, and
// receipt records strictly in [1 .. keepTip-retainBlocks], always preserving genesis (height 0)
// and the most recent retainBlocks blocks.
func (s *BlockStore) PruneOldBlocks(retainBlocks uint64) (int, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	if retainBlocks == 0 {
		retainBlocks = 1
	}
	hasTip, err := s.HasTip()
	if err != nil || !hasTip {
		return 0, err
	}
	tipH, _, err := s.GetTip()
	if err != nil {
		return 0, err
	}
	if tipH < retainBlocks {
		return 0, nil
	}
	cutoff := tipH + 1 - retainBlocks
	if cutoff <= 1 {
		return 0, nil
	}

	prevPruned, err := s.PrunedBelow()
	if err != nil {
		return 0, err
	}
	startH := uint64(1)
	if prevPruned > startH {
		startH = prevPruned
	}
	if startH >= cutoff {
		return 0, nil
	}

	pruned := 0
	const batchLimit = 256
	for h := startH; h < cutoff; {
		end := h + batchLimit
		if end > cutoff {
			end = cutoff
		}
		batch := s.db.NewBatch()
		for cur := h; cur < end; cur++ {
			hk := heightKey(cur)
			rawHash, err := s.db.Get(hk)
			if err != nil {
				return pruned, err
			}
			if len(rawHash) == crypto.HashSize {
				var blkHash [crypto.HashSize]byte
				copy(blkHash[:], rawHash)
				if blk, gErr := s.GetBlock(blkHash); gErr == nil && blk != nil {
					for _, tx := range blk.Txs {
						if tx != nil {
							batch.Delete(txKey(tx.Hash))
							batch.Delete(receiptKey(tx.Hash))
						}
					}
					deleteBlockAddressIndexes(batch, blk)
				}
				batch.Delete(blockKey(blkHash))
			}
			batch.Delete(hk)
			pruned++
		}
		var b8 [8]byte
		binary.BigEndian.PutUint64(b8[:], end)
		batch.Put(keyPrunedBelow, b8[:])
		if err := s.db.WriteSync(batch); err != nil {
			return pruned, fmt.Errorf("prune batch [%d..%d): %w", h, end, err)
		}
		h = end
	}

	if pruned > 0 {
		_ = s.db.Compact()
	}
	return pruned, nil
}
