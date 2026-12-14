package zk

import (
	"crypto/sha3"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"os"

	"github.com/consensys/gnark-crypto/ecc"
	"github.com/consensys/gnark/backend/groth16"
	"github.com/consensys/gnark/constraint"
	"github.com/consensys/gnark/frontend"
	"github.com/consensys/gnark/frontend/cs/r1cs"

	"github.com/oenexa/oenexa/internal/crypto"
)

const (
	shieldVKFile   = "shield.vk"
	unshieldVKFile = "unshield.vk"
	transferVKFile = "transfer.vk"
)

// ShieldedConstraintSystems caches the compiled R1CS systems for all three shielded circuits.
type ShieldedConstraintSystems struct {
	Shield   constraint.ConstraintSystem
	Unshield constraint.ConstraintSystem
	Transfer constraint.ConstraintSystem
}

// ShieldedVerifyingKeys holds the Groth16 VerifyingKeys validated by nodes at runtime.
type ShieldedVerifyingKeys struct {
	Shield   groth16.VerifyingKey
	Unshield groth16.VerifyingKey
	Transfer groth16.VerifyingKey
}

// ShieldedKeys bundles compiled R1CS, ProvingKeys, and VerifyingKeys for provers & tests.
type ShieldedKeys struct {
	CS *ShieldedConstraintSystems
	PK struct {
		Shield   groth16.ProvingKey
		Unshield groth16.ProvingKey
		Transfer groth16.ProvingKey
	}
	VK *ShieldedVerifyingKeys
}

// CompileShieldedCS compiles all three BN254 R1CS shielded circuits deterministically.
func CompileShieldedCS() (*ShieldedConstraintSystems, error) {
	sCS, err := frontend.Compile(ecc.BN254.ScalarField(), r1cs.NewBuilder, &ShieldCircuit{})
	if err != nil {
		return nil, fmt.Errorf("zk: compile ShieldCircuit: %w", err)
	}
	uCS, err := frontend.Compile(ecc.BN254.ScalarField(), r1cs.NewBuilder, &UnshieldCircuit{})
	if err != nil {
		return nil, fmt.Errorf("zk: compile UnshieldCircuit: %w", err)
	}
	tCS, err := frontend.Compile(ecc.BN254.ScalarField(), r1cs.NewBuilder, &ShieldedTransferCircuit{})
	if err != nil {
		return nil, fmt.Errorf("zk: compile ShieldedTransferCircuit: %w", err)
	}
	return &ShieldedConstraintSystems{Shield: sCS, Unshield: uCS, Transfer: tCS}, nil
}

// SetupDevShieldedKeys runs Groth16 setup for dev/test environments; production
// networks load ceremony-generated VerifyingKeys with Digest pinning instead.
func SetupDevShieldedKeys() (*ShieldedKeys, error) {
	cs, err := CompileShieldedCS()
	if err != nil {
		return nil, err
	}
	sPK, sVK, err := groth16.Setup(cs.Shield)
	if err != nil {
		return nil, fmt.Errorf("zk: setup ShieldCircuit: %w", err)
	}
	uPK, uVK, err := groth16.Setup(cs.Unshield)
	if err != nil {
		return nil, fmt.Errorf("zk: setup UnshieldCircuit: %w", err)
	}
	tPK, tVK, err := groth16.Setup(cs.Transfer)
	if err != nil {
		return nil, fmt.Errorf("zk: setup ShieldedTransferCircuit: %w", err)
	}
	keys := &ShieldedKeys{
		CS: cs,
		VK: &ShieldedVerifyingKeys{Shield: sVK, Unshield: uVK, Transfer: tVK},
	}
	keys.PK.Shield = sPK
	keys.PK.Unshield = uPK
	keys.PK.Transfer = tPK
	return keys, nil
}

// Digest computes the deterministic SHA-3-256 fingerprint over all three VerifyingKeys.
func (v *ShieldedVerifyingKeys) Digest() ([32]byte, error) {
	var out [32]byte
	if v == nil || v.Shield == nil || v.Unshield == nil || v.Transfer == nil {
		return out, errors.New("zk: incomplete shielded verifying keys")
	}
	h := sha3.New256()
	_, _ = h.Write([]byte("OENEXA_SHIELDED_VK_BUNDLE_V1:"))
	for _, vk := range []groth16.VerifyingKey{v.Shield, v.Unshield, v.Transfer} {
		raw, err := MarshalVerifyingKey(vk)
		if err != nil {
			return out, err
		}
		_, _ = h.Write(raw)
	}
	copy(out[:], h.Sum(nil))
	return out, nil
}

// DigestHex returns the lowercase hex SHA-3-256 fingerprint of the VK bundle.
func (v *ShieldedVerifyingKeys) DigestHex() (string, error) {
	d, err := v.Digest()
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(d[:]), nil
}

