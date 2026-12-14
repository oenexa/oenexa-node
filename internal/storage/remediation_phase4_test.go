package storage

import (
	"bytes"
	"testing"
)

func TestPhase4_ConsensusSnapshotPersistenceDoesNotTouchStateRoot(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	ss := NewStateStore(db)

	empty, err := ss.LoadConsensusSnapshot()
	if err != nil {
		t.Fatalf("LoadConsensusSnapshot empty: %v", err)
	}
	if len(empty) != 0 {
		t.Fatalf("expected empty snapshot initially, got %d bytes", len(empty))
	}

	payload := []byte(`{"validator_set":{"powers":{"aa":3}},"delegation":{"last_applied_height":42}}`)
	if err := ss.SaveConsensusSnapshot(payload); err != nil {
		t.Fatalf("SaveConsensusSnapshot: %v", err)
	}
	_ = db.Close()

	db2, err := Open(dir)
	if err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	defer func() { _ = db2.Close() }()
	ss2 := NewStateStore(db2)

	got, err := ss2.LoadConsensusSnapshot()
	if err != nil {
		t.Fatalf("LoadConsensusSnapshot after reopen: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("snapshot mismatch: want %q, got %q", payload, got)
	}
	if _, err := ss2.LoadState(); err != nil {
		t.Fatalf("LoadState must succeed cleanly alongside consensus snapshot: %v", err)
	}
}
