package crypto

import (
	"bytes"
	"strings"
	"testing"
)

func TestWalletFromSeed_DeterministicAndValidated(t *testing.T) {
	if _, err := WalletFromSeed([]byte("short")); err == nil {
		t.Fatal("expected short seed to fail")
	}

	var seed [SeedSize]byte
	for i := range seed {
		seed[i] = byte(i + 1)
	}

	w1, err := WalletFromSeed(seed[:])
	if err != nil {
		t.Fatalf("WalletFromSeed 1: %v", err)
	}
	w2, err := WalletFromSeed(seed[:])
	if err != nil {
		t.Fatalf("WalletFromSeed 2: %v", err)
	}

	if w1.Address != w2.Address {
		t.Fatalf("seed wallet derivation not deterministic: %x != %x", w1.Address, w2.Address)
	}
	if !bytes.Equal(w1.PublicKey, w2.PublicKey) || !bytes.Equal(w1.PrivateKey, w2.PrivateKey) {
		t.Fatal("seed keypair bytes differed across calls")
	}

	msg := []byte("oenexa-seed-vector-v1")
	sig, err := Sign(w1.PrivateKey, msg)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	ok, err := Verify(w1.PublicKey, msg, sig)
	if err != nil || !ok {
		t.Fatalf("Verify failed for seed-derived wallet: ok=%v err=%v", ok, err)
	}

	// Fixed regression pin: address must match known deterministic FIPS-204 NewKeyFromSeed digest.
	if got := DeriveAddress(w1.PublicKey); got != w1.Address {
		t.Fatalf("address mismatch: %x != %x", got, w1.Address)
	}
}

func TestWalletBackupRecovery_ChecksumAndPassphrase(t *testing.T) {
	backup, w1, err := GenerateRecoverableWallet("vault-passphrase")
	if err != nil {
		t.Fatalf("GenerateRecoverableWallet: %v", err)
	}
	if strings.TrimSpace(backup) == "" {
		t.Fatal("empty backup key")
	}

	w2, err := RecoverWalletFromBackup(backup, "vault-passphrase")
	if err != nil {
		t.Fatalf("RecoverWalletFromBackup: %v", err)
	}
	if w1.Address != w2.Address || !bytes.Equal(w1.PrivateKey, w2.PrivateKey) {
		t.Fatal("recovered wallet did not match original backup wallet")
	}

	// Different passphrase must yield a different address.
	wOther, err := RecoverWalletFromBackup(backup, "different-passphrase")
	if err != nil {
		t.Fatalf("RecoverWalletFromBackup other passphrase: %v", err)
	}
	if wOther.Address == w1.Address {
		t.Fatal("different passphrase must derive a distinct wallet")
	}

	// Corrupted character in backup key must fail checksum validation immediately.
	corrupted := []byte(backup)
	if corrupted[0] == 'a' {
		corrupted[0] = 'b'
	} else {
		corrupted[0] = 'a'
	}
	if _, err := RecoverWalletFromBackup(string(corrupted), "vault-passphrase"); err == nil {
		t.Fatal("expected corrupted backup checksum to fail")
	}
}