// SaveDir writes the serialized VerifyingKeys to dir (shield.vk, unshield.vk, transfer.vk).
func (v *ShieldedVerifyingKeys) SaveDir(dir string) error {
	if v == nil || v.Shield == nil || v.Unshield == nil || v.Transfer == nil {
		return errors.New("zk: incomplete shielded verifying keys")
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("zk: create key dir: %w", err)
	}
	files := []struct {
		name string
		vk   groth16.VerifyingKey
	}{
		{shieldVKFile, v.Shield},
		{unshieldVKFile, v.Unshield},
		{transferVKFile, v.Transfer},
	}
	for _, item := range files {
		raw, err := MarshalVerifyingKey(item.vk)
		if err != nil {
			return err
		}
		if err := writeKeyFile(dir, item.name, raw); err != nil {
			return err
		}
	}
	return nil
}

// LoadShieldedVerifyingKeys loads shield.vk, unshield.vk, transfer.vk from dir and
// enforces optional SHA-3-256 digest pinning, failing closed on missing or altered keys.
func LoadShieldedVerifyingKeys(dir, expectedSHA3Hex string) (*ShieldedVerifyingKeys, error) {
	if dir == "" {
		return nil, errors.New("zk: verifying_key_dir cannot be empty")
	}
	wantDigest, hasPin, err := parseDigestHex(expectedSHA3Hex)
	if err != nil {
		return nil, err
	}
	loadOne := func(name string) (groth16.VerifyingKey, error) {
		raw, rErr := readBoundedKeyFile(dir, name)
		if rErr != nil {
			return nil, fmt.Errorf("zk: load %s: %w", name, rErr)
		}
		return UnmarshalVerifyingKey(raw)
	}
	sVK, err := loadOne(shieldVKFile)
	if err != nil {
		return nil, err
	}
	uVK, err := loadOne(unshieldVKFile)
	if err != nil {
		return nil, err
	}
	tVK, err := loadOne(transferVKFile)
	if err != nil {
		return nil, err
	}
	vks := &ShieldedVerifyingKeys{Shield: sVK, Unshield: uVK, Transfer: tVK}
	if hasPin {
		gotDigest, dErr := vks.Digest()
		if dErr != nil {
			return nil, dErr
		}
		if gotDigest != wantDigest {
			return nil, fmt.Errorf("zk: verifying key digest mismatch: got %x, want %x", gotDigest[:8], wantDigest[:8])
		}
	}
	return vks, nil
}

func proveCircuit(cs constraint.ConstraintSystem, pk groth16.ProvingKey, assign frontend.Circuit) ([]byte, error) {
	if cs == nil || pk == nil {
		return nil, errors.New("zk: missing compiled circuit or proving key")
	}
	w, err := frontend.NewWitness(assign, ecc.BN254.ScalarField())
	if err != nil {
		return nil, fmt.Errorf("zk: build witness: %w", err)
	}
	proof, err := groth16.Prove(cs, pk, w)
	if err != nil {
		return nil, fmt.Errorf("zk: groth16 prove: %w", err)
	}
	return MarshalGroth16Proof(proof)
}

// ProveShield creates a zero-knowledge TxShield proof and returns the canonical
// BN254 note commitment alongside the serialized Groth16 proof.
func ProveShield(
	keys *ShieldedKeys,
	amount uint64,
	senderAddr [crypto.AddressSize]byte,
	chainID uint64,
	ownerHash, rho, rcm *big.Int,
) ([32]byte, []byte, error) {
	var cmBytes [32]byte
	if keys == nil || keys.CS == nil || keys.PK.Shield == nil {
		return cmBytes, nil, errors.New("zk: incomplete shielded proving keys")
	}
	cmBytes, err := ComputeShieldedNoteCommitment(amount, ownerHash, rho, rcm)
	if err != nil {
		return cmBytes, nil, err
	}
	cmFr, _ := Bytes32ToCanonicalFr(cmBytes)
	sHi, sLo := AddressTo128Limbs(senderAddr)
	amtBI := new(big.Int).SetUint64(amount)
	chainBI := new(big.Int).SetUint64(chainID)
	bind, err := HashFields(TagShieldBind, cmFr, amtBI, sHi, sLo, chainBI)
	if err != nil {
		return cmBytes, nil, err
	}
	assign := &ShieldCircuit{
		OwnerHash:  ownerHash,
		Rho:        rho,
		Rcm:        rcm,
		Commitment: cmFr,
		Amount:     amtBI,
		SenderHi:   sHi,
		SenderLo:   sLo,
		ChainID:    chainBI,
		BindDigest: bind,
	}
	proof, err := proveCircuit(keys.CS.Shield, keys.PK.Shield, assign)
	return cmBytes, proof, err
}

