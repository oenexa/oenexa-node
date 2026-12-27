package state

import (
	"errors"
	"fmt"
	"math/bits"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/vm"
)

// TxResult holds the outcome of applying a single transaction.
//
// Fee split (EIP-1559 model):
//
//	FeeCollected = GasUsed × tx.GasPrice (total deducted from sender)
//	BurnedFee = GasUsed × baseFee (removed from supply — deflationary)
//	ValidatorTip = FeeCollected − BurnedFee (goes to block validator)
type TxResult struct {
	GasUsed      uint64
	FeeCollected uint64 // total fee paid by sender (gasUsed × gasPrice)
	BurnedFee    uint64 // baseFee portion — burned, not credited to anyone
	ValidatorTip uint64 // priority tip credited to the validator
	Success      bool
	Error        error
	ReturnData   []byte
	Logs         [][]byte
}

// ApplyTransaction executes a transaction against the state.
//
//   - baseFee is the current block's base fee per gas (oenexa).
//     Transactions whose GasPrice < baseFee are rejected.
//   - execVM may be nil for transfer-only operation.
func ApplyTransaction(
	st *DB,
	tx *core.Transaction,
	remainingBlockGas uint64,
	execVM *vm.VM,
	baseFee uint64,
) (*TxResult, error) {
	return ApplyTransactionWithBlockContext(st, tx, remainingBlockGas, execVM, baseFee, 0, 0, false)
}

// ApplyTransactionWithBlockContext executes tx with explicit block height, block timestamp,
// and read-only VM flag (used by onxc_call and block execution).
func ApplyTransactionWithBlockContext(
	st *DB,
	tx *core.Transaction,
	remainingBlockGas uint64,
	execVM *vm.VM,
	baseFee uint64,
	blockHeight uint64,
	blockTime int64,
	readOnly bool,
) (*TxResult, error) {
	if st == nil || tx == nil {
		return nil, errors.New("state or transaction is nil")
	}

	// ── Intrinsic gas ────────────────────────────────────────────────────────
	intrinsic := IntrinsicGas(tx)
	if intrinsic > tx.GasLimit {
		return nil, errors.New("gas limit below intrinsic cost")
	}
	if tx.GasLimit > remainingBlockGas {
		return nil, errors.New("tx gas limit exceeds the remaining block gas")
	}

	// ── Base-fee check (EIP-1559) ────────────────────────────────────────────
	if tx.GasPrice < baseFee {
		return nil, fmt.Errorf("gas price %d below current base fee %d", tx.GasPrice, baseFee)
	}

	// ── Sender account checks (overflow-safe) ───────────────────────────────
	hi, maxCost := bits.Mul64(tx.GasLimit, tx.GasPrice)
	if hi != 0 {
		return nil, errors.New("integer overflow in max gas cost")
	}
	requiredBalance := maxCost
	if tx.Type == core.TxTransfer || tx.Type == core.TxDeploy || tx.Type == core.TxCall ||
		tx.Type == core.TxShield || tx.Type == core.TxStake {
		var carry uint64
		requiredBalance, carry = bits.Add64(requiredBalance, tx.Amount, 0)
		if carry != 0 {
			return nil, errors.New("integer overflow in required balance")
		}
	}

	sender := st.GetAccount(tx.From)
	if sender.Balance < requiredBalance {
		return nil, errors.New("insufficient balance")
	}
	if sender.Nonce != tx.Nonce {
		return nil, fmt.Errorf("nonce mismatch: expected %d, got %d", sender.Nonce, tx.Nonce)
	}

	// ── Pre-deduct max gas cost & increment nonce ────────────────────────────
	sender.Balance -= maxCost
	sender.Nonce++
	st.SetAccount(tx.From, sender)

	// Snapshot state only before contract deploy/call payload execution so reverts
	// roll back transfers and storage mutations cleanly while preserving fee/nonce.
	var execSnap *DB
	if tx.Type == core.TxDeploy || tx.Type == core.TxCall {
		execSnap = st.Snapshot()
	}

	// ── Dispatch by tx type ──────────────────────────────────────────────────
	var gasUsed uint64
	var returnData []byte
	var logs [][]byte
	var execErr error

	switch tx.Type {
	case core.TxTransfer:
		gasUsed = core.GasTransfer
		execErr = applyTransfer(st, tx)

	case core.TxDeploy:
		gasUsed, returnData, logs, execErr = applyDeployWithContext(st, tx, execVM, intrinsic, blockHeight, blockTime)

	case core.TxCall:
		gasUsed, returnData, logs, execErr = applyCallWithContext(st, tx, execVM, tx.GasLimit-intrinsic, intrinsic, blockHeight, blockTime, readOnly)

	case core.TxStake:
		gasUsed = core.GasStake
		execErr = applyStake(st, tx)

	case core.TxUnstake:
		gasUsed = core.GasUnstake
		execErr = applyUnstake(st, tx)

	case core.TxShield:
		gasUsed = core.GasShield
		execErr = applyShield(st, tx)

	case core.TxUnshield:
		gasUsed = core.GasUnshield
		execErr = applyUnshield(st, tx)

	case core.TxShieldedTransfer:
		gasUsed = core.GasShieldedTransfer
		execErr = applyShieldedTransfer(st, tx)

	default:
		gasUsed = intrinsic
		execErr = fmt.Errorf("unknown tx type: 0x%02x", tx.Type)
	}

	if execErr != nil && execSnap != nil {
		st.Apply(execSnap)
	}
	if gasUsed > tx.GasLimit {
		gasUsed = tx.GasLimit
	}

	// ── Refund unused gas ────────────────────────────────────────────────────
	if gasUsed < tx.GasLimit {
		_, refund := bits.Mul64(tx.GasLimit-gasUsed, tx.GasPrice)
		sender = st.GetAccount(tx.From)
		newBal, carry := bits.Add64(sender.Balance, refund, 0)
		if carry != 0 {
			if execSnap != nil {
				st.Apply(execSnap)
			}
			return nil, errors.New("integer overflow in gas refund")
		}
		sender.Balance = newBal
		st.SetAccount(tx.From, sender)
	}

	// ── Fee split: burn baseFee portion, tip goes to validator ───────────────
	hi, feeCollected := bits.Mul64(gasUsed, tx.GasPrice)
	if hi != 0 {
		return nil, errors.New("integer overflow in fee collected")
	}

	effectiveBaseFee := baseFee
	_, burnedFee := bits.Mul64(gasUsed, effectiveBaseFee)
	validatorTip := feeCollected - burnedFee // priority tip = gasPrice − baseFee

	success := execErr == nil
	return &TxResult{
		GasUsed:      gasUsed,
		FeeCollected: feeCollected,
		BurnedFee:    burnedFee,
		ValidatorTip: validatorTip,
		Success:      success,
		Error:        execErr,
		ReturnData:   returnData,
		Logs:         logs,
	}, nil
}

