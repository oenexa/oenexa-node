package state

import (
	"errors"
	"fmt"
	"math/bits"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

// ErrShieldedPoolDisabled is returned when shielded operations are invoked
// without a registered, audited zero-knowledge proof verifier.
var ErrShieldedPoolDisabled = errors.New("shielded pool disabled: no audited ZK proof verifier registered")

// BondAccountAddress returns the deterministic state address holding a staker's
// bonded ONXC balance delegated to validatorAddr, preserving supply conservation.
func BondAccountAddress(staker, validatorAddr [crypto.AddressSize]byte) [crypto.AddressSize]byte {
	return crypto.HashMany([]byte("OENEXA_BOND_V1:"), staker[:], validatorAddr[:])
}

// GetBondedStake returns the bonded ONXC balance delegated from staker to validatorAddr.
func GetBondedStake(st *DB, staker, validatorAddr [crypto.AddressSize]byte) uint64 {
	if st == nil {
		return 0
	}
	return st.GetAccount(BondAccountAddress(staker, validatorAddr)).Balance
}

func applyStake(st *DB, tx *core.Transaction) error {
	if tx.Amount == 0 {
		return errors.New("stake amount must be positive")
	}
	if tx.To == [crypto.AddressSize]byte{} {
		return errors.New("stake validator target must not be zero")
	}
	sender := st.GetAccount(tx.From)
	if sender.Balance < tx.Amount {
		return errors.New("insufficient balance for stake")
	}
	bondAddr := BondAccountAddress(tx.From, tx.To)
	bondAcc := st.GetAccount(bondAddr)
	newBondBal, carry := bits.Add64(bondAcc.Balance, tx.Amount, 0)
	if carry != 0 {
		return errors.New("integer overflow in bonded stake balance")
	}
	sender.Balance -= tx.Amount
	st.SetAccount(tx.From, sender)
	bondAcc.Balance = newBondBal
	st.SetAccount(bondAddr, bondAcc)
	return nil
}

func applyUnstake(st *DB, tx *core.Transaction) error {
	if tx.Amount == 0 {
		return errors.New("unstake amount must be positive")
	}
	if tx.To == [crypto.AddressSize]byte{} {
		return errors.New("unstake validator target must not be zero")
	}
	bondAddr := BondAccountAddress(tx.From, tx.To)
	bondAcc := st.GetAccount(bondAddr)
	if bondAcc.Balance < tx.Amount {
		return errors.New("insufficient bonded stake to unstake")
	}
	sender := st.GetAccount(tx.From)
	newBal, carry := bits.Add64(sender.Balance, tx.Amount, 0)
	if carry != 0 {
		return errors.New("integer overflow in unstake recipient balance")
	}
	bondAcc.Balance -= tx.Amount
	st.SetAccount(bondAddr, bondAcc)
	sender.Balance = newBal
	st.SetAccount(tx.From, sender)
	return nil
}

func applyShield(st *DB, tx *core.Transaction) error {
	verifier := st.ShieldedVerifier()
	if verifier == nil {
		return ErrShieldedPoolDisabled
	}
	if err := verifier(st, tx); err != nil {
		return fmt.Errorf("shield proof verification failed: %w", err)
	}
	if tx.Amount == 0 {
		return errors.New("shield amount must be positive")
	}
	if len(tx.Data) < 32 {
		return errors.New("invalid note commitment length")
	}
	sender := st.GetAccount(tx.From)
	if sender.Balance < tx.Amount {
		return errors.New("insufficient balance for shield")
	}
	sender.Balance -= tx.Amount
	st.SetAccount(tx.From, sender)

	st.CreditShieldedPool(tx.Amount)

	var cm [32]byte
	copy(cm[:], tx.Data[:32])
	if _, err := st.AppendNoteCommitment(cm); err != nil {
		sender.Balance += tx.Amount
		st.SetAccount(tx.From, sender)
		_ = st.DebitShieldedPool(tx.Amount)
		return err
	}
	return nil
}

func applyUnshield(st *DB, tx *core.Transaction) error {
	verifier := st.ShieldedVerifier()
	if verifier == nil {
		return ErrShieldedPoolDisabled
	}
	if tx.Amount == 0 {
		return errors.New("unshield amount must be positive")
	}
	if len(tx.Data) < 32 {
		return errors.New("invalid nullifier length")
	}
	if err := verifier(st, tx); err != nil {
		return fmt.Errorf("unshield proof verification failed: %w", err)
	}
	recipient := st.GetAccount(tx.To)
	newBal, carry := bits.Add64(recipient.Balance, tx.Amount, 0)
	if carry != 0 {
		return errors.New("integer overflow in unshield recipient balance")
	}

	var nf [32]byte
	copy(nf[:], tx.Data[:32])
	if err := st.DebitShieldedPool(tx.Amount); err != nil {
		return fmt.Errorf("insufficient shielded pool balance: %w", err)
	}
	if err := st.AddNullifier(nf); err != nil {
		st.CreditShieldedPool(tx.Amount)
		return err
	}

	recipient.Balance = newBal
	st.SetAccount(tx.To, recipient)

	return nil
}

func applyShieldedTransfer(st *DB, tx *core.Transaction) error {
	verifier := st.ShieldedVerifier()
	if verifier == nil {
		return ErrShieldedPoolDisabled
	}
	if len(tx.Data) < 64 {
		return errors.New("invalid shielded transfer payload")
	}
	if err := verifier(st, tx); err != nil {
		return fmt.Errorf("shielded transfer proof verification failed: %w", err)
	}
	var nf, cm [32]byte
	copy(nf[:], tx.Data[:32])
	copy(cm[:], tx.Data[32:64])

	if err := st.AddNullifier(nf); err != nil {
		return err
	}
	if _, err := st.AppendNoteCommitment(cm); err != nil {
		st.RemoveNullifier(nf)
		return err
	}
	return nil
}

// IntrinsicGas returns the base gas cost before execution.
func IntrinsicGas(tx *core.Transaction) uint64 {
	switch tx.Type {
	case core.TxTransfer:
		return core.GasTransfer
	case core.TxDeploy:
		return core.GasDeploy + uint64(len(tx.Data))*68
	case core.TxCall:
		return core.GasCall + uint64(len(tx.Data))*16
	case core.TxStake:
		return core.GasStake
	case core.TxUnstake:
		return core.GasUnstake
	case core.TxShield:
		return core.GasShield
	case core.TxUnshield:
		return core.GasUnshield
	case core.TxShieldedTransfer:
		return core.GasShieldedTransfer
	default:
		return core.GasTransfer
	}
}
