// Package zk implements audited library-backed Zero-Knowledge SNARK circuits,
// canonical field/proof serialization, and key-pinning verifiers for ONX Chain's
// shielded privacy pool and L2 validity rollup using github.com/consensys/gnark.
package zk

import (
	"bytes"
	"crypto/rand"
	"crypto/sha3"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"strings"

	"github.com/consensys/gnark-crypto/ecc"
	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	frmimc "github.com/consensys/gnark-crypto/ecc/bn254/fr/mimc"
	"github.com/consensys/gnark/backend/groth16"
	"github.com/consensys/gnark/frontend"
	"github.com/consensys/gnark/std/hash/mimc"

	"github.com/oenexa/oenexa/internal/crypto"
)

// Domain-separation tags prevent cross-circuit and length-extension collisions
// across MiMC-BN254 invocations.
const (
	TagOwner        uint64 = 101
	TagShieldCM     uint64 = 102
	TagNullifier    uint64 = 103
	TagShieldBind   uint64 = 104
	TagUnshieldBind uint64 = 105
	TagTransferBind uint64 = 106
	TagL2Leaf       uint64 = 107
	TagL2AddrSlot   uint64 = 108
	TagL2Tx         uint64 = 109
	TagL2Merkle     uint64 = 110
)

const (
	maxGroth16ProofBytes = 16 * 1024
	maxVerifyingKeyBytes = 4 * 1024 * 1024
	maxProvingKeyBytes   = 64 * 1024 * 1024
)

var bn254ScalarField = ecc.BN254.ScalarField()

// CanonicalScalarModulus returns a copy of the BN254 scalar field order r.
func CanonicalScalarModulus() *big.Int {
	return new(big.Int).Set(bn254ScalarField)
}

// ValidateCanonicalScalar rejects negative or >= r integers to eliminate
// modular aliasing malleability across field-encoded commitments and nullifiers.
func ValidateCanonicalScalar(v *big.Int) error {
	if v == nil {
		return errors.New("zk: nil field scalar")
	}
	if v.Sign() < 0 || v.Cmp(bn254ScalarField) >= 0 {
		return errors.New("zk: scalar outside canonical BN254 field range")
	}
	return nil
}

// Bytes32ToCanonicalFr decodes a 32-byte big-endian digest as a canonical BN254
// scalar field element, failing closed if the integer is >= r.
func Bytes32ToCanonicalFr(b [32]byte) (*big.Int, error) {
	v := new(big.Int).SetBytes(b[:])
	if err := ValidateCanonicalScalar(v); err != nil {
		return nil, err
	}
	return v, nil
}

// CanonicalBytesFromBigInt encodes a canonical scalar in [0, r) as 32 big-endian bytes.
func CanonicalBytesFromBigInt(v *big.Int) ([32]byte, error) {
	var out [32]byte
	if err := ValidateCanonicalScalar(v); err != nil {
		return out, err
	}
	var fe fr.Element
	fe.SetBigInt(v)
	raw := fe.Bytes()
	copy(out[:], raw[:])
	return out, nil
}

// Bytes32To128Limbs losslessly splits any 256-bit digest into two 128-bit field
// elements (hi, lo < 2^128 < r), preserving full injectivity inside BN254 R1CS.
func Bytes32To128Limbs(b [32]byte) (*big.Int, *big.Int) {
	hi := new(big.Int).SetBytes(b[:16])
	lo := new(big.Int).SetBytes(b[16:])
	return hi, lo
}

// AddressTo128Limbs losslessly encodes a 32-byte address into (hi128, lo128).
func AddressTo128Limbs(addr [crypto.AddressSize]byte) (*big.Int, *big.Int) {
	var b [32]byte
	copy(b[:], addr[:])
	return Bytes32To128Limbs(b)
}

