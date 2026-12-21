package storage_test

import (
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/storage"
)

func TestBlockStore_AddressTransactionIndexAndRebuild(t *testing.T) {
	db, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = db.Close() }()

	bs := storage.NewBlockStore(db)
	alice, err := crypto.NewWallet()
	if err != nil {
		t.Fatalf("alice wallet: %v", err)
	}
	bob, err := crypto.NewWallet()
	if err != nil {
		t.Fatalf("bob wallet: %v", err)
	}

	gen := core.DefaultGenesisConfig([][crypto.AddressSize]byte{alice.Address}).Build()
	if err := bs.PutBlock(gen); err != nil {
		t.Fatalf("put genesis: %v", err)
	}

	tx1 := core.NewTransfer(alice.Address, bob.Address, alice.PublicKey, 0, 10*core.OneONXC, core.InitialBaseFee)
	tx1.Data = []byte("pi_merchant_001")
	if err := tx1.Sign(alice.PrivateKey); err != nil {
		t.Fatalf("sign tx1: %v", err)
	}
	blk1, err := core.NewBlock(1, gen.Hash, crypto.ZeroHash, time.Now().Unix(), alice.Address, []*core.Transaction{tx1}, core.GasTransfer, core.InitialBaseFee, core.GasTransfer*core.InitialBaseFee)
	if err != nil {
		t.Fatalf("new block 1: %v", err)
	}
	rcpt1 := &storage.TxReceipt{TxHash: tx1.Hash, BlockHash: blk1.Hash, BlockHeight: 1, TxIndex: 0, GasUsed: core.GasTransfer, Success: true}
	if err := bs.PutBlockWithReceipts(blk1, []*storage.TxReceipt{rcpt1}); err != nil {
		t.Fatalf("put block 1: %v", err)
	}

	tx2 := core.NewTransfer(alice.Address, alice.Address, alice.PublicKey, 1, 5*core.OneONXC, core.InitialBaseFee)
	tx2.Data = []byte("pi_self_002")
	if err := tx2.Sign(alice.PrivateKey); err != nil {
		t.Fatalf("sign tx2: %v", err)
	}
	blk2, err := core.NewBlock(2, blk1.Hash, crypto.ZeroHash, time.Now().Unix()+2, alice.Address, []*core.Transaction{tx2}, core.GasTransfer, core.InitialBaseFee, core.GasTransfer*core.InitialBaseFee)
	if err != nil {
		t.Fatalf("new block 2: %v", err)
	}
	rcpt2 := &storage.TxReceipt{TxHash: tx2.Hash, BlockHash: blk2.Hash, BlockHeight: 2, TxIndex: 0, GasUsed: core.GasTransfer, Success: true}
	if err := bs.PutBlockWithReceipts(blk2, []*storage.TxReceipt{rcpt2}); err != nil {
		t.Fatalf("put block 2: %v", err)
	}

	aliceTxs, err := bs.GetTransactionsByAddress(alice.Address, 10)
	if err != nil {
		t.Fatalf("alice txs: %v", err)
	}
	if len(aliceTxs) != 2 {
		t.Fatalf("expected 2 alice txs, got %d", len(aliceTxs))
	}
	if aliceTxs[0].Tx.Hash != tx2.Hash || aliceTxs[0].BlockHeight != 2 {
		t.Fatalf("expected newest tx2 first, got height=%d", aliceTxs[0].BlockHeight)
	}
	if aliceTxs[1].Tx.Hash != tx1.Hash || string(aliceTxs[1].Tx.Data) != "pi_merchant_001" {
		t.Fatalf("expected tx1 second with preserved memo")
	}

	bobTxs, err := bs.GetTransactionsByAddress(bob.Address, 10)
	if err != nil {
		t.Fatalf("bob txs: %v", err)
	}
	if len(bobTxs) != 1 || bobTxs[0].Tx.Hash != tx1.Hash {
		t.Fatalf("expected 1 inbound tx for bob, got %d", len(bobTxs))
	}

	// Limit=1 returns only newest entry
	limited, err := bs.GetTransactionsByAddress(alice.Address, 1)
	if err != nil || len(limited) != 1 || limited[0].Tx.Hash != tx2.Hash {
		t.Fatalf("limit=1 failed: len=%d err=%v", len(limited), err)
	}

	// RebuildIndexes preserves address lookups cleanly
	if err := bs.RebuildIndexes(); err != nil {
		t.Fatalf("rebuild indexes: %v", err)
	}
	rebuilt, err := bs.GetTransactionsByAddress(bob.Address, 5)
	if err != nil || len(rebuilt) != 1 || rebuilt[0].Tx.Hash != tx1.Hash {
		t.Fatalf("rebuilt bob lookup failed: len=%d err=%v", len(rebuilt), err)
	}
}
