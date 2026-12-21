package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/util"
)

type MetadataVerify struct {
	NativeSymbol string `json:"native_symbol"`
	CoinName     string `json:"coin_name"`
}

func main() {
	dataDir := "~/.onxc"
	if len(os.Args) > 1 {
		dataDir = os.Args[1]
	}
	if err := verifyStateStore(dataDir); err != nil {
		log.Fatal(err)
	}
}

func verifyStateStore(dataDir string) error {
	if len(dataDir) > 2 && dataDir[:2] == "~/" {
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("resolve home directory: %w", err)
		}
		dataDir = filepath.Join(home, dataDir[2:])
	}

	stateDir := filepath.Join(dataDir, "state")
	fmt.Printf("[verify] Auditing state database integrity at %s...\n", stateDir)

	db, err := leveldb.OpenFile(stateDir, nil)
	if err != nil {
		return fmt.Errorf("failed to open LevelDB state store: %w", err)
	}
	defer func() { _ = db.Close() }()

	// 1. Verify chain identity metadata when present
	rawMeta, err := db.Get([]byte("meta:chain_identity"), nil)
	if err != nil && !errors.Is(err, leveldb.ErrNotFound) {
		return fmt.Errorf("error reading metadata: %w", err)
	}
	if len(rawMeta) > 0 {
		var m MetadataVerify
		if err := json.Unmarshal(rawMeta, &m); err != nil {
			return fmt.Errorf("corrupt metadata JSON: %w", err)
		}
		if m.NativeSymbol != "ONXC" {
			return fmt.Errorf("FAIL: Native symbol is %s, expected ONXC", m.NativeSymbol)
		}
		fmt.Printf("[verify] Chain identity confirmed: %s (%s)\n", m.CoinName, m.NativeSymbol)
	}

	// 2. Iterate all flat account records ("a:") and check structural integrity (34-byte key, 80-byte value)
	iter := db.NewIterator(util.BytesPrefix([]byte("a:")), nil)
	defer iter.Release()
	totalAccounts := 0
	for iter.Next() {
		totalAccounts++
		key := iter.Key()
		if len(key) != 2+32 {
			return fmt.Errorf("FAIL: Corrupt account key length: %d", len(key)) // #nosec G706 -- integer length only
		}
		if len(iter.Value()) != 80 {
			return fmt.Errorf("FAIL: Corrupt account record length: %d", len(iter.Value())) // #nosec G706 -- integer length only
		}
	}
	if err := iter.Error(); err != nil {
		return fmt.Errorf("iterate account records: %w", err)
	}

	fmt.Printf("[verify] %d account records passed structural integrity.\n", totalAccounts)
	fmt.Printf("[verify] State trie storage verification PASSED.\n")
	return nil
}
