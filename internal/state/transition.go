package state

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math/bits"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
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
	var execErr error

	switch tx.Type {
	case core.TxTransfer:
		gasUsed, execErr = applyTransfer(st, tx)

	case core.TxDeploy:
		gasUsed, returnData, execErr = applyDeploy(st, tx, execVM)

	case core.TxCall:
		gasUsed, returnData, execErr = applyCall(st, tx, execVM, tx.GasLimit-intrinsic, intrinsic)

	case core.TxStake:
		gasUsed, execErr = applyStake(st, tx)

	case core.TxUnstake:
		gasUsed, execErr = applyUnstake(st, tx)

	case core.TxShield:
		gasUsed, execErr = applyShield(st, tx)

	case core.TxUnshield:
		gasUsed, execErr = applyUnshield(st, tx)

	case core.TxShieldedTransfer:
		gasUsed, execErr = applyShieldedTransfer(st, tx)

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
	}, nil
}

// ─────────────────────────────────────────────────────────────────────────────
// Transfer
// ─────────────────────────────────────────────────────────────────────────────

func applyTransfer(st *DB, tx *core.Transaction) (uint64, error) {
	sender := st.GetAccount(tx.From)
	if sender.Balance < tx.Amount {
		return core.GasTransfer, errors.New("insufficient balance for transfer")
	}
	if tx.From == tx.To {
		return core.GasTransfer, nil
	}

	recipient := st.GetAccount(tx.To)
	newBal, carry := bits.Add64(recipient.Balance, tx.Amount, 0)
	if carry != 0 {
		return core.GasTransfer, errors.New("integer overflow in transfer recipient balance")
	}

	sender.Balance -= tx.Amount
	st.SetAccount(tx.From, sender)

	recipient.Balance = newBal
	st.SetAccount(tx.To, recipient)

	return core.GasTransfer, nil
}

// ─────────────────────────────────────────────────────────────────────────────
// Deploy
// ─────────────────────────────────────────────────────────────────────────────

func applyDeploy(
	st *DB,
	tx *core.Transaction,
	execVM *vm.VM,
) (uint64, []byte, error) {

	if len(tx.Data) == 0 {
		return core.GasDeploy, nil, errors.New("deploy tx has no bytecode")
	}

	// Contract address = SHA-3-256(deployer ‖ nonce).
	var nonceBytes [8]byte
	binary.BigEndian.PutUint64(nonceBytes[:], tx.Nonce)
	contractAddr := crypto.HashMany(tx.From[:], nonceBytes[:])

	codeHash := crypto.Hash256(tx.Data)

	contract := st.GetAccount(contractAddr)
	if contract.CodeHash != crypto.ZeroHash {
		return core.GasDeploy, nil, errors.New("contract address already deployed")
	}
	contract.CodeHash = codeHash

	if tx.Amount > 0 {
		sender := st.GetAccount(tx.From)
		if sender.Balance < tx.Amount {
			return core.GasDeploy, nil, errors.New("insufficient balance for deploy endowment")
		}
		sender.Balance -= tx.Amount
		st.SetAccount(tx.From, sender)

		contract = st.GetAccount(contractAddr)
		contract.CodeHash = codeHash
		newBal, carry := bits.Add64(contract.Balance, tx.Amount, 0)
		if carry != 0 {
			return core.GasDeploy, nil, errors.New("integer overflow in contract endowment")
		}
		contract.Balance = newBal
	}
	st.SetAccount(contractAddr, contract)
	st.SetCode(codeHash, tx.Data)

	gasUsed := core.GasDeploy
	if execVM != nil {
		ctx := context.Background()
		if err := execVM.Deploy(ctx, contractAddr, tx.Data); err != nil {
			return core.GasDeploy, nil, fmt.Errorf("deploy failed: %w", err)
		}
		ec := &vm.ExecutionContext{
			State:        st,
			ContractAddr: contractAddr,
			CallerAddr:   tx.From,
			Value:        tx.Amount,
			BlockHeight:  0,
			GasLimit:     tx.GasLimit - core.GasDeploy,
		}
		_, initErr := execVM.Call(context.WithValue(ctx, vm.ExecCtxKey{}, ec),
			ec, codeHash, "_init")
		gasUsed += ec.TotalGasUsed()
		if initErr != nil && !errors.Is(initErr, vm.ErrFunctionNotFound) {
			return gasUsed, nil, fmt.Errorf("deploy _init reverted: %w", initErr)
		}
	}

	return gasUsed, contractAddr[:], nil
}

