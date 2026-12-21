package storage

import (
	"encoding/binary"
	"errors"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/syndtr/goleveldb/leveldb"
)

var (
	keyPrefixAddrTx = []byte("atx:") // "atx:" + addr[32] + height[8] + txIdx[4] → txHash[32]
	errStopIter     = errors.New("stop")
)

const (
	defaultAddressTxLimit = 25
	maxAddressTxLimit     = 100
)

// IndexedTx wraps a persisted transaction with its committed block metadata and optional receipt.
type IndexedTx struct {
	Tx          *core.Transaction
	BlockHeight uint64
	BlockHash   [crypto.HashSize]byte
	Timestamp   int64
	Receipt     *TxReceipt
}

func addrTxPrefix(addr [crypto.AddressSize]byte) []byte {
	k := make([]byte, len(keyPrefixAddrTx)+crypto.AddressSize)
	copy(k, keyPrefixAddrTx)
	copy(k[len(keyPrefixAddrTx):], addr[:])
	return k
}

func addrTxKey(addr [crypto.AddressSize]byte, height uint64, idx uint32) []byte {
	k := make([]byte, len(keyPrefixAddrTx)+crypto.AddressSize+8+4)
	off := 0
	copy(k[off:], keyPrefixAddrTx)
	off += len(keyPrefixAddrTx)
	copy(k[off:], addr[:])
	off += crypto.AddressSize
	binary.BigEndian.PutUint64(k[off:off+8], height)
	off += 8
	binary.BigEndian.PutUint32(k[off:off+4], idx)
	return k
}

func putBlockAddressIndexes(batch *leveldb.Batch, blk *core.Block) {
	if batch == nil || blk == nil {
		return
	}
	for i, tx := range blk.Txs {
		if tx == nil {
			continue
		}
		idx := uint32(i) // #nosec G115 -- block tx count bounded
		batch.Put(addrTxKey(tx.From, blk.Header.Height, idx), tx.Hash[:])
		if tx.To != tx.From {
			batch.Put(addrTxKey(tx.To, blk.Header.Height, idx), tx.Hash[:])
		}
	}
}

func deleteBlockAddressIndexes(batch *leveldb.Batch, blk *core.Block) {
	if batch == nil || blk == nil {
		return
	}
	for i, tx := range blk.Txs {
		if tx == nil {
			continue
		}
		idx := uint32(i) // #nosec G115 -- block tx count bounded
		batch.Delete(addrTxKey(tx.From, blk.Header.Height, idx))
		if tx.To != tx.From {
			batch.Delete(addrTxKey(tx.To, blk.Header.Height, idx))
		}
	}
}

func (s *BlockStore) loadIndexedTx(txHash [crypto.HashSize]byte) *IndexedTx {
	tx, blkH, err := s.GetTransaction(txHash)
	if err != nil || tx == nil {
		return nil
	}
	item := &IndexedTx{
		Tx:          tx,
		BlockHeight: blkH,
	}
	if blk, bErr := s.GetBlockByHeight(blkH); bErr == nil && blk != nil {
		item.BlockHash = blk.Hash
		item.Timestamp = blk.Header.Timestamp
	}
	if rcpt, rErr := s.GetReceipt(txHash); rErr == nil && rcpt != nil {
		item.Receipt = rcpt
	}
	return item
}

// GetTransactionsByAddress returns up to limit newest confirmed transactions where
// addr is either the sender (From) or recipient (To).
func (s *BlockStore) GetTransactionsByAddress(addr [crypto.AddressSize]byte, limit int) ([]*IndexedTx, error) {
	if limit <= 0 {
		limit = defaultAddressTxLimit
	}
	if limit > maxAddressTxLimit {
		limit = maxAddressTxLimit
	}

	results := make([]*IndexedTx, 0, limit)
	seen := make(map[[crypto.HashSize]byte]bool, limit)

	err := s.db.IterPrefixReverse(addrTxPrefix(addr), func(_, val []byte) error {
		if len(results) >= limit {
			return errStopIter
		}
		if len(val) != crypto.HashSize {
			return nil
		}
		var txHash [crypto.HashSize]byte
		copy(txHash[:], val)
		if seen[txHash] {
			return nil
		}
		item := s.loadIndexedTx(txHash)
		if item == nil {
			return nil
		}
		seen[txHash] = true
		results = append(results, item)
		if len(results) >= limit {
			return errStopIter
		}
		return nil
	})
	if err != nil && !errors.Is(err, errStopIter) {
		return nil, err
	}
	return results, nil
}
