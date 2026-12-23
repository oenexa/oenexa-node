package storage

import (
	"errors"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/state"
)

func TestPhase6_StateSnapshotExportVerifyAndTamperRejection(t *testing.T) {
	srcDir := t.TempDir()
	bdbSrc, _ := Open(srcDir + "/blocks")
	sdbSrc, _ := Open(srcDir + "/state")
	defer func() { _ = bdbSrc.Close(); _ = sdbSrc.Close() }()

	bsSrc := NewBlockStore(bdbSrc)
	ssSrc := NewStateStore(sdbSrc)

	valW, _ := crypto.NewWallet()
	userW, _ := crypto.NewWallet()
	contractAddr := [crypto.AddressSize]byte{0x44}
	wasmCode := []byte{0x00, 'a', 's', 'm', 0x01, 0x00, 0x00, 0x00}
	codeHash := crypto.Hash256(wasmCode)

	st := state.NewStateDB()
	st.SetAccount(valW.Address, &state.Account{Balance: 9_000_000 * core.OneONXC, Nonce: 2})
	st.SetAccount(userW.Address, &state.Account{Balance: 123_456, Nonce: 1})
	st.SetAccount(contractAddr, &state.Account{Balance: 500, CodeHash: codeHash})
	st.SetCode(codeHash, wasmCode)
	st.SetStorage(contractAddr, 7, 42_000)

	root := st.PreviewRoot()
	gen := core.DefaultGenesisConfig([][crypto.AddressSize]byte{valW.Address}).Build()
	blk1, err := core.NewBlock(1, gen.Hash, root, time.Now().UnixNano(), valW.Address, nil, 0, core.InitialBaseFee, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := blk1.SignHeader(valW.PrivateKey); err != nil {
		t.Fatal(err)
	}

	if err := bsSrc.PutBlock(gen); err != nil {
		t.Fatal(err)
	}
	if err := bsSrc.PutBlock(blk1); err != nil {
		t.Fatal(err)
	}
	if err := bsSrc.UpdateTip(1, blk1.Hash); err != nil {
		t.Fatal(err)
	}
	if err := ssSrc.SaveState(st); err != nil {
		t.Fatal(err)
	}
	if err := ssSrc.SaveConsensusSnapshot([]byte(`{"validator_set":{"powers":{"k":1}}}`)); err != nil {
		t.Fatal(err)
	}

	bundle, err := ExportStateSnapshot(bsSrc, ssSrc)
	if err != nil {
		t.Fatalf("ExportStateSnapshot: %v", err)
	}
	if bundle.Height != 1 || len(bundle.Accounts) < 3 || len(bundle.Bytecodes) != 1 || len(bundle.StorageLeaves) != 1 {
		t.Fatalf("unexpected exported bundle summary: h=%d accts=%d codes=%d storage=%d",
			bundle.Height, len(bundle.Accounts), len(bundle.Bytecodes), len(bundle.StorageLeaves))
	}

	// Tampered account balance must fail cryptographic StateRoot verification cleanly.
	tampered := *bundle
	tampered.Accounts = append([]SnapshotAccount(nil), bundle.Accounts...)
	badAcct := *tampered.Accounts[0].Account
	badAcct.Balance++
	tampered.Accounts[0].Account = &badAcct
	if _, err := VerifyStateSnapshotBundle(&tampered, nil); err == nil {
		t.Fatal("expected tampered account balance to fail StateRoot check")
	}

	// Apply valid snapshot into fresh destination stores.
	dstDir := t.TempDir()
	bdbDst, _ := Open(dstDir + "/blocks")
	sdbDst, _ := Open(dstDir + "/state")
	defer func() { _ = bdbDst.Close(); _ = sdbDst.Close() }()
	bsDst := NewBlockStore(bdbDst)
	ssDst := NewStateStore(sdbDst)

	verifySig := func(b *core.Block) error { return b.VerifyValidatorSig(valW.PublicKey) }
	if _, err := ApplyVerifiedStateSnapshot(bsDst, ssDst, bundle, verifySig); err != nil {
		t.Fatalf("ApplyVerifiedStateSnapshot: %v", err)
	}

	tipH, tipHash, err := bsDst.GetTip()
	if err != nil || tipH != 1 || tipHash != blk1.Hash {
		t.Fatalf("imported tip mismatch: h=%d hash=%x err=%v", tipH, tipHash, err)
	}
	loadedSt, err := ssDst.LoadState()
	if err != nil {
		t.Fatalf("LoadState after snapshot apply: %v", err)
	}
	if got := loadedSt.GetStorage(contractAddr, 7); got != 42_000 {
		t.Fatalf("imported contract storage slot 7: want 42000, got %d", got)
	}
	if loadedSt.PreviewRoot() != root {
		t.Fatalf("imported state root mismatch: want %x, got %x", root[:8], loadedSt.PreviewRoot())
	}
}

func TestPhase6_BlockPruningPreservesGenesisAndChainIntegrity(t *testing.T) {
	db, _ := Open(t.TempDir())
	defer func() { _ = db.Close() }()
	bs := NewBlockStore(db)

	valW, _ := crypto.NewWallet()
	recvW, _ := crypto.NewWallet()
	gen := core.DefaultGenesisConfig([][crypto.AddressSize]byte{valW.Address}).Build()
	_ = bs.PutBlock(gen)
	_ = bs.UpdateTip(0, gen.Hash)

	prev := gen
	baseTS := time.Now().UnixNano()
	var prunedTxHash, keptTxHash [crypto.HashSize]byte

	for h := uint64(1); h <= 12; h++ {
		tx := &core.Transaction{
			Version:   1,
			ChainID:   core.ChainID,
			Type:      core.TxTransfer,
			Nonce:     h - 1,
			From:      valW.Address,
			To:        recvW.Address,
			Amount:    100,
			GasLimit:  core.GasTransfer,
			GasPrice:  core.InitialBaseFee,
			Timestamp: baseTS + int64(h),
			PublicKey: valW.PublicKey,
		}
		_ = tx.Sign(valW.PrivateKey)
		if h == 3 {
			prunedTxHash = tx.Hash
		}
		if h == 11 {
			keptTxHash = tx.Hash
		}
		blk, err := core.NewBlock(h, prev.Hash, prev.Header.StateRoot, baseTS+int64(h*1000), valW.Address, []*core.Transaction{tx}, core.GasTransfer, core.InitialBaseFee, core.GasTransfer*core.InitialBaseFee)
		if err != nil {
			t.Fatal(err)
		}
		rcpt := &TxReceipt{TxHash: tx.Hash, BlockHash: blk.Hash, BlockHeight: h, Success: true}
		if err := bs.PutBlockWithReceipts(blk, []*TxReceipt{rcpt}); err != nil {
			t.Fatal(err)
		}
		_ = bs.UpdateTip(h, blk.Hash)
		prev = blk
	}

	pruned, err := bs.PruneOldBlocks(4) // tip=12, keep 9..12, prune 1..8
	if err != nil {
		t.Fatalf("PruneOldBlocks: %v", err)
	}
	if pruned != 8 {
		t.Fatalf("expected 8 pruned blocks (1..8), got %d", pruned)
	}
	if below, err := bs.PrunedBelow(); err != nil || below != 9 {
		t.Fatalf("PrunedBelow: want 9, got %d (err=%v)", below, err)
	}
	if _, err := bs.GetBlockByHeight(0); err != nil {
		t.Fatalf("genesis height 0 must survive pruning: %v", err)
	}
	if _, err := bs.GetBlockByHeight(5); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for pruned height 5, got %v", err)
	}
	if _, err := bs.GetReceipt(prunedTxHash); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for pruned receipt, got %v", err)
	}
	if _, err := bs.GetBlockByHeight(9); err != nil {
		t.Fatalf("retained block 9 missing: %v", err)
	}
	if rcpt, err := bs.GetReceipt(keptTxHash); err != nil || !rcpt.Success {
		t.Fatalf("kept receipt missing/invalid: %v", err)
	}
	if err := bs.VerifyChainIntegrity(); err != nil {
		t.Fatalf("VerifyChainIntegrity on pruned store failed: %v", err)
	}
	addrTxs, err := bs.GetTransactionsByAddress(valW.Address, 20)
	if err != nil {
		t.Fatalf("GetTransactionsByAddress on pruned store: %v", err)
	}
	if len(addrTxs) != 4 {
		t.Fatalf("expected 4 retained address txs after pruning, got %d", len(addrTxs))
	}
}

