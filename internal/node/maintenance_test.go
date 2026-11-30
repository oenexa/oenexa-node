package node

import (
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/state"
)

func TestBuildReceipts_MissingResultFailsClosed(t *testing.T) {
	w, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}
	tx := core.NewTransfer(w.Address, w.Address, w.PublicKey, 0, 1, core.MinGasPrice)
	if err := tx.Sign(w.PrivateKey); err != nil {
		t.Fatal(err)
	}
	blk, err := core.NewBlock(1, crypto.ZeroHash, crypto.ZeroHash, time.Now().UnixNano(),
		w.Address, []*core.Transaction{tx}, core.GasTransfer, core.InitialBaseFee, 0)
	if err != nil {
		t.Fatal(err)
	}

	receipts := BuildReceipts(blk, nil)
	if len(receipts) != 1 {
		t.Fatalf("want 1 receipt, got %d", len(receipts))
	}
	if receipts[0].Success {
		t.Fatal("missing execution result must not produce a successful receipt")
	}
	if receipts[0].Error == "" {
		t.Fatal("missing execution result must be recorded in the receipt")
	}

	receipts = BuildReceipts(blk, []*state.TxResult{{Success: true}})
	if !receipts[0].Success || receipts[0].Error != "" {
		t.Fatalf("successful result should produce a clean receipt: %+v", receipts[0])
	}
}
