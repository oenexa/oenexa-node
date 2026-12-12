package keystore

import (
	"crypto/aes"
	"crypto/cipher"
	"fmt"
	"io"
	"os"

	"golang.org/x/crypto/argon2"
)

var cipherNewGCM = cipher.NewGCM

func keystoreAAD(kf *keystoreFile) []byte {
	return []byte(fmt.Sprintf(
		"oenexa-keystore-v%d|%d|%s|%s|%d|%d|%d|%s|%s|%s|%s",
		kf.Version, kf.AADVersion, kf.Address, kf.KDF,
		kf.KDFParams.Memory, kf.KDFParams.Time, kf.KDFParams.Threads,
		kf.KDFParams.Salt, kf.Cipher, kf.CipherParams.IV, kf.PublicKey,
	))
}

func readBoundedKeystore(path string) ([]byte, error) {
	f, err := os.Open(path) // #nosec G304 -- operator-specified keystore file path
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxKeystoreFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxKeystoreFileBytes {
		return nil, fmt.Errorf("keystore: file exceeds %d byte limit", maxKeystoreFileBytes)
	}
	return data, nil
}

func deriveKey(password string, salt []byte, p argon2idParams) []byte {
	return argon2.IDKey([]byte(password), salt, p.Time, p.Memory, p.Threads, 32)
}

func aesgcmSeal(key, nonce, plaintext []byte) ([]byte, error) {
	return aesgcmSealWithAAD(key, nonce, plaintext, nil)
}

func aesgcmSealWithAAD(key, nonce, plaintext, aad []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipherNewGCM(block)
	if err != nil {
		return nil, err
	}
	return gcm.Seal(nil, nonce, plaintext, aad), nil
}

func aesgcmOpen(key, nonce, ciphertext []byte) ([]byte, error) {
	return aesgcmOpenWithAAD(key, nonce, ciphertext, nil)
}

func aesgcmOpenWithAAD(key, nonce, ciphertext, aad []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipherNewGCM(block)
	if err != nil {
		return nil, err
	}
	return gcm.Open(nil, nonce, ciphertext, aad)
}
