package zk

import (
	"errors"
	"fmt"
	"math/big"

	"github.com/consensys/gnark/frontend"
	"github.com/consensys/gnark/std/math/bits"
)

// OwnerHashFromSpendingKey derives the shielded owner public commitment scalar
// OwnerHash = MiMC(TagOwner, sk) matching UnshieldCircuit & ShieldedTransferCircuit.
func OwnerHashFromSpendingKey(sk *big.Int) (*big.Int, error) {
	if err := ValidateCanonicalScalar(sk); err != nil {
		return nil, err
	}
	if sk.Sign() == 0 {
		return nil, errors.New("zk: zero spending key")
	}
	return HashFields(TagOwner, sk)
}

// ComputeShieldedNoteCommitment derives the canonical 32-byte BN254 MiMC note
// commitment verified inside ShieldCircuit, UnshieldCircuit, and ShieldedTransferCircuit.
func ComputeShieldedNoteCommitment(value uint64, ownerHash, rho, rcm *big.Int) ([32]byte, error) {
	if value == 0 {
		return [32]byte{}, errors.New("zk: note value must be positive")
	}
	if err := requireNonZeroScalars(ownerHash, rho, rcm); err != nil {
		return [32]byte{}, err
	}
	cm, err := HashFields(TagShieldCM, new(big.Int).SetUint64(value), ownerHash, rho, rcm)
	if err != nil {
		return [32]byte{}, err
	}
	return CanonicalBytesFromBigInt(cm)
}

// ComputeShieldedNullifier derives the deterministic 32-byte BN254 MiMC nullifier
// nf = MiMC(TagNullifier, sk, rho, cm) pinned inside UnshieldCircuit & ShieldedTransferCircuit.
func ComputeShieldedNullifier(sk, rho *big.Int, cm [32]byte) ([32]byte, error) {
	if err := requireNonZeroScalars(sk, rho); err != nil {
		return [32]byte{}, err
	}
	cmFr, err := Bytes32ToCanonicalFr(cm)
	if err != nil {
		return [32]byte{}, fmt.Errorf("zk: note commitment: %w", err)
	}
	if cmFr.Sign() == 0 {
		return [32]byte{}, errors.New("zk: zero commitment")
	}
	nf, err := HashFields(TagNullifier, sk, rho, cmFr)
	if err != nil {
		return [32]byte{}, err
	}
	return CanonicalBytesFromBigInt(nf)
}

func requireNonZeroScalars(vals ...*big.Int) error {
	for _, v := range vals {
		if err := ValidateCanonicalScalar(v); err != nil {
			return err
		}
		if v.Sign() == 0 {
			return errors.New("zk: scalar must be non-zero")
		}
	}
	return nil
}

// ShieldCircuit proves well-formed encrypted note creation for TxShield deposits
// without revealing OwnerHash, Rho, or Rcm, while pinning public Amount, Sender, and ChainID.
type ShieldCircuit struct {
	OwnerHash frontend.Variable
	Rho       frontend.Variable
	Rcm       frontend.Variable

	Commitment frontend.Variable `gnark:",public"`
	Amount     frontend.Variable `gnark:",public"`
	SenderHi   frontend.Variable `gnark:",public"`
	SenderLo   frontend.Variable `gnark:",public"`
	ChainID    frontend.Variable `gnark:",public"`
	BindDigest frontend.Variable `gnark:",public"`
}

// Define declares all R1CS constraints for ShieldCircuit.
func (c *ShieldCircuit) Define(api frontend.API) error {
	_ = bits.ToBinary(api, c.Amount, bits.WithNbDigits(64))
	api.AssertIsDifferent(c.Amount, 0)
	api.AssertIsDifferent(c.OwnerHash, 0)
	api.AssertIsDifferent(c.Rho, 0)
	api.AssertIsDifferent(c.Rcm, 0)

	cm, err := mimcSumCircuit(api, TagShieldCM, c.Amount, c.OwnerHash, c.Rho, c.Rcm)
	if err != nil {
		return err
	}
	api.AssertIsEqual(cm, c.Commitment)

	bind, err := mimcSumCircuit(api, TagShieldBind, c.Commitment, c.Amount, c.SenderHi, c.SenderLo, c.ChainID)
	if err != nil {
		return err
	}
	api.AssertIsEqual(bind, c.BindDigest)
	return nil
}

// UnshieldCircuit proves note ownership, preimage opening, exact amount equality,
// and deterministic nullifier derivation for TxUnshield withdrawals.
type UnshieldCircuit struct {
	SpendingKey frontend.Variable
	Rho         frontend.Variable
	Rcm         frontend.Variable

	Commitment  frontend.Variable `gnark:",public"`
	Nullifier   frontend.Variable `gnark:",public"`
	Amount      frontend.Variable `gnark:",public"`
	RootHi      frontend.Variable `gnark:",public"`
	RootLo      frontend.Variable `gnark:",public"`
	RecipientHi frontend.Variable `gnark:",public"`
	RecipientLo frontend.Variable `gnark:",public"`
	ChainID     frontend.Variable `gnark:",public"`
	BindDigest  frontend.Variable `gnark:",public"`
}

