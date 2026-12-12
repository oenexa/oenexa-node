package crypto

import (
	"crypto/rand"
	"crypto/sha3"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"strings"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/hkdf"
)

// ─────────────────────────────────────────────────────────────────────────────
// NIST POST-QUANTUM CRYPTOGRAPHY SPECIFICATION (FIPS 204 ML-DSA-65)
// ─────────────────────────────────────────────────────────────────────────────
//
// PURPOSE:
//   Provides post-quantum keypair generation, sovereign address derivation,
//   and secure memory zeroization for OENEXA accounts and consensus validators.
//
// WHY (ARCHITECTURAL RATIONALE):
//   1. Shor's Algorithm Immunity: Classical elliptic-curve signatures (secp256k1,
//      ed25519) can be solved in polynomial time O((log N)^3) on a quantum computer.
//   2. FIPS 204 Compliance: NIST standardizes ML-DSA (formerly Dilithium) as the
//      primary primary post-quantum digital signature standard.
//   3. Parameter Set 65: Chosen at NIST Security Category 3 (192-bit security
//      strength, equivalent to AES-192), achieving the optimal balance between
//      computational throughput (77 µs verification) and wire overhead.
//
// HOW (MECHANICAL EXECUTION):
//   1. Keygen: Samples polynomial vectors in the module ring R_q = Z_q[X]/(X^256 + 1)
//      using cryptographically secure entropy from crypto/rand.
//   2. Address Derivation: Computes SHA-3-256(PublicKey) to produce a unique,
//      collision-resistant 32-byte sovereign account address.
//   3. Zeroization: Manually wipes private key memory buffers on shutdown or lifecycle completion.
//
// PROOF OF POST-QUANTUM HARDNESS:
//   Security reduces to the worst-case hardness of the Module Learning With Errors
//   (M-LWE) and Module Short Integer Solution (M-SIS) problems on Euclidean lattices.
//   No known quantum algorithm (including Shor's and Grover's) can solve M-LWE/M-SIS
//   in sub-exponential time; Grover's search provides at most a quadratic speedup
//   which is nullified by the 192-bit security margin of parameter set 65.
// ─────────────────────────────────────────────────────────────────────────────

const (
	PublicKeySize  = 1952             // ML-DSA-65 public key size in bytes
	PrivateKeySize = 4032             // ML-DSA-65 private key size in bytes
	SignatureSize  = 3309             // ML-DSA-65 signature size in bytes
	AddressSize    = 32               // FIPS 202 SHA-3-256 digest of public key in bytes
	SeedSize       = mldsa65.SeedSize // 32-byte CSPRNG/HKDF seed for ML-DSA-65 NewKeyFromSeed
)

// Wallet holds an ML-DSA-65 keypair and its derived sovereign account address.
type Wallet struct {
	PublicKey  []byte            // 1952 bytes (NIST ML-DSA-65)
	PrivateKey []byte            // 4032 bytes (NIST ML-DSA-65)
	Address    [AddressSize]byte // 32 bytes (SHA-3-256)
}

// NewWallet generates a fresh ML-DSA-65 keypair using CSPRNG entropy.
func NewWallet() (*Wallet, error) {
	pub, priv, err := mldsa65.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	return walletFromKeys(pub, priv)
}

func walletFromKeys(pub *mldsa65.PublicKey, priv *mldsa65.PrivateKey) (*Wallet, error) {
	if pub == nil || priv == nil {
		return nil, errors.New("nil ML-DSA-65 key")
	}
	pubBytes, err := pub.MarshalBinary()
	if err != nil {
		return nil, fmt.Errorf("marshal public key: %w", err)
	}
	privBytes, err := priv.MarshalBinary()
	if err != nil {
		return nil, fmt.Errorf("marshal private key: %w", err)
	}
	addr := DeriveAddress(pubBytes)
	return &Wallet{
		PublicKey:  pubBytes,
		PrivateKey: privBytes,
		Address:    addr,
	}, nil
}

// WalletFromSeed deterministically derives an ML-DSA-65 Wallet from a 32-byte seed.
func WalletFromSeed(seed []byte) (*Wallet, error) {
	if len(seed) != SeedSize {
		return nil, fmt.Errorf("invalid seed length: got %d, want %d", len(seed), SeedSize)
	}
	var arr [SeedSize]byte
	copy(arr[:], seed)
	defer clear(arr[:])
	pub, priv := mldsa65.NewKeyFromSeed(&arr)
	return walletFromKeys(pub, priv)
}

func backupChecksum(entropy []byte) [4]byte {
	h := HashMany([]byte("OENEXA_BACKUP_CHK_V1:"), entropy)
	var chk [4]byte
	copy(chk[:], h[:4])
	return chk
}

func deriveBackupKeySeed(entropy []byte, passphrase string) ([SeedSize]byte, error) {
	var seed [SeedSize]byte
	r := hkdf.New(func() hash.Hash { return sha3.New256() }, entropy, []byte("OENEXA_WALLET_HKDF_V1"), []byte(passphrase))
	if _, err := io.ReadFull(r, seed[:]); err != nil {
		return seed, fmt.Errorf("hkdf expand wallet seed: %w", err)
	}
	return seed, nil
}

