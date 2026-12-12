package storage

import (
	"testing"

	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/state"
)

func TestPhase2_StateStoreSingleBatchCommitAndInMemoryPreserve(t *testing.T) {
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	w1, _ := crypto.NewWallet()
	w2, _ := crypto.NewWallet()
	st := state.NewStateDB()
	if st.HasPersistentBackend() {
		t.Fatal("in-memory NewStateDB must report HasPersistentBackend() == false")
	}
	st.SetAccount(w1.Address, &state.Account{Balance: 500_000, Nonce: 3})
	st.SetAccount(w2.Address, &state.Account{Balance: 125_000, Nonce: 1})
	st.SetStorage(w2.Address, 7, 42)
	expectedRoot := st.CommitRoot()

	// Repeating CommitRoot on in-memory DB must preserve dirty accounts for StateStore.SaveState.
	dirtyCount := 0
	st.ForEach(func(_ [crypto.AddressSize]byte, _ *state.Account) { dirtyCount++ })
	if dirtyCount != 2 {
		t.Fatalf("expected 2 preserved dirty accounts after in-memory CommitRoot, got %d", dirtyCount)
	}

	ss := NewStateStore(db)
	if err := ss.SaveState(st); err != nil {
		t.Fatalf("SaveState: %v", err)
	}

	loaded, err := ss.LoadState()
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if !loaded.HasPersistentBackend() {
		t.Fatal("loaded LevelDB StateDB must report HasPersistentBackend() == true")
	}
	if got := loaded.CommitRoot(); got != expectedRoot {
		t.Fatalf("reloaded root mismatch: got %x, want %x", got, expectedRoot)
	}
	if got := loaded.GetAccount(w1.Address); got.Balance != 500_000 || got.Nonce != 3 {
		t.Fatalf("reloaded account 1 mismatch: %+v", got)
	}
	if got := loaded.GetAccount(w2.Address); got.Balance != 125_000 || got.Nonce != 1 {
		t.Fatalf("reloaded account 2 mismatch: %+v", got)
	}
}

func TestPhase2_StateStoreShieldedRollbackDeletesStaleCommitments(t *testing.T) {
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	ss := NewStateStore(db)
	st := state.NewStateDB()
	nf1 := crypto.Hash256([]byte("nf1"))
	c0 := crypto.Hash256([]byte("c0"))
	c1 := crypto.Hash256([]byte("c1"))
	c2 := crypto.Hash256([]byte("c2"))

	if err := st.LoadShieldedState(300, [][32]byte{nf1}, [][32]byte{c0, c1, c2}); err != nil {
		t.Fatalf("LoadShieldedState initial: %v", err)
	}
	if err := ss.SaveState(st); err != nil {
		t.Fatalf("SaveState initial: %v", err)
	}

	// Simulate rollback / truncated commitment list: stale c1, c2 keys must be deleted.
	stRollback := state.NewStateDB()
	if err := stRollback.LoadShieldedState(100, [][32]byte{nf1}, [][32]byte{c0}); err != nil {
		t.Fatalf("LoadShieldedState rollback: %v", err)
	}
	if err := ss.SaveState(stRollback); err != nil {
		t.Fatalf("SaveState rollback: %v", err)
	}

	reloaded, err := ss.LoadState()
	if err != nil {
		t.Fatalf("LoadState after rollback: %v", err)
	}
	poolBal, nfs, cms := reloaded.ExportShieldedState()
	if poolBal != 100 || len(nfs) != 1 || len(cms) != 1 || cms[0] != c0 {
		t.Fatalf("unexpected shielded state after rollback: pool=%d nfs=%d cms=%d", poolBal, len(nfs), len(cms))
	}
}