// Define declares all R1CS constraints for UnshieldCircuit.
func (c *UnshieldCircuit) Define(api frontend.API) error {
	_ = bits.ToBinary(api, c.Amount, bits.WithNbDigits(64))
	api.AssertIsDifferent(c.Amount, 0)
	api.AssertIsDifferent(c.SpendingKey, 0)
	api.AssertIsDifferent(c.Rho, 0)
	api.AssertIsDifferent(c.Rcm, 0)

	ownerHash, err := mimcSumCircuit(api, TagOwner, c.SpendingKey)
	if err != nil {
		return err
	}
	api.AssertIsDifferent(ownerHash, 0)

	cm, err := mimcSumCircuit(api, TagShieldCM, c.Amount, ownerHash, c.Rho, c.Rcm)
	if err != nil {
		return err
	}
	api.AssertIsEqual(cm, c.Commitment)

	nf, err := mimcSumCircuit(api, TagNullifier, c.SpendingKey, c.Rho, c.Commitment)
	if err != nil {
		return err
	}
	api.AssertIsEqual(nf, c.Nullifier)

	bind, err := mimcSumCircuit(api, TagUnshieldBind,
		c.Commitment, c.Nullifier, c.Amount, c.RootHi, c.RootLo, c.RecipientHi, c.RecipientLo, c.ChainID)
	if err != nil {
		return err
	}
	api.AssertIsEqual(bind, c.BindDigest)
	return nil
}

// ShieldedTransferCircuit proves input note ownership, nullifier derivation,
// new note construction, and private hidden value conservation (InValue == OutValue).
type ShieldedTransferCircuit struct {
	SpendingKey  frontend.Variable
	InValue      frontend.Variable
	InRho        frontend.Variable
	InRcm        frontend.Variable
	OutOwnerHash frontend.Variable
	OutRho       frontend.Variable
	OutRcm       frontend.Variable

	InCommitment  frontend.Variable `gnark:",public"`
	Nullifier     frontend.Variable `gnark:",public"`
	OutCommitment frontend.Variable `gnark:",public"`
	RootHi        frontend.Variable `gnark:",public"`
	RootLo        frontend.Variable `gnark:",public"`
	ChainID       frontend.Variable `gnark:",public"`
	BindDigest    frontend.Variable `gnark:",public"`
}

// Define declares all R1CS constraints for ShieldedTransferCircuit.
func (c *ShieldedTransferCircuit) Define(api frontend.API) error {
	_ = bits.ToBinary(api, c.InValue, bits.WithNbDigits(64))
	api.AssertIsDifferent(c.InValue, 0)
	api.AssertIsDifferent(c.SpendingKey, 0)
	api.AssertIsDifferent(c.InRho, 0)
	api.AssertIsDifferent(c.InRcm, 0)
	api.AssertIsDifferent(c.OutOwnerHash, 0)
	api.AssertIsDifferent(c.OutRho, 0)
	api.AssertIsDifferent(c.OutRcm, 0)
	api.AssertIsDifferent(c.InCommitment, c.OutCommitment)
	api.AssertIsDifferent(c.Nullifier, c.OutCommitment)

	inOwnerHash, err := mimcSumCircuit(api, TagOwner, c.SpendingKey)
	if err != nil {
		return err
	}
	api.AssertIsDifferent(inOwnerHash, 0)

	inCm, err := mimcSumCircuit(api, TagShieldCM, c.InValue, inOwnerHash, c.InRho, c.InRcm)
	if err != nil {
		return err
	}
	api.AssertIsEqual(inCm, c.InCommitment)

	nf, err := mimcSumCircuit(api, TagNullifier, c.SpendingKey, c.InRho, c.InCommitment)
	if err != nil {
		return err
	}
	api.AssertIsEqual(nf, c.Nullifier)

	outCm, err := mimcSumCircuit(api, TagShieldCM, c.InValue, c.OutOwnerHash, c.OutRho, c.OutRcm)
	if err != nil {
		return err
	}
	api.AssertIsEqual(outCm, c.OutCommitment)

	bind, err := mimcSumCircuit(api, TagTransferBind,
		c.InCommitment, c.Nullifier, c.OutCommitment, c.RootHi, c.RootLo, c.ChainID)
	if err != nil {
		return err
	}
	api.AssertIsEqual(bind, c.BindDigest)
	return nil
}