// ProveUnshield generates a Groth16 proof authorizing withdrawal of a shielded note
// into recipientAddr anchored at treeRoot and ChainID.
func ProveUnshield(
	keys *ShieldedKeys,
	sk, rho, rcm *big.Int,
	amount uint64,
	treeRoot [32]byte,
	recipientAddr [crypto.AddressSize]byte,
	chainID uint64,
) (cmBytes, nfBytes [32]byte, proof []byte, err error) {
	if keys == nil || keys.CS == nil || keys.PK.Unshield == nil {
		return cmBytes, nfBytes, nil, errors.New("zk: incomplete unshield proving keys")
	}
	ownerHash, err := OwnerHashFromSpendingKey(sk)
	if err != nil {
		return cmBytes, nfBytes, nil, err
	}
	cmBytes, err = ComputeShieldedNoteCommitment(amount, ownerHash, rho, rcm)
	if err != nil {
		return cmBytes, nfBytes, nil, err
	}
	nfBytes, err = ComputeShieldedNullifier(sk, rho, cmBytes)
	if err != nil {
		return cmBytes, nfBytes, nil, err
	}
	cmFr, _ := Bytes32ToCanonicalFr(cmBytes)
	nfFr, _ := Bytes32ToCanonicalFr(nfBytes)
	rHi, rLo := Bytes32To128Limbs(treeRoot)
	recHi, recLo := AddressTo128Limbs(recipientAddr)
	amtBI := new(big.Int).SetUint64(amount)
	chainBI := new(big.Int).SetUint64(chainID)
	bind, err := HashFields(TagUnshieldBind, cmFr, nfFr, amtBI, rHi, rLo, recHi, recLo, chainBI)
	if err != nil {
		return cmBytes, nfBytes, nil, err
	}
	assign := &UnshieldCircuit{
		SpendingKey: sk,
		Rho:         rho,
		Rcm:         rcm,
		Commitment:  cmFr,
		Nullifier:   nfFr,
		Amount:      amtBI,
		RootHi:      rHi,
		RootLo:      rLo,
		RecipientHi: recHi,
		RecipientLo: recLo,
		ChainID:     chainBI,
		BindDigest:  bind,
	}
	proof, err = proveCircuit(keys.CS.Unshield, keys.PK.Unshield, assign)
	return cmBytes, nfBytes, proof, err
}

// ProveShieldedTransfer creates a Groth16 proof spending (sk, inValue, inRho, inRcm)
// into a confidential output commitment of equal hidden value.
func ProveShieldedTransfer(
	keys *ShieldedKeys,
	sk *big.Int,
	inValue uint64,
	inRho, inRcm *big.Int,
	outOwnerHash, outRho, outRcm *big.Int,
	treeRoot [32]byte,
	chainID uint64,
) (inCm, nf, outCm [32]byte, proof []byte, err error) {
	if keys == nil || keys.CS == nil || keys.PK.Transfer == nil {
		return inCm, nf, outCm, nil, errors.New("zk: incomplete transfer proving keys")
	}
	inOwnerHash, err := OwnerHashFromSpendingKey(sk)
	if err != nil {
		return inCm, nf, outCm, nil, err
	}
	inCm, err = ComputeShieldedNoteCommitment(inValue, inOwnerHash, inRho, inRcm)
	if err != nil {
		return inCm, nf, outCm, nil, err
	}
	nf, err = ComputeShieldedNullifier(sk, inRho, inCm)
	if err != nil {
		return inCm, nf, outCm, nil, err
	}
	outCm, err = ComputeShieldedNoteCommitment(inValue, outOwnerHash, outRho, outRcm)
	if err != nil {
		return inCm, nf, outCm, nil, err
	}
	inCmFr, _ := Bytes32ToCanonicalFr(inCm)
	nfFr, _ := Bytes32ToCanonicalFr(nf)
	outCmFr, _ := Bytes32ToCanonicalFr(outCm)
	rHi, rLo := Bytes32To128Limbs(treeRoot)
	chainBI := new(big.Int).SetUint64(chainID)
	bind, err := HashFields(TagTransferBind, inCmFr, nfFr, outCmFr, rHi, rLo, chainBI)
	if err != nil {
		return inCm, nf, outCm, nil, err
	}
	assign := &ShieldedTransferCircuit{
		SpendingKey:   sk,
		InValue:       new(big.Int).SetUint64(inValue),
		InRho:         inRho,
		InRcm:         inRcm,
		OutOwnerHash:  outOwnerHash,
		OutRho:        outRho,
		OutRcm:        outRcm,
		InCommitment:  inCmFr,
		Nullifier:     nfFr,
		OutCommitment: outCmFr,
		RootHi:        rHi,
		RootLo:        rLo,
		ChainID:       chainBI,
		BindDigest:    bind,
	}
	proof, err = proveCircuit(keys.CS.Transfer, keys.PK.Transfer, assign)
	return inCm, nf, outCm, proof, err
}