// ─────────────────────────────────────────────────────────────────────────────
// Call
// ─────────────────────────────────────────────────────────────────────────────

func applyCall(
	st *DB,
	tx *core.Transaction,
	execVM *vm.VM,
	gasAvail uint64,
	intrinsic uint64,
) (uint64, []byte, error) {

	contractAcct := st.GetAccount(tx.To)
	if contractAcct.CodeHash == crypto.ZeroHash {
		return intrinsic, nil, errors.New("call target is not a contract")
	}

	if tx.Amount > 0 {
		sender := st.GetAccount(tx.From)
		if sender.Balance < tx.Amount {
			return intrinsic, nil, errors.New("insufficient balance for call value")
		}
		sender.Balance -= tx.Amount
		st.SetAccount(tx.From, sender)

		contractAcct = st.GetAccount(tx.To)
		newBal, carry := bits.Add64(contractAcct.Balance, tx.Amount, 0)
		if carry != 0 {
			return intrinsic, nil, errors.New("integer overflow in contract balance")
		}
		contractAcct.Balance = newBal
		st.SetAccount(tx.To, contractAcct)
	}

	if execVM == nil {
		return intrinsic, nil, nil
	}

	// Lazily load and compile persisted contract WASM bytecode after node restarts.
	ctx := context.Background()
	if !execVM.HasModule(contractAcct.CodeHash) {
		if code := st.GetCode(contractAcct.CodeHash); len(code) > 0 {
			if err := execVM.Deploy(ctx, tx.To, code); err != nil {
				return intrinsic, nil, fmt.Errorf("reload contract bytecode: %w", err)
			}
		}
	}

	funcName := "call"
	var params []uint64
	if len(tx.Data) >= 1 {
		nameLen := int(tx.Data[0])
		if nameLen > 0 && len(tx.Data) >= 1+nameLen {
			funcName = string(tx.Data[1 : 1+nameLen])
			rest := tx.Data[1+nameLen:]
			for i := 0; i+8 <= len(rest); i += 8 {
				params = append(params, binary.BigEndian.Uint64(rest[i:]))
			}
		}
	}

	ec := &vm.ExecutionContext{
		State:        st,
		ContractAddr: tx.To,
		CallerAddr:   tx.From,
		Value:        tx.Amount,
		GasLimit:     gasAvail,
	}

	callCtx := context.WithValue(ctx, vm.ExecCtxKey{}, ec)
	result, err := execVM.Call(callCtx, ec, contractAcct.CodeHash, funcName, params...)
	gasUsed := intrinsic + ec.TotalGasUsed()
	if err != nil {
		return gasUsed, nil, fmt.Errorf("call reverted: %w", err)
	}

	var returnData []byte
	b8 := make([]byte, 8)
	for _, r := range result {
		binary.BigEndian.PutUint64(b8, r)
		returnData = append(returnData, b8...)
	}

	return gasUsed, returnData, nil
}

// ErrShieldedPoolDisabled is returned when shielded operations are invoked
// without a registered, audited zero-knowledge proof verifier.
var ErrShieldedPoolDisabled = errors.New("shielded pool disabled: no audited ZK proof verifier registered")

// ─────────────────────────────────────────────────────────────────────────────
// Staking (TxStake / TxUnstake)
// ─────────────────────────────────────────────────────────────────────────────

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

func applyStake(st *DB, tx *core.Transaction) (uint64, error) {
	if tx.Amount == 0 {
		return core.GasStake, errors.New("stake amount must be positive")
	}
	if tx.To == [crypto.AddressSize]byte{} {
		return core.GasStake, errors.New("stake validator target must not be zero")
	}
	sender := st.GetAccount(tx.From)
	if sender.Balance < tx.Amount {
		return core.GasStake, errors.New("insufficient balance for stake")
	}
	bondAddr := BondAccountAddress(tx.From, tx.To)
	bondAcc := st.GetAccount(bondAddr)
	newBondBal, carry := bits.Add64(bondAcc.Balance, tx.Amount, 0)
	if carry != 0 {
		return core.GasStake, errors.New("integer overflow in bonded stake balance")
	}
	sender.Balance -= tx.Amount
	st.SetAccount(tx.From, sender)
	bondAcc.Balance = newBondBal
	st.SetAccount(bondAddr, bondAcc)
	return core.GasStake, nil
}

