package crypto

import (
	"bytes"
	"encoding/hex"
	"strings"
	"testing"
)

func TestPhase2_BackupV2Argon2idAndV1BackwardCompat(t *testing.T) {
	backup, w2, err := GenerateRecoverableWallet("hardened-passphrase")
	if err != nil {
		t.Fatalf("GenerateRecoverableWallet: %v", err)
	}
	if !strings.HasPrefix(backup, "onx2-") {
		t.Fatalf("expected v2 Argon2id prefix onx2-, got %q", backup)
	}
	recovered, err := RecoverWalletFromBackup(backup, "hardened-passphrase")
	if err != nil {
		t.Fatalf("RecoverWalletFromBackup v2: %v", err)
	}
	if w2.Address != recovered.Address || !bytes.Equal(w2.PrivateKey, recovered.PrivateKey) {
		t.Fatal("v2 recovered wallet mismatch")
	}
	recovered.Zeroize()

	// Verify legacy V1 bare-hex HKDF backups remain 100% recoverable.
	var entropy [SeedSize]byte
	for i := range entropy {
		entropy[i] = byte(i + 1)
	}
	seedV1, err := deriveBackupKeySeed(entropy[:], "legacy-pass")
	if err != nil {
		t.Fatal(err)
	}
	wV1, err := WalletFromSeed(seedV1[:])
	if err != nil {
		t.Fatal(err)
	}
	chk := backupChecksum(entropy[:])
	raw := append(entropy[:], chk[:]...)
	legacyBackup := hex.EncodeToString(raw)

	recV1, err := RecoverWalletFromBackup(legacyBackup, "legacy-pass")
	if err != nil {
		t.Fatalf("RecoverWalletFromBackup legacy v1: %v", err)
	}
	if recV1.Address != wV1.Address {
		t.Fatal("legacy v1 backup address mismatch")
	}
	recV1.Zeroize()
}
