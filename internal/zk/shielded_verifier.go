package zk

import (
	"errors"
	"fmt"
	"math/big"

	"github.com/consensys/gnark-crypto/ecc"
	"github.com/consensys/gnark/backend/groth16"
	"github.com/consensys/gnark/frontend"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/shielded"
)

func verifyPublicAssignment(vk groth16.VerifyingKey, publicAssign frontend.Circuit, proofBytes []byte) error {
	if vk == nil {
		return errors.New("zk: nil verifying key")
	}
	proof, err := UnmarshalGroth16Proof(proofBytes)
	if err != nil {
		return err
	}
	pubWitness, err := frontend.NewWitness(publicAssign, ecc.BN254.ScalarField(), frontend.PublicOnly())
	if err != nil {
		return fmt.Errorf("zk: build public witness: %w", err)
	}
	if err := groth16.Verify(proof, vk, pubWitness); err != nil {
		return fmt.Errorf("zk: groth16 verification failed: %w", err)
	}
	return nil
}

func decodeNonZeroFr(b [32]byte, label string) (*big.Int, error) {
	v, err := Bytes32ToCanonicalFr(b)
	if err != nil || v.Sign() == 0 {
		return nil, fmt.Errorf("zk shielded verifier: invalid canonical %s", label)
	}
	return v, nil
}

// NewShieldedZKVerifier constructs a fail-closed Groth16 circuit verifier suitable
// for state.NewStrictShieldedVerifier(zk.NewShieldedZKVerifier(vks)).
func NewShieldedZKVerifier(vks *ShieldedVerifyingKeys) func(tx *core.Transaction, commitmentRoot [32]byte, zkProof []byte) error {
	return func(tx *core.Transaction, commitmentRoot [32]byte, zkProof []byte) error {
		if vks == nil || vks.Shield == nil || vks.Unshield == nil || vks.Transfer == nil {
			return errors.New("zk shielded verifier: nil verifying keys")
		}
		if tx == nil {
			return errors.New("zk shielded verifier: nil transaction")
		}
		if len(zkProof) == 0 {
			return errors.New("zk shielded verifier: missing Groth16 proof")
		}
		chainBI := new(big.Int).SetUint64(tx.ChainID)

		switch tx.Type {
		case core.TxShield:
			cm, _, _, err := shielded.DecodeShieldData(tx.Data)
			if err != nil {
				return err
			}
			cmFr, err := decodeNonZeroFr(cm, "commitment")
			if err != nil {
				return err
			}
			sHi, sLo := AddressTo128Limbs(tx.From)
			amtBI := new(big.Int).SetUint64(tx.Amount)
			bind, err := HashFields(TagShieldBind, cmFr, amtBI, sHi, sLo, chainBI)
			if err != nil {
				return err
			}
			return verifyPublicAssignment(vks.Shield, &ShieldCircuit{
				Commitment: cmFr, Amount: amtBI, SenderHi: sHi, SenderLo: sLo, ChainID: chainBI, BindDigest: bind,
			}, zkProof)

		case core.TxUnshield:
			w, err := shielded.DecodeUnshieldData(tx.Data)
			if err != nil {
				return err
			}
			cmFr, err := decodeNonZeroFr(w.Commitment, "commitment")
			if err != nil {
				return err
			}
			nfFr, err := decodeNonZeroFr(w.Nullifier, "nullifier")
			if err != nil {
				return err
			}
			rHi, rLo := Bytes32To128Limbs(commitmentRoot)
			recHi, recLo := AddressTo128Limbs(tx.To)
			amtBI := new(big.Int).SetUint64(tx.Amount)
			bind, err := HashFields(TagUnshieldBind, cmFr, nfFr, amtBI, rHi, rLo, recHi, recLo, chainBI)
			if err != nil {
				return err
			}
			return verifyPublicAssignment(vks.Unshield, &UnshieldCircuit{
				Commitment: cmFr, Nullifier: nfFr, Amount: amtBI,
				RootHi: rHi, RootLo: rLo, RecipientHi: recHi, RecipientLo: recLo,
				ChainID: chainBI, BindDigest: bind,
			}, zkProof)

		case core.TxShieldedTransfer:
			if tx.Amount != 0 {
				return errors.New("zk shielded verifier: shielded transfer tx.Amount must be 0")
			}
			w, err := shielded.DecodeTransferData(tx.Data)
			if err != nil {
				return err
			}
			inCmFr, err := decodeNonZeroFr(w.Commitment, "input commitment")
			if err != nil {
				return err
			}
			nfFr, err := decodeNonZeroFr(w.Nullifier, "nullifier")
			if err != nil {
				return err
			}
			outCmFr, err := decodeNonZeroFr(w.NewCommitment, "output commitment")
			if err != nil {
				return err
			}
			rHi, rLo := Bytes32To128Limbs(commitmentRoot)
			bind, err := HashFields(TagTransferBind, inCmFr, nfFr, outCmFr, rHi, rLo, chainBI)
			if err != nil {
				return err
			}
			return verifyPublicAssignment(vks.Transfer, &ShieldedTransferCircuit{
				InCommitment: inCmFr, Nullifier: nfFr, OutCommitment: outCmFr,
				RootHi: rHi, RootLo: rLo, ChainID: chainBI, BindDigest: bind,
			}, zkProof)

		default:
			return fmt.Errorf("zk shielded verifier: unsupported tx type 0x%02x", tx.Type)
		}
	}
}
