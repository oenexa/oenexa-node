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

func TestPhase2_KeystoreAADAndSizeAndKDFBounds(t *testing.T) {
	tmp := t.TempDir()
	w, err := crypto.NewWallet()
	if err != nil {
		t.Fatalf("NewWallet: %v", err)
	}

	// 1. Newly encrypted keystores embed aad_version == 2 and round-trip cleanly.
	p := filepath.Join(tmp, "v2.json")
	if err := Encrypt(p, "strong-passphrase", w); err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	dec, err := Decrypt(p, "strong-passphrase")
	if err != nil {
		t.Fatalf("Decrypt v2: %v", err)
	}
	if dec.Address != w.Address {
		t.Fatal("decrypted address mismatch")
	}
	dec.Zeroize()

	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}

	// 2. Stripping aad_version on an AAD-authenticated ciphertext must fail authentication.
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	if v, ok := obj["aad_version"].(float64); !ok || int(v) != aadVersionAuthenticated {
		t.Fatalf("expected aad_version=%d, got %#v", aadVersionAuthenticated, obj["aad_version"])
	}
	delete(obj, "aad_version")
	strippedPath := filepath.Join(tmp, "stripped.json")
	b, _ := json.Marshal(obj)
	_ = os.WriteFile(strippedPath, b, 0o600)
	if _, err := Decrypt(strippedPath, "strong-passphrase"); err == nil {
		t.Fatal("expected AAD strip downgrade to fail GCM authentication")
	}

	// 3. Reject oversized KDF memory parameter (> 256 MiB) before running Argon2id.
	var objKDF map[string]any
	_ = json.Unmarshal(raw, &objKDF)
	kdfParams := objKDF["kdf_params"].(map[string]any)
	kdfParams["memory"] = 512 * 1024
	badKDFPath := filepath.Join(tmp, "oom.json")
	b, _ = json.Marshal(objKDF)
	_ = os.WriteFile(badKDFPath, b, 0o600)
	if _, err := Decrypt(badKDFPath, "strong-passphrase"); err == nil || !strings.Contains(err.Error(), "invalid KDF memory") {
		t.Fatalf("expected invalid KDF memory rejection, got %v", err)
	}

	// 4. Reject keystore files exceeding maxKeystoreFileBytes (1 MiB).
	hugePath := filepath.Join(tmp, "huge.json")
	_ = os.WriteFile(hugePath, make([]byte, maxKeystoreFileBytes+16), 0o600)
	if _, err := Decrypt(hugePath, "pw"); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("expected bounded file size rejection, got %v", err)
	}

	// 5. Legacy v1 keystore without aad_version (nil AAD) remains decryptable.
	legacyKF := keystoreFile{
		Version: fileVersion,
		Address: crypto.AddressToHex(w.Address),
		KDF:     "argon2id",
		KDFParams: argon2idParams{
			Memory:  16,
			Time:    1,
			Threads: 1,
			Salt:    base64.StdEncoding.EncodeToString([]byte("0123456789abcdef")),
		},
		Cipher:    "aes256gcm",
		PublicKey: base64.StdEncoding.EncodeToString(w.PublicKey),
	}
	salt, _ := base64.StdEncoding.DecodeString(legacyKF.KDFParams.Salt)
	key := deriveKey("legacy-pw", salt, legacyKF.KDFParams)
	iv := []byte("123456789012")
	ct, err := aesgcmSeal(key, iv, w.PrivateKey)
	clear(key)
	if err != nil {
		t.Fatalf("legacy aesgcmSeal: %v", err)
	}
	legacyKF.CipherParams = cipherParams{
		IV:         base64.StdEncoding.EncodeToString(iv),
		Ciphertext: base64.StdEncoding.EncodeToString(ct),
	}
	legacyBytes, _ := json.Marshal(legacyKF)
	legacyPath := filepath.Join(tmp, "legacy.json")
	_ = os.WriteFile(legacyPath, legacyBytes, 0o600)
	legDec, err := Decrypt(legacyPath, "legacy-pw")
	if err != nil {
		t.Fatalf("legacy Decrypt failed: %v", err)
	}
	legDec.Zeroize()
}
