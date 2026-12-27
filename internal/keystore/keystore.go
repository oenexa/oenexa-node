// Package keystore provides encrypted on-disk storage for ML-DSA-65 wallets.
//
// File format (JSON):
//
//	{
//	  "version": 1,
//	  "address": "<hex>",          // SHA-3-256(pubKey)
//	  "kdf": "argon2id",
//	  "kdf_params": { "memory": 65536, "time": 3, "threads": 4, "salt": "<base64>" },
//	  "cipher": "aes256gcm",
//	  "cipher_params": { "iv": "<base64>", "ciphertext": "<base64>" },
//	  "public_key": "<base64>"     // ML-DSA-65 public key, unencrypted
//	}
//
// All cryptography is quantum-resistant or symmetric:
//   - KDF: Argon2id (memory-hard, side-channel resistant)
//   - Encryption: AES-256-GCM (NIST approved symmetric AEAD)
//   - No RSA, no ECDSA, no secp256k1 anywhere.
package keystore

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/oenexa/oenexa/internal/crypto"
)

const (
	fileVersion             = 1
	aadVersionAuthenticated = 2
	maxKeystoreFileBytes    = 1 << 20 // 1 MiB DoS cap on keystore JSON reads
)

// argon2idParams defines the Argon2id work factors.
// These are intentionally high to resist offline brute-force attacks.
type argon2idParams struct {
	Memory  uint32 `json:"memory"`  // KiB
	Time    uint32 `json:"time"`    // iterations
	Threads uint8  `json:"threads"` // parallelism
	Salt    string `json:"salt"`    // base64-encoded 16-byte random salt
}

// cipherParams holds the AES-256-GCM parameters.
type cipherParams struct {
	IV         string `json:"iv"`         // base64-encoded 12-byte nonce
	Ciphertext string `json:"ciphertext"` // base64-encoded (encrypted privKey + GCM tag)
}

// keystoreFile is the on-disk JSON layout.
type keystoreFile struct {
	Version      int            `json:"version"`
	AADVersion   int            `json:"aad_version,omitempty"`
	Address      string         `json:"address"` // hex — SHA-3-256(pubKey)
	KDF          string         `json:"kdf"`     // always "argon2id"
	KDFParams    argon2idParams `json:"kdf_params"`
	Cipher       string         `json:"cipher"` // always "aes256gcm"
	CipherParams cipherParams   `json:"cipher_params"`
	PublicKey    string         `json:"public_key"` // base64 ML-DSA-65 public key
}

// ─────────────────────────────────────────────────────────────────────────────
// Encrypt / Decrypt
// ─────────────────────────────────────────────────────────────────────────────

func sealKeystoreFile(password string, w *crypto.Wallet) (*keystoreFile, error) {
	if password == "" {
		return nil, errors.New("keystore: password cannot be empty")
	}
	if w == nil || len(w.PrivateKey) != crypto.PrivateKeySize || len(w.PublicKey) != crypto.PublicKeySize {
		return nil, errors.New("keystore: invalid wallet keys")
	}
	if crypto.DeriveAddress(w.PublicKey) != w.Address {
		return nil, errors.New("keystore: wallet address mismatch")
	}

	// Generate random Argon2id salt.
	salt := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return nil, fmt.Errorf("keystore: generate salt: %w", err)
	}

	kdfP := argon2idParams{
		Memory:  64 * 1024, // 64 MiB
		Time:    3,
		Threads: 4,
		Salt:    base64.StdEncoding.EncodeToString(salt),
	}

	// Derive a 32-byte AES key from the password.
	key := deriveKey(password, salt, kdfP)
	defer clear(key)

	// Generate random 12-byte AES-GCM nonce.
	iv := make([]byte, 12)
	if _, err := io.ReadFull(rand.Reader, iv); err != nil {
		return nil, fmt.Errorf("keystore: generate IV: %w", err)
	}

	// Populate authenticated metadata before sealing so AAD protects KDF/address/pubkey headers.
	kf := keystoreFile{
		Version:    fileVersion,
		AADVersion: aadVersionAuthenticated,
		Address:    crypto.AddressToHex(w.Address),
		KDF:        "argon2id",
		KDFParams:  kdfP,
		Cipher:     "aes256gcm",
		CipherParams: cipherParams{
			IV: base64.StdEncoding.EncodeToString(iv),
		},
		PublicKey: base64.StdEncoding.EncodeToString(w.PublicKey),
	}

	ciphertext, err := aesgcmSealAADFunc(key, iv, w.PrivateKey, keystoreAAD(&kf))
	if err != nil {
		return nil, fmt.Errorf("keystore: encrypt: %w", err)
	}
	kf.CipherParams.Ciphertext = base64.StdEncoding.EncodeToString(ciphertext)
	return &kf, nil
}