// RandomCanonicalScalar samples a uniform non-zero 248-bit scalar strictly < 2^248 < r.
func RandomCanonicalScalar() (*big.Int, error) {
	var buf [31]byte
	for {
		if _, err := io.ReadFull(rand.Reader, buf[:]); err != nil {
			return nil, fmt.Errorf("zk: random scalar: %w", err)
		}
		v := new(big.Int).SetBytes(buf[:])
		if v.Sign() > 0 && v.Cmp(bn254ScalarField) < 0 {
			return v, nil
		}
	}
}

// SecretScalarFromBytes deterministically derives a canonical non-zero 248-bit
// scalar from arbitrary secret entropy (e.g., an ML-DSA-65 spending key).
func SecretScalarFromBytes(secret []byte) (*big.Int, error) {
	if len(secret) == 0 {
		return nil, errors.New("zk: empty secret material")
	}
	for ctr := uint64(0); ctr < 16; ctr++ {
		h := sha3.New256()
		_, _ = h.Write([]byte("OENEXA_ZK_SCALAR_V1:"))
		var b8 [8]byte
		binary.BigEndian.PutUint64(b8[:], ctr)
		_, _ = h.Write(b8[:])
		_, _ = h.Write(secret)
		sum := h.Sum(nil)
		// 248 bits fits strictly below BN254 Fr (~253.8 bits) without wraparound bias.
		v := new(big.Int).SetBytes(sum[1:32])
		if v.Sign() > 0 && v.Cmp(bn254ScalarField) < 0 {
			return v, nil
		}
	}
	return nil, errors.New("zk: failed to derive canonical scalar")
}

// HashFields computes a domain-separated, arity-prefixed MiMC-BN254 digest over
// canonical field elements matching in-circuit mimcSumCircuit output identically.
func HashFields(tag uint64, vals ...*big.Int) (*big.Int, error) {
	elems := make([]fr.Element, 0, 2+len(vals))
	var tEl, aEl fr.Element
	tEl.SetUint64(tag)
	aEl.SetUint64(uint64(len(vals)))
	elems = append(elems, tEl, aEl)

	for _, v := range vals {
		if err := ValidateCanonicalScalar(v); err != nil {
			return nil, err
		}
		var el fr.Element
		el.SetBigInt(v)
		elems = append(elems, el)
	}

	h := frmimc.NewHasher()
	h.WriteElements(elems...)
	res := h.SumDigest()
	out := new(big.Int)
	res.BigInt(out)
	return out, nil
}

func mimcSumCircuit(api frontend.API, tag uint64, inputs ...frontend.Variable) (frontend.Variable, error) {
	h, err := mimc.NewMiMC(api)
	if err != nil {
		return nil, err
	}
	h.Write(tag, len(inputs))
	h.Write(inputs...)
	return h.Sum(), nil
}

// MarshalGroth16Proof safely encodes a Groth16 BN254 proof using subgroup-checked encoding.
func MarshalGroth16Proof(p groth16.Proof) ([]byte, error) {
	if p == nil {
		return nil, errors.New("zk: nil proof")
	}
	var buf bytes.Buffer
	if _, err := p.WriteTo(&buf); err != nil {
		return nil, fmt.Errorf("zk: encode proof: %w", err)
	}
	if buf.Len() > maxGroth16ProofBytes {
		return nil, fmt.Errorf("zk: encoded proof length %d exceeds %d", buf.Len(), maxGroth16ProofBytes)
	}
	return buf.Bytes(), nil
}

// UnmarshalGroth16Proof decodes and validates BN254 curve/subgroup points in a proof.
func UnmarshalGroth16Proof(data []byte) (groth16.Proof, error) {
	if len(data) == 0 || len(data) > maxGroth16ProofBytes {
		return nil, errors.New("zk: invalid proof length")
	}
	p := groth16.NewProof(ecc.BN254)
	if _, err := p.ReadFrom(bytes.NewReader(data)); err != nil {
		return nil, fmt.Errorf("zk: decode proof: %w", err)
	}
	return p, nil
}

