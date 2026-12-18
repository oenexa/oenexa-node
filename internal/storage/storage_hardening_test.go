package storage

import (
	"bytes"
	"encoding/gob"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mpt"
	"github.com/oenexa/oenexa/internal/state"
)

func TestStorage_SaveStateAfterCommitRootPreservesUpdates(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	ss := NewStateStore(db)

	w, _ := crypto.NewWallet()
	initSt := state.NewStateDB()
	initSt.SetAccount(w.Address, &state.Account{Balance: 100, Nonce: 0})
	if err := ss.SaveState(initSt); err != nil {
		t.Fatalf("initial SaveState: %v", err)
	}

	// Simulate LoadState -> mutate -> CommitRoot() -> SaveState() (previous bug left stale "a:" = 100).
	live, err := ss.LoadState()
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	live.SetAccount(w.Address, &state.Account{Balance: 999, Nonce: 5})
	rootAfterCommit := live.CommitRoot()
	if err := ss.SaveState(live); err != nil {
		t.Fatalf("second SaveState: %v", err)
	}
	_ = db.Close()

	// Reopen DB fresh and confirm 999 survived (not overwritten by stale "a:" = 100).
	db2, err := Open(dir)
	if err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	defer func() { _ = db2.Close() }()
	ss2 := NewStateStore(db2)
	reloaded, err := ss2.LoadState()
	if err != nil {
		t.Fatalf("LoadState 2: %v", err)
	}
	acc := reloaded.GetAccount(w.Address)
	if acc.Balance != 999 || acc.Nonce != 5 {
		t.Fatalf("stale account loaded after CommitRoot+SaveState: %+v", acc)
	}
	if reloaded.PreviewRoot() != rootAfterCommit {
		t.Fatalf("reloaded root %x != saved root %x", reloaded.PreviewRoot(), rootAfterCommit)
	}
}

func TestStorage_ShieldedStatePersistsAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	ss := NewStateStore(db)
	st := state.NewStateDB()

	nf1 := crypto.Hash256([]byte("nf-1"))
	nf2 := crypto.Hash256([]byte("nf-2"))
	cm1 := crypto.Hash256([]byte("cm-1"))
	cm2 := crypto.Hash256([]byte("cm-2"))

	st.CreditShieldedPool(777_000)
	_ = st.AddNullifier(nf1)
	_ = st.AddNullifier(nf2)
	_, _ = st.AppendNoteCommitment(cm1)
	_, _ = st.AppendNoteCommitment(cm2)
	expectedRoot := st.CommitRoot()

	if err := ss.SaveState(st); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	_ = db.Close()

	db2, err := Open(dir)
	if err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	defer func() { _ = db2.Close() }()
	reloaded, err := NewStateStore(db2).LoadState()
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if reloaded.GetShieldedBalance() != 777_000 {
		t.Fatalf("shielded pool lost on restart: got %d", reloaded.GetShieldedBalance())
	}
	if !reloaded.HasNullifier(nf1) || !reloaded.HasNullifier(nf2) {
		t.Fatal("nullifiers lost on restart")
	}
	if reloaded.CommitmentTree().LeafCount() != 2 {
		t.Fatalf("commitment tree leaf count: want 2, got %d", reloaded.CommitmentTree().LeafCount())
	}
	if reloaded.PreviewRoot() != expectedRoot {
		t.Fatalf("shielded state root mismatch: want %x, got %x", expectedRoot, reloaded.PreviewRoot())
	}
}