func applyUnstake(st *DB, tx *core.Transaction) (uint64, error) {
	if tx.Amount == 0 {
		return core.GasUnstake, errors.New("unstake amount must be positive")
	}
	if tx.To == [crypto.AddressSize]byte{} {
		return core.GasUnstake, errors.New("unstake validator target must not be zero")
	}
	bondAddr := BondAccountAddress(tx.From, tx.To)
	bondAcc := st.GetAccount(bondAddr)
	if bondAcc.Balance < tx.Amount {
		return core.GasUnstake, errors.New("insufficient bonded stake to unstake")
	}
	sender := st.GetAccount(tx.From)
	newBal, carry := bits.Add64(sender.Balance, tx.Amount, 0)
	if carry != 0 {
		return core.GasUnstake, errors.New("integer overflow in unstake recipient balance")
	}
	bondAcc.Balance -= tx.Amount
	st.SetAccount(bondAddr, bondAcc)
	sender.Balance = newBal
	st.SetAccount(tx.From, sender)
	return core.GasUnstake, nil
}

// ─────────────────────────────────────────────────────────────────────────────
// Shield (t-addr -> z-addr)
// ─────────────────────────────────────────────────────────────────────────────

func applyShield(st *DB, tx *core.Transaction) (uint64, error) {
	verifier := st.ShieldedVerifier()
	if verifier == nil {
		return core.GasShield, ErrShieldedPoolDisabled
	}
	if err := verifier(st, tx); err != nil {
		return core.GasShield, fmt.Errorf("shield proof verification failed: %w", err)
	}
	if tx.Amount == 0 {
		return core.GasShield, errors.New("shield amount must be positive")
	}
	if len(tx.Data) < 32 {
		return core.GasShield, errors.New("invalid note commitment length")
	}
	sender := st.GetAccount(tx.From)
	if sender.Balance < tx.Amount {
		return core.GasShield, errors.New("insufficient balance for shield")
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
		return core.GasShield, err
	}
	return core.GasShield, nil
}

// ─────────────────────────────────────────────────────────────────────────────
// Unshield (z-addr -> t-addr)
// ─────────────────────────────────────────────────────────────────────────────

func applyUnshield(st *DB, tx *core.Transaction) (uint64, error) {
	verifier := st.ShieldedVerifier()
	if verifier == nil {
		return core.GasUnshield, ErrShieldedPoolDisabled
	}
	if tx.Amount == 0 {
		return core.GasUnshield, errors.New("unshield amount must be positive")
	}
	if len(tx.Data) < 32 {
		return core.GasUnshield, errors.New("invalid nullifier length")
	}
	if err := verifier(st, tx); err != nil {
		return core.GasUnshield, fmt.Errorf("unshield proof verification failed: %w", err)
	}
	recipient := st.GetAccount(tx.To)
	newBal, carry := bits.Add64(recipient.Balance, tx.Amount, 0)
	if carry != 0 {
		return core.GasUnshield, errors.New("integer overflow in unshield recipient balance")
	}

	var nf [32]byte
	copy(nf[:], tx.Data[:32])
	if err := st.DebitShieldedPool(tx.Amount); err != nil {
		return core.GasUnshield, fmt.Errorf("insufficient shielded pool balance: %w", err)
	}
	if err := st.AddNullifier(nf); err != nil {
		st.CreditShieldedPool(tx.Amount)
		return core.GasUnshield, err
	}

	recipient.Balance = newBal
	st.SetAccount(tx.To, recipient)

	return core.GasUnshield, nil
}

// ─────────────────────────────────────────────────────────────────────────────
// Shielded Transfer (z-addr -> z-addr)
// ─────────────────────────────────────────────────────────────────────────────

func applyShieldedTransfer(st *DB, tx *core.Transaction) (uint64, error) {
	verifier := st.ShieldedVerifier()
	if verifier == nil {
		return core.GasShieldedTransfer, ErrShieldedPoolDisabled
	}
	if len(tx.Data) < 64 {
		return core.GasShieldedTransfer, errors.New("invalid shielded transfer payload")
	}
	if err := verifier(st, tx); err != nil {
		return core.GasShieldedTransfer, fmt.Errorf("shielded transfer proof verification failed: %w", err)
	}
	var nf, cm [32]byte
	copy(nf[:], tx.Data[:32])
	copy(cm[:], tx.Data[32:64])

	if err := st.AddNullifier(nf); err != nil {
		return core.GasShieldedTransfer, err
	}
	if _, err := st.AppendNoteCommitment(cm); err != nil {
		st.RemoveNullifier(nf)
		return core.GasShieldedTransfer, err
	}
	return core.GasShieldedTransfer, nil
}

// ─────────────────────────────────────────────────────────────────────────────
// IntrinsicGas
// ─────────────────────────────────────────────────────────────────────────────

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