// MarshalVerifyingKey serializes a BN254 Groth16 VerifyingKey safely.
func MarshalVerifyingKey(vk groth16.VerifyingKey) ([]byte, error) {
	if vk == nil {
		return nil, errors.New("zk: nil verifying key")
	}
	var buf bytes.Buffer
	if _, err := vk.WriteTo(&buf); err != nil {
		return nil, fmt.Errorf("zk: encode verifying key: %w", err)
	}
	return buf.Bytes(), nil
}

// UnmarshalVerifyingKey deserializes and validates a BN254 Groth16 VerifyingKey.
func UnmarshalVerifyingKey(data []byte) (groth16.VerifyingKey, error) {
	if len(data) == 0 || len(data) > maxVerifyingKeyBytes {
		return nil, errors.New("zk: invalid verifying key length")
	}
	vk := groth16.NewVerifyingKey(ecc.BN254)
	if _, err := vk.ReadFrom(bytes.NewReader(data)); err != nil {
		return nil, fmt.Errorf("zk: decode verifying key: %w", err)
	}
	return vk, nil
}

// MarshalProvingKey serializes a BN254 Groth16 ProvingKey safely.
func MarshalProvingKey(pk groth16.ProvingKey) ([]byte, error) {
	if pk == nil {
		return nil, errors.New("zk: nil proving key")
	}
	var buf bytes.Buffer
	if _, err := pk.WriteTo(&buf); err != nil {
		return nil, fmt.Errorf("zk: encode proving key: %w", err)
	}
	return buf.Bytes(), nil
}

// UnmarshalProvingKey deserializes and validates a BN254 Groth16 ProvingKey.
func UnmarshalProvingKey(data []byte) (groth16.ProvingKey, error) {
	if len(data) == 0 || len(data) > maxProvingKeyBytes {
		return nil, errors.New("zk: invalid proving key length")
	}
	pk := groth16.NewProvingKey(ecc.BN254)
	if _, err := pk.ReadFrom(bytes.NewReader(data)); err != nil {
		return nil, fmt.Errorf("zk: decode proving key: %w", err)
	}
	return pk, nil
}

func readBoundedKeyFile(dir, name string) ([]byte, error) {
	return readBoundedFileWithLimit(dir, name, maxVerifyingKeyBytes)
}

func readBoundedFileWithLimit(dir, name string, limit int64) ([]byte, error) {
	cleanDir := filepath.Clean(dir)
	fullPath := filepath.Join(cleanDir, name)
	rel, err := filepath.Rel(cleanDir, fullPath)
	if err != nil || strings.HasPrefix(rel, "..") {
		return nil, fmt.Errorf("zk: invalid key path %q", name)
	}
	info, err := os.Stat(fullPath)
	if err != nil {
		return nil, err
	}
	if info.Size() <= 0 || info.Size() > limit {
		return nil, fmt.Errorf("zk: key file %s size %d out of bounds", name, info.Size())
	}
	data, err := os.ReadFile(fullPath) // #nosec G304 -- validated relative file inside operator-configured key directory
	if err != nil {
		return nil, err
	}
	return data, nil
}

func writeKeyFile(dir, name string, data []byte) error {
	cleanDir := filepath.Clean(dir)
	fullPath := filepath.Join(cleanDir, name)
	rel, err := filepath.Rel(cleanDir, fullPath)
	if err != nil || strings.HasPrefix(rel, "..") {
		return fmt.Errorf("zk: invalid output key path %q", name)
	}
	return os.WriteFile(fullPath, data, 0o600)
}

func parseDigestHex(expectedHex string) ([32]byte, bool, error) {
	var want [32]byte
	trimmed := strings.TrimSpace(expectedHex)
	trimmed = strings.TrimPrefix(strings.TrimPrefix(trimmed, "0x"), "0X")
	if trimmed == "" {
		return want, false, nil
	}
	raw, err := hex.DecodeString(trimmed)
	if err != nil || len(raw) != 32 {
		return want, false, errors.New("zk: verifying_key_sha3 must be a 32-byte hex digest")
	}
	copy(want[:], raw)
	return want, true, nil
}