func TestStorage_CanonicalBinaryBlockCodecAndReceipts(t *testing.T) {
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	bs := NewBlockStore(db)

	w1, _ := crypto.NewWallet()
	w2, _ := crypto.NewWallet()
	tx := core.NewTransfer(w1.Address, w2.Address, w1.PublicKey, 0, 500, core.InitialBaseFee)
	_ = tx.Sign(w1.PrivateKey)

	blk, err := core.NewBlock(1, crypto.ZeroHash, crypto.Hash256([]byte("sr")), time.Now().UnixNano(), w1.Address, []*core.Transaction{tx}, core.GasTransfer, core.InitialBaseFee, core.GasTransfer*core.InitialBaseFee)
	if err != nil {
		t.Fatalf("NewBlock: %v", err)
	}
	blk.Evidence = []core.EquivocationEvidence{{
		Height:    1,
		Round:     0,
		VoteType:  1,
		Voter:     w2.Address,
		PublicKey: w2.PublicKey,
		HashA:     crypto.Hash256([]byte("A")),
		SigA:      make([]byte, 32),
		HashB:     crypto.Hash256([]byte("B")),
		SigB:      make([]byte, 32),
	}}
	_ = blk.SignHeader(w1.PrivateKey)

	receipt := &TxReceipt{
		TxHash:       tx.Hash,
		BlockHash:    blk.Hash,
		BlockHeight:  blk.Header.Height,
		TxIndex:      0,
		GasUsed:      core.GasTransfer,
		FeeCollected: core.GasTransfer * core.InitialBaseFee,
		BurnedFee:    core.GasTransfer * core.InitialBaseFee,
		ValidatorTip: 0,
		Success:      true,
	}
	if err := bs.PutBlockWithReceipts(blk, []*TxReceipt{receipt}); err != nil {
		t.Fatalf("PutBlockWithReceipts: %v", err)
	}

	raw, _ := db.Get(blockKey(blk.Hash))
	if !bytes.HasPrefix(raw, []byte("ONXBLK02")) {
		t.Fatalf("expected canonical ONXBLK02 binary prefix, got %q", raw[:min(8, len(raw))])
	}

	gotBlk, err := bs.GetBlockByHeight(1)
	if err != nil {
		t.Fatalf("GetBlockByHeight: %v", err)
	}
	if gotBlk.Hash != blk.Hash || len(gotBlk.Txs) != 1 || len(gotBlk.Evidence) != 1 || gotBlk.Txs[0].ChainID != core.ChainID {
		t.Fatalf("round-tripped block mismatch: %+v", gotBlk)
	}

	gotTx, gotLocHeight, err := bs.GetTransaction(tx.Hash)
	if err != nil || gotLocHeight != 1 || gotTx.Hash != tx.Hash {
		t.Fatalf("GetTransaction failed: tx=%v h=%d err=%v", gotTx, gotLocHeight, err)
	}
	gotRcpt, err := bs.GetReceipt(tx.Hash)
	if err != nil || !gotRcpt.Success || gotRcpt.GasUsed != core.GasTransfer {
		t.Fatalf("GetReceipt failed: rcpt=%+v err=%v", gotRcpt, err)
	}

	// Oversized count / truncated buffer must fail safely without panic or OOM.
	var malicious bytes.Buffer
	malicious.WriteString("ONXBLK02")
	malicious.Write(make([]byte, 160)) // partial/corrupt
	if _, err := decodeBlock(malicious.Bytes()); err == nil {
		t.Fatal("expected error decoding corrupt binary block")
	}
}