// EncryptToBytes encrypts a wallet with password and serializes the keystore JSON in memory.
func EncryptToBytes(password string, w *crypto.Wallet) ([]byte, error) {
	kf, err := sealKeystoreFile(password, w)
	if err != nil {
		return nil, err
	}
	encData, err := jsonMarshalIndent(kf, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("keystore: marshal: %w", err)
	}
	return encData, nil
}

// Encrypt creates an encrypted keystore file at the path using password.
// If the file already exists, it is overwritten.
func Encrypt(path, password string, w *crypto.Wallet) error {
	kf, err := sealKeystoreFile(password, w)
	if err != nil {
		return err
	}

	// Write atomically via unique temp file to prevent concurrent rename races.
	if err := osMkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	var suffix [8]byte
	_, _ = io.ReadFull(rand.Reader, suffix[:])
	tmp := fmt.Sprintf("%s.%x.tmp", path, suffix)
	f, err := osOpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("keystore: create a temp file: %w", err)
	}

	encData, err := jsonMarshalIndent(kf, "", "  ")
	if err != nil {
		err2 := osFileClose(f)
		if err2 != nil {
			return err2
		}
		err2 = osRemove(tmp)
		if err2 != nil {
			return err2
		}
		return fmt.Errorf("keystore: marshal: %w", err)
	}
	_, err = osFileWrite(f, encData)
	if err != nil {
		// simplify the error path to match old encode error path conceptually
		err2 := osFileClose(f)
		if err2 != nil {
			return err2
		}
		err2 = osRemove(tmp)
		if err2 != nil {
			return err2
		}
		return fmt.Errorf("keystore: write: %w", err)
	}

	if err := osFileSync(f); err != nil {
		_ = osFileClose(f)
		_ = osRemove(tmp)
		return fmt.Errorf("keystore: sync: %w", err)
	}
	if err := osFileClose(f); err != nil {
		err2 := osRemove(tmp)
		if err2 != nil {
			return err2
		}
		return err
	}
	return osRename(tmp, path)
}

var (
	aesgcmSealFunc    = aesgcmSeal
	aesgcmSealAADFunc = aesgcmSealWithAAD
	osMkdirAll        = os.MkdirAll
	osOpenFile        = os.OpenFile
	osRemove          = os.Remove
	osRename          = os.Rename
	jsonMarshalIndent = json.MarshalIndent
	osFileWrite       = func(f *os.File, b []byte) (int, error) { return f.Write(b) }
	osFileSync        = func(f *os.File) error { return f.Sync() }
	osFileClose       = func(f *os.File) error { return f.Close() }
)

// Decrypt loads an encrypted keystore file and decrypts it with a password.
func Decrypt(path, password string) (*crypto.Wallet, error) {
	data, err := readBoundedKeystore(path)
	if err != nil {
		return nil, fmt.Errorf("keystore: read %s: %w", path, err)
	}
	return DecryptFromBytes(data, password)
}

