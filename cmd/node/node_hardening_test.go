package main

import (
	"path/filepath"
	"testing"

	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/shielded"
)

func TestNodeCLI_ShieldedNoteUsesKEMEncryptionAndDBCmdsExist(t *testing.T) {
	w, _ := crypto.NewWallet()
	kemPub, kemPriv, err := shielded.DeriveKEMKeypair(w.PrivateKey)
	if err != nil {
		t.Fatalf("DeriveKEMKeypair: %v", err)
	}

	note, err := shielded.NewNote(w.PublicKey, 500, []byte("memo"))
	if err != nil {
		t.Fatal(err)
	}
	enc, err := note.Encrypt(kemPub)
	if err != nil {
		t.Fatalf("note.Encrypt: %v", err)
	}

	// Encrypted payload must NOT decode as plaintext Note!
	if _, err := shielded.DeserializeNote(enc); err == nil {
		t.Fatal("encrypted shielded note decoded as plaintext!")
	}
	dec, err := shielded.Decrypt(enc, kemPriv)
	if err != nil || dec.Value != 500 {
		t.Fatalf("decrypt note failed: val=%v err=%v", dec, err)
	}

	// Verify db subcommands exist and execute cleanly against empty datadir.
	dir := t.TempDir()
	flagDataDir = dir
	defer func() { flagDataDir = "" }()

	backupPath := filepath.Join(t.TempDir(), "bak")
	if err := runDBBackup(dir, backupPath); err != nil {
		t.Fatalf("runDBBackup: %v", err)
	}
	if err := runDBVerify(dir); err != nil {
		t.Fatalf("runDBVerify: %v", err)
	}
}