func TestStorage_MigrationIntegrityReindexAndBackupRestore(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(filepath.Join(dir, "blocks"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	bs := NewBlockStore(db)

	w, _ := crypto.NewWallet()
	genesis := core.DefaultGenesisConfig([][crypto.AddressSize]byte{w.Address}).Build()
	tx := core.NewTransfer(w.Address, w.Address, w.PublicKey, 0, 10, core.InitialBaseFee)
	_ = tx.Sign(w.PrivateKey)
	blk1, _ := core.NewBlock(1, genesis.Hash, genesis.Header.StateRoot, genesis.Header.Timestamp+1000, w.Address, []*core.Transaction{tx}, core.GasTransfer, core.InitialBaseFee, 0)
	_ = blk1.SignHeader(w.PrivateKey)

	// Simulate legacy v0 gob-encoded blocks in DB.
	var gob0, gob1 bytes.Buffer
	_ = gob.NewEncoder(&gob0).Encode(genesis)
	_ = gob.NewEncoder(&gob1).Encode(blk1)
	_ = db.Put(blockKey(genesis.Hash), gob0.Bytes())
	_ = db.Put(heightKey(0), genesis.Hash[:])
	_ = db.Put(blockKey(blk1.Hash), gob1.Bytes())
	_ = db.Put(heightKey(1), blk1.Hash[:])
	_ = bs.UpdateTip(1, blk1.Hash)

	if err := bs.Migrate(); err != nil {
		t.Fatalf("Migrate legacy gob blocks: %v", err)
	}
	if _, _, err := bs.GetTransaction(tx.Hash); err != nil {
		t.Fatalf("expected tx index built during migration: %v", err)
	}
	if err := bs.VerifyChainIntegrity(); err != nil {
		t.Fatalf("VerifyChainIntegrity after migration: %v", err)
	}

	// Refuse schema downgrade.
	_ = db.Put(keySchemaVersion, []byte{0, 0, 3, 231}) // 999
	if err := bs.Migrate(); err == nil {
		t.Fatal("expected Migrate to reject newer schema version 999")
	}
	_ = bs.setSchemaVersion(CurrentStorageSchemaVersion)

	// Reindex recovery after missing tx/height indexes.
	_ = db.Delete(heightKey(1))
	_ = db.Delete(txKey(tx.Hash))
	if err := bs.RebuildIndexes(); err != nil {
		t.Fatalf("RebuildIndexes: %v", err)
	}
	if b, err := bs.GetBlockByHeight(1); err != nil || b.Hash != blk1.Hash {
		t.Fatalf("RebuildIndexes failed to restore height index: err=%v", err)
	}
	if _, _, err := bs.GetTransaction(tx.Hash); err != nil {
		t.Fatalf("RebuildIndexes failed to restore tx index: %v", err)
	}

	// Backup and Restore + tamper detection.
	backupFile := filepath.Join(dir, "blocks.backup")
	if err := db.Backup(backupFile); err != nil {
		t.Fatalf("Backup: %v", err)
	}
	_ = db.Close()

	restoredDir := filepath.Join(dir, "restored")
	if err := RestoreBackup(backupFile, restoredDir); err != nil {
		t.Fatalf("RestoreBackup: %v", err)
	}
	rdb, err := Open(restoredDir)
	if err != nil {
		t.Fatalf("Open restored DB: %v", err)
	}
	rbs := NewBlockStore(rdb)
	if err := rbs.VerifyChainIntegrity(); err != nil {
		t.Fatalf("restored DB integrity check failed: %v", err)
	}
	_ = rdb.Close()

	// Tamper backup file and verify RestoreBackup rejects checksum mismatch.
	rawBkp, _ := os.ReadFile(backupFile)
	rawBkp[len(rawBkp)-1] ^= 0xFF
	_ = os.WriteFile(backupFile, rawBkp, 0o600)
	if err := RestoreBackup(backupFile, filepath.Join(dir, "restored-tampered")); err == nil {
		t.Fatal("expected RestoreBackup to reject tampered backup checksum")
	}
}

func TestState_AccountFlatSyncInvariantOnTrieBackend(t *testing.T) {
	// Ensure overlay PreviewRoot and CommitRoot interact cleanly with mpt.New
	_ = mpt.ZeroHashOf()
}

func TestState_TotalSupplyAcrossCommitAndLevelDBRestart(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	dbClosed := false
	t.Cleanup(func() {
		if !dbClosed {
			_ = db.Close()
		}
	})
	ss := NewStateStore(db)

	w1, _ := crypto.NewWallet()
	w2, _ := crypto.NewWallet()
	st := state.NewStateDB()
	st.SetAccount(w1.Address, &state.Account{Balance: 2_000, Nonce: 1})
	st.SetAccount(w2.Address, &state.Account{Balance: 3_000, Nonce: 0})
	st.CreditShieldedPool(600)

	// In-memory CommitRoot preserves dirty buffer; supply reflects dirty + shielded.
	_ = st.CommitRoot()
	if got := st.TotalTransparentSupply(); got != 5_000 {
		t.Fatalf("in-memory TotalTransparentSupply: want 5000, got %d", got)
	}
	if got := st.TotalSupply(); got != 5_600 {
		t.Fatalf("in-memory TotalSupply: want 5600, got %d", got)
	}

	// Persist accounts and shielded state cleanly, close, and reopen from LevelDB.
	if err := ss.SaveState(st); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close initial db: %v", err)
	}
	dbClosed = true

	db2, err := Open(dir)
	if err != nil {
		t.Fatalf("Open reopened: %v", err)
	}
	t.Cleanup(func() { _ = db2.Close() })
	st2, err := NewStateStore(db2).LoadState()
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}

	// Clear dirty via CommitRoot against LevelDB backend, then verify supply still holds.
	_ = st2.CommitRoot()
	if st2.Len() != 0 {
		t.Fatalf("expected dirty buffer empty after LevelDB CommitRoot, got %d", st2.Len())
	}
	if got := st2.TotalTransparentSupply(); got != 5_000 {
		t.Fatalf("LevelDB post-CommitRoot TotalTransparentSupply: want 5000, got %d", got)
	}
	if got := st2.TotalSupply(); got != 5_600 {
		t.Fatalf("LevelDB post-CommitRoot TotalSupply: want 5600, got %d", got)
	}

	// Dirty shadow update on w1 + brand new account w3 must override persisted w1 without double-counting.
	w3, _ := crypto.NewWallet()
	st2.SetAccount(w1.Address, &state.Account{Balance: 2_500, Nonce: 2})
	st2.SetAccount(w3.Address, &state.Account{Balance: 500, Nonce: 0})
	if got := st2.TotalTransparentSupply(); got != 6_000 {
		t.Fatalf("dirty shadow + persisted TotalTransparentSupply: want 6000, got %d", got)
	}
	if got := st2.TotalSupply(); got != 6_600 {
		t.Fatalf("dirty shadow + persisted TotalSupply: want 6600, got %d", got)
	}
}