// DecryptFromBytes parses and decrypts an in-memory encrypted keystore JSON document.
func DecryptFromBytes(data []byte, password string) (*crypto.Wallet, error) {
	if len(data) > maxKeystoreFileBytes {
		return nil, fmt.Errorf("keystore: payload exceeds %d byte limit", maxKeystoreFileBytes)
	}
	var kf keystoreFile
	if err := json.Unmarshal(data, &kf); err != nil {
		return nil, fmt.Errorf("keystore: parse: %w", err)
	}
	if kf.Version != fileVersion {
		return nil, fmt.Errorf("keystore: unsupported version %d", kf.Version)
	}
	if kf.AADVersion != 0 && kf.AADVersion != aadVersionAuthenticated {
		return nil, fmt.Errorf("keystore: unsupported AAD version %d", kf.AADVersion)
	}
	if kf.KDF != "argon2id" {
		return nil, fmt.Errorf("keystore: unsupported KDF %q", kf.KDF)
	}
	if kf.Cipher != "aes256gcm" {
		return nil, fmt.Errorf("keystore: unsupported cipher %q", kf.Cipher)
	}

	const (
		minKDFMemoryKiB uint32 = 16
		maxKDFMemoryKiB uint32 = 256 * 1024 // 256 MiB upper bound stops OOM bombs
		minKDFTime      uint32 = 1
		maxKDFTime      uint32 = 16
		minKDFThreads   uint8  = 1
		maxKDFThreads   uint8  = 16
	)
	if kf.KDFParams.Memory < minKDFMemoryKiB || kf.KDFParams.Memory > maxKDFMemoryKiB {
		return nil, fmt.Errorf("keystore: invalid KDF memory parameter %d", kf.KDFParams.Memory)
	}
	if kf.KDFParams.Time < minKDFTime || kf.KDFParams.Time > maxKDFTime {
		return nil, fmt.Errorf("keystore: invalid KDF time parameter %d", kf.KDFParams.Time)
	}
	if kf.KDFParams.Threads < minKDFThreads || kf.KDFParams.Threads > maxKDFThreads {
		return nil, fmt.Errorf("keystore: invalid KDF threads parameter %d", kf.KDFParams.Threads)
	}

	salt, err := base64.StdEncoding.DecodeString(kf.KDFParams.Salt)
	if err != nil {
		return nil, fmt.Errorf("keystore: decode salt: %w", err)
	}
	if len(salt) < 8 || len(salt) > 128 {
		return nil, fmt.Errorf("keystore: invalid salt length %d", len(salt))
	}
	iv, err := base64.StdEncoding.DecodeString(kf.CipherParams.IV)
	if err != nil {
		return nil, fmt.Errorf("keystore: decode IV: %w", err)
	}
	if len(iv) != 12 {
		return nil, fmt.Errorf("keystore: invalid IV length %d", len(iv))
	}
	ciphertext, err := base64.StdEncoding.DecodeString(kf.CipherParams.Ciphertext)
	if err != nil {
		return nil, fmt.Errorf("keystore: decode ciphertext: %w", err)
	}
	pubKeyBytes, err := base64.StdEncoding.DecodeString(kf.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("keystore: decode public key: %w", err)
	}
	if len(ciphertext) < crypto.PrivateKeySize+16 {
		return nil, fmt.Errorf("keystore: invalid ciphertext length %d", len(ciphertext))
	}
	if len(pubKeyBytes) != crypto.PublicKeySize {
		return nil, fmt.Errorf("keystore: invalid public key length %d", len(pubKeyBytes))
	}

	addr, err := crypto.HexToAddress(kf.Address)
	if err != nil {
		return nil, fmt.Errorf("keystore: invalid stored address: %w", err)
	}

	// Verify the derived address and key sizes before spending Argon2id work.
	derived := crypto.DeriveAddress(pubKeyBytes)
	if derived != addr {
		return nil, errors.New("keystore: address mismatch — a file may be corrupt")
	}

	key := deriveKey(password, salt, kf.KDFParams)
	defer clear(key)
	var aad []byte
	if kf.AADVersion == aadVersionAuthenticated {
		aad = keystoreAAD(&kf)
	}
	privKey, err := aesgcmOpenWithAAD(key, iv, ciphertext, aad)
	if err != nil {
		if kf.AADVersion == aadVersionAuthenticated {
			return nil, errors.New("keystore: decryption failed — wrong password or metadata mismatch")
		}
		return nil, errors.New("keystore: decryption failed — wrong password")
	}

	recovered, err := crypto.WalletFromPrivateKey(privKey)
	if err != nil {
		clear(privKey)
		return nil, fmt.Errorf("keystore: invalid decrypted private key: %w", err)
	}
	if !bytes.Equal(recovered.PublicKey, pubKeyBytes) || recovered.Address != addr {
		clear(privKey)
		recovered.Zeroize()
		return nil, errors.New("keystore: private key does not match public key — mismatch")
	}
	recovered.Zeroize()

	return &crypto.Wallet{
		PublicKey:  pubKeyBytes,
		PrivateKey: privKey,
		Address:    addr,
	}, nil
}

// ─────────────────────────────────────────────────────────────────────────────
// List returns the address stored in a keystore file without decrypting it.
// ─────────────────────────────────────────────────────────────────────────────

// PeekAddress returns the address field from a keystore file (no password needed).
func PeekAddress(path string) (string, error) {
	data, err := readBoundedKeystore(path)
	if err != nil {
		return "", err
	}
	return PeekAddressFromBytes(data)
}

// PeekAddressFromBytes reads the stored account address from an in-memory keystore JSON document.
func PeekAddressFromBytes(data []byte) (string, error) {
	if len(data) > maxKeystoreFileBytes {
		return "", fmt.Errorf("keystore: payload exceeds %d byte limit", maxKeystoreFileBytes)
	}
	var kf struct {
		Address string `json:"address"`
	}
	if err := json.Unmarshal(data, &kf); err != nil {
		return "", err
	}
	return kf.Address, nil
}