// ─────────────────────────────────────────────────────────────────────────────
// Transfer
// ─────────────────────────────────────────────────────────────────────────────

func applyTransfer(st *DB, tx *core.Transaction) error {
	sender := st.GetAccount(tx.From)
	if sender.Balance < tx.Amount {
		return errors.New("insufficient balance for transfer")
	}
	if tx.From == tx.To {
		return nil
	}

	recipient := st.GetAccount(tx.To)
	newBal, carry := bits.Add64(recipient.Balance, tx.Amount, 0)
	if carry != 0 {
		return errors.New("integer overflow in transfer recipient balance")
	}

	sender.Balance -= tx.Amount
	st.SetAccount(tx.From, sender)

	recipient.Balance = newBal
	st.SetAccount(tx.To, recipient)

	return nil
}

// ─────────────────────────────────────────────────────────────────────────────
// Deploy
// ─────────────────────────────────────────────────────────────────────────────

// ─────────────────────────────────────────────────────────────────────────────
// Call
// ─────────────────────────────────────────────────────────────────────────────

// ─────────────────────────────────────────────────────────────────────────────
// Staking (TxStake / TxUnstake)
// ─────────────────────────────────────────────────────────────────────────────

// ─────────────────────────────────────────────────────────────────────────────
// Shield (t-addr -> z-addr)
// ─────────────────────────────────────────────────────────────────────────────

// ─────────────────────────────────────────────────────────────────────────────
// Unshield (z-addr -> t-addr)
// ─────────────────────────────────────────────────────────────────────────────

// ─────────────────────────────────────────────────────────────────────────────
// Shielded Transfer (z-addr -> z-addr)
// ─────────────────────────────────────────────────────────────────────────────

// ─────────────────────────────────────────────────────────────────────────────
// IntrinsicGas
// ─────────────────────────────────────────────────────────────────────────────