func TestPhase7_SnapshotApplySetsPrunedBelowAndVerifyChainIntegrity(t *testing.T) {
	dstDir := t.TempDir()
	bdbDst, _ := Open(dstDir + "/blocks")
	sdbDst, _ := Open(dstDir + "/state")
	defer func() { _ = bdbDst.Close(); _ = sdbDst.Close() }()
	bsDst := NewBlockStore(bdbDst)
	ssDst := NewStateStore(sdbDst)

	valW, _ := crypto.NewWallet()
	st := state.NewStateDB()
	st.SetAccount(valW.Address, &state.Account{Balance: 9_000_000 * core.OneONXC})
	root := st.PreviewRoot()
	gen := core.DefaultGenesisConfig([][crypto.AddressSize]byte{valW.Address}).Build()
	_ = bsDst.PutBlock(gen)

	blk3, err := core.NewBlock(3, crypto.Hash256([]byte("skipped-parent")), root, time.Now().UnixNano(), valW.Address, nil, 0, core.InitialBaseFee, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := blk3.SignHeader(valW.PrivateKey); err != nil {
		t.Fatal(err)
	}
	bundle := &StateSnapshotBundle{
		Version:   SnapshotBundleVersion,
		Height:    3,
		Block:     blk3,
		StateRoot: root,
		Accounts:  []SnapshotAccount{{Address: valW.Address, Account: st.GetAccount(valW.Address)}},
	}
	verifySig := func(b *core.Block) error { return b.VerifyValidatorSig(valW.PublicKey) }
	if _, err := ApplyVerifiedStateSnapshot(bsDst, ssDst, bundle, verifySig); err != nil {
		t.Fatalf("ApplyVerifiedStateSnapshot: %v", err)
	}
	if below, err := bsDst.PrunedBelow(); err != nil || below != 3 {
		t.Fatalf("expected PrunedBelow=3 after snapshot sync, got %d (err=%v)", below, err)
	}
	if err := bsDst.VerifyChainIntegrity(); err != nil {
		t.Fatalf("VerifyChainIntegrity on snapshot-synced store failed: %v", err)
	}
}