func deriveBackupKeySeedV2(entropy []byte, passphrase string) ([SeedSize]byte, error) {
	var seed [SeedSize]byte
	salt := HashMany([]byte("OENEXA_WALLET_ARGON2_V2:"), entropy)
	stretched := argon2.IDKey([]byte(passphrase), salt[:], 2, 32*1024, 2, SeedSize)
	defer clear(stretched)

	r := hkdf.New(func() hash.Hash { return sha3.New256() }, entropy, []byte("OENEXA_WALLET_HKDF_V2"), stretched)
	if _, err := io.ReadFull(r, seed[:]); err != nil {
		return seed, fmt.Errorf("hkdf expand v2 wallet seed: %w", err)
	}
	return seed, nil
}

// GenerateRecoverableWallet creates a CSPRNG 256-bit backup phrase ("onx2-..."
// checksummed hex) and derives an ML-DSA-65 wallet bound to passphrase via
// Argon2id + HKDF-SHA3-256.
func GenerateRecoverableWallet(passphrase string) (string, *Wallet, error) {
	var entropy [SeedSize]byte
	if _, err := io.ReadFull(rand.Reader, entropy[:]); err != nil {
		return "", nil, fmt.Errorf("generate backup entropy: %w", err)
	}
	defer clear(entropy[:])

	chk := backupChecksum(entropy[:])
	var raw [SeedSize + 4]byte
	copy(raw[:SeedSize], entropy[:])
	copy(raw[SeedSize:], chk[:])
	defer clear(raw[:])

	seed, err := deriveBackupKeySeedV2(entropy[:], passphrase)
	if err != nil {
		return "", nil, err
	}
	defer clear(seed[:])

	w, err := WalletFromSeed(seed[:])
	if err != nil {
		return "", nil, err
	}
	encoded := hex.EncodeToString(raw[:])
	groups := []string{"onx2"}
	for i := 0; i < len(encoded); i += 8 {
		end := i + 8
		if end > len(encoded) {
			end = len(encoded)
		}
		groups = append(groups, encoded[i:end])
	}
	return strings.Join(groups, "-"), w, nil
}

// RecoverWalletFromBackup validates the checksummed backup string ("onx2-..." or
// legacy V1 bare hex) and passphrase to deterministically recover the wallet.
func RecoverWalletFromBackup(backup, passphrase string) (*Wallet, error) {
	trimmed := strings.TrimSpace(backup)
	isV2 := false
	if strings.HasPrefix(strings.ToLower(trimmed), "onx2-") {
		isV2 = true
		trimmed = trimmed[len("onx2-"):]
	}
	cleaned := strings.NewReplacer("-", "", " ", "", "\n", "", "\t", "").Replace(trimmed)
	raw, err := hex.DecodeString(cleaned)
	if err != nil {
		return nil, fmt.Errorf("invalid backup format: %w", err)
	}
	defer clear(raw)
	if len(raw) != SeedSize+4 {
		return nil, fmt.Errorf("invalid backup byte length: got %d, want %d", len(raw), SeedSize+4)
	}
	entropy := raw[:SeedSize]
	chk := backupChecksum(entropy)
	if subtle.ConstantTimeCompare(raw[SeedSize:], chk[:]) != 1 {
		return nil, errors.New("backup checksum mismatch")
	}
	var seed [SeedSize]byte
	if isV2 {
		seed, err = deriveBackupKeySeedV2(entropy, passphrase)
	} else {
		seed, err = deriveBackupKeySeed(entropy, passphrase)
	}
	if err != nil {
		return nil, err
	}
	defer clear(seed[:])
	return WalletFromSeed(seed[:])
}

// DeriveAddress computes the sovereign account address: Address = SHA-3-256(pubKeyBytes).
//
// PROOF OF COLLISION RESISTANCE:
//
//	Under SHA-3-256 (Keccak-f[1600]), finding a collision requires O(2^128) quantum evaluations
//	or O(2^256) classical operations, guaranteeing unique address derivation.
func DeriveAddress(pubKeyBytes []byte) [AddressSize]byte {
	return Hash256(pubKeyBytes)
}

// Zeroize securely overwrites sensitive private key memory buffers with zeros.
func (w *Wallet) Zeroize() {
	if w == nil {
		return
	}
	clear(w.PrivateKey)
}

// WalletFromPrivateKey recovers a Wallet from raw ML-DSA-65 private key bytes.
func WalletFromPrivateKey(privKeyBytes []byte) (*Wallet, error) {
	priv := new(mldsa65.PrivateKey)
	if err := priv.UnmarshalBinary(privKeyBytes); err != nil {
		return nil, err
	}
	pub, ok := priv.Public().(*mldsa65.PublicKey)
	if !ok {
		return nil, errors.New("unexpected ML-DSA-65 public key type")
	}
	return walletFromKeys(pub, priv)
}
