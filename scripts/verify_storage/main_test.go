package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/syndtr/goleveldb/leveldb"
)

func TestVerifyStateStoreAcceptsValidMetadataAndAccounts(t *testing.T) {
	// Given
	dataDir, db := openVerificationDatabase(t)
	metadata, err := json.Marshal(MetadataVerify{NativeSymbol: "ONXC", CoinName: "Oenexa"})
	if err != nil {
		t.Fatalf("encode valid metadata: %v", err)
	}
	if err := db.Put([]byte("meta:chain_identity"), metadata, nil); err != nil {
		t.Fatalf("store valid metadata: %v", err)
	}
	accountKey := append([]byte("a:"), make([]byte, 32)...)
	if err := db.Put(accountKey, make([]byte, 80), nil); err != nil {
		t.Fatalf("store valid account record: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close verification database: %v", err)
	}

	// When
	err = verifyStateStore(dataDir)

	// Then
	if err != nil {
		t.Fatalf("expected valid state store to pass verification, got %v", err)
	}
}

func TestVerifyStateStoreRejectsInvalidMetadataAndRecords(t *testing.T) {
	tests := []struct {
		name      string
		key       []byte
		value     []byte
		wantError string
	}{
		{name: "malformed metadata", key: []byte("meta:chain_identity"), value: []byte("{"), wantError: "corrupt metadata JSON"},
		{name: "wrong native symbol", key: []byte("meta:chain_identity"), value: []byte(`{"native_symbol":"OTHER","coin_name":"Other"}`), wantError: "expected ONXC"},
		{name: "short account key", key: []byte("a:x"), value: make([]byte, 80), wantError: "Corrupt account key length"},
		{name: "short account value", key: append([]byte("a:"), make([]byte, 32)...), value: make([]byte, 79), wantError: "Corrupt account record length"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Given
			dataDir, db := openVerificationDatabase(t)
			if err := db.Put(test.key, test.value, nil); err != nil {
				t.Fatalf("store invalid test record: %v", err)
			}
			if err := db.Close(); err != nil {
				t.Fatalf("close verification database: %v", err)
			}

			// When
			err := verifyStateStore(dataDir)

			// Then
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("expected error containing %q, got %v", test.wantError, err)
			}
		})
	}
}

func TestVerifyStateStoreRejectsUnavailableDatabasePath(t *testing.T) {
	// Given
	dataDir := t.TempDir()
	statePath := filepath.Join(dataDir, "state")
	if err := os.WriteFile(statePath, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("create invalid state path: %v", err)
	}

	// When
	err := verifyStateStore(dataDir)

	// Then
	if err == nil || !strings.Contains(err.Error(), "failed to open LevelDB state store") {
		t.Fatalf("expected database open error, got %v", err)
	}
}

func openVerificationDatabase(t *testing.T) (string, *leveldb.DB) {
	t.Helper()
	dataDir := t.TempDir()
	statePath := filepath.Join(dataDir, "state")
	if err := os.MkdirAll(statePath, 0o700); err != nil {
		t.Fatalf("create state directory: %v", err)
	}
	db, err := leveldb.OpenFile(statePath, nil)
	if err != nil {
		t.Fatalf("open state database: %v", err)
	}
	return dataDir, db
}
