package storage

import (
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

// FuzzBinaryBlockDecode ensures arbitrary or corrupted ONXBLK02 / legacy gob
// block bytes and receipt bytes never trigger panics or unbounded allocations.
func FuzzBinaryBlockDecode(f *testing.F) {
	w, err := crypto.NewWallet()
	if err == nil {
		tx := core.NewTransfer(w.Address, w.Address, w.PublicKey, 0, core.OneONXC, core.InitialBaseFee)
		_ = tx.Sign(w.PrivateKey)
		blk, berr := core.NewBlock(
			1, crypto.ZeroHash, crypto.ZeroHash, time.Now().UnixNano(),
			w.Address, []*core.Transaction{tx}, 21000, core.InitialBaseFee, 0,
		)
		if berr == nil {
			_ = blk.SignHeader(w.PrivateKey)
			if raw, eerr := encodeBlock(blk); eerr == nil {
				f.Add(raw)
			}
			f.Add(encodeReceipt(&TxReceipt{
				TxHash:       tx.Hash,
				BlockHash:    blk.Hash,
				BlockHeight:  1,
				TxIndex:      0,
				GasUsed:      21000,
				FeeCollected: 21000 * core.InitialBaseFee,
				Success:      true,
			}))
		}
	}
	f.Add([]byte("ONXBLK02"))
	f.Add([]byte("ONXBLK02\x00\x00\x00\x01"))
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = decodeBlock(data)
		_, _ = decodeBlockLegacyGob(data)
		_, _ = decodeReceipt(data)
	})
}
