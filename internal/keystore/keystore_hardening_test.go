package keystore

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oenexa/oenexa/internal/crypto"
)

func TestKeystore_RejectsMismatchedKeypairAndNilWallet(t *testing.T) {
	tmp := t.TempDir()
	w1, _ := crypto.NewWallet()
	w2, _ := crypto.NewWallet()

	if err := Encrypt(filepath.Join(tmp, "nil.json"), "pw", nil); err == nil {
		t.Fatal("expected error encrypting nil wallet")
	}

	path := filepath.Join(tmp, "ks.json")
	if err := Encrypt(path, "pw", w1); err != nil {
		t.Fatalf("Encrypt: %v", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var kf map[string]any
	if err := json.Unmarshal(raw, &kf); err != nil {
		t.Fatal(err)
	}
	// Replace public_key + address consistently with w2 while keeping w1 ciphertext.
	kf["address"] = crypto.AddressToHex(w2.Address)
	kf["public_key"] = base64.StdEncoding.EncodeToString(w2.PublicKey)
	tampered, _ := json.Marshal(kf)

	tamperedPath := filepath.Join(tmp, "tampered.json")
	if err := os.WriteFile(tamperedPath, tampered, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := Decrypt(tamperedPath, "pw"); err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("expected private/public keypair mismatch error, got %v", err)
	}
}

func TestKeystore_FsyncCalledBeforeRename(t *testing.T) {
	tmp := t.TempDir()
	w, _ := crypto.NewWallet()

	synced := false
	origSync := osFileSync
	osFileSync = func(f *os.File) error {
		synced = true
		return origSync(f)
	}
	defer func() { osFileSync = origSync }()

	if err := Encrypt(filepath.Join(tmp, "sync.json"), "pw", w); err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if !synced {
		t.Fatal("expected Encrypt to call osFileSync before close/rename for crash durability")
	}
}
