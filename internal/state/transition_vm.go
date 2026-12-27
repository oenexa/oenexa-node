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

func applyDeployWithContext(
	st *DB,
	tx *core.Transaction,
	execVM *vm.VM,
	intrinsic uint64,
	blockHeight uint64,
	blockTime int64,
) (uint64, []byte, [][]byte, error) {

	if len(tx.Data) == 0 {
		return intrinsic, nil, nil, errors.New("deploy tx has no bytecode")
	}

	// Contract address = SHA-3-256(deployer ‖ nonce).
	var nonceBytes [8]byte
	binary.BigEndian.PutUint64(nonceBytes[:], tx.Nonce)
	contractAddr := crypto.HashMany(tx.From[:], nonceBytes[:])

	codeHash := crypto.Hash256(tx.Data)

	contract := st.GetAccount(contractAddr)
	if contract.CodeHash != crypto.ZeroHash {
		return intrinsic, nil, nil, errors.New("contract address already deployed")
	}
	contract.CodeHash = codeHash

	if tx.Amount > 0 {
		sender := st.GetAccount(tx.From)
		if sender.Balance < tx.Amount {
			return intrinsic, nil, nil, errors.New("insufficient balance for deploy endowment")
		}
		sender.Balance -= tx.Amount
		st.SetAccount(tx.From, sender)

		contract = st.GetAccount(contractAddr)
		contract.CodeHash = codeHash
		newBal, carry := bits.Add64(contract.Balance, tx.Amount, 0)
		if carry != 0 {
			return intrinsic, nil, nil, errors.New("integer overflow in contract endowment")
		}
		contract.Balance = newBal
	}
	st.SetAccount(contractAddr, contract)
	st.SetCode(codeHash, tx.Data)

	gasUsed := intrinsic
	var logs [][]byte
	if execVM != nil {
		ctx := context.Background()
		if err := execVM.Deploy(ctx, contractAddr, tx.Data); err != nil {
			return intrinsic, nil, nil, fmt.Errorf("deploy failed: %w", err)
		}
		ec := &vm.ExecutionContext{
			State:        st,
			ContractAddr: contractAddr,
			CallerAddr:   tx.From,
			Value:        tx.Amount,
			BlockHeight:  blockHeight,
			BlockTime:    blockTime,
			GasLimit:     tx.GasLimit - intrinsic,
		}
		_, initErr := execVM.Call(context.WithValue(ctx, vm.ExecCtxKey{}, ec),
			ec, codeHash, "_init")
		gasUsed += ec.TotalGasUsed()
		logs = ec.Logs
		if initErr != nil && !errors.Is(initErr, vm.ErrFunctionNotFound) {
			return gasUsed, nil, nil, fmt.Errorf("deploy _init reverted: %w", initErr)
		}
	}

	return gasUsed, contractAddr[:], logs, nil
}

func applyCall(
	st *DB,
	tx *core.Transaction,
	execVM *vm.VM,
	gasAvail uint64,
	intrinsic uint64,
) (uint64, []byte, error) {
	g, ret, _, err := applyCallWithContext(st, tx, execVM, gasAvail, intrinsic, 0, 0, false)
	return g, ret, err
}

func applyCallWithContext(
	st *DB,
	tx *core.Transaction,
	execVM *vm.VM,
	gasAvail uint64,
	intrinsic uint64,
	blockHeight uint64,
	blockTime int64,
	readOnly bool,
) (uint64, []byte, [][]byte, error) {

	contractAcct := st.GetAccount(tx.To)
	if contractAcct.CodeHash == crypto.ZeroHash {
		return intrinsic, nil, nil, errors.New("call target is not a contract")
	}

	if tx.Amount > 0 {
		sender := st.GetAccount(tx.From)
		if sender.Balance < tx.Amount {
			return intrinsic, nil, nil, errors.New("insufficient balance for call value")
		}
		sender.Balance -= tx.Amount
		st.SetAccount(tx.From, sender)

		contractAcct = st.GetAccount(tx.To)
		newBal, carry := bits.Add64(contractAcct.Balance, tx.Amount, 0)
		if carry != 0 {
			return intrinsic, nil, nil, errors.New("integer overflow in contract balance")
		}
		contractAcct.Balance = newBal
		st.SetAccount(tx.To, contractAcct)
	}

	if execVM == nil {
		return intrinsic, nil, nil, nil
	}

	// Lazily load and compile persisted contract WASM bytecode after node restarts.
	ctx := context.Background()
	if !execVM.HasModule(contractAcct.CodeHash) {
		if code := st.GetCode(contractAcct.CodeHash); len(code) > 0 {
			if err := execVM.Deploy(ctx, tx.To, code); err != nil {
				return intrinsic, nil, nil, fmt.Errorf("reload contract bytecode: %w", err)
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
		BlockHeight:  blockHeight,
		BlockTime:    blockTime,
		GasLimit:     gasAvail,
		ReadOnly:     readOnly,
	}

	callCtx := context.WithValue(ctx, vm.ExecCtxKey{}, ec)
	result, err := execVM.Call(callCtx, ec, contractAcct.CodeHash, funcName, params...)
	gasUsed := intrinsic + ec.TotalGasUsed()
	if err != nil {
		return gasUsed, nil, nil, fmt.Errorf("call reverted: %w", err)
	}

	var returnData []byte
	b8 := make([]byte, 8)
	for _, r := range result {
		binary.BigEndian.PutUint64(b8, r)
		returnData = append(returnData, b8...)
	}

	return gasUsed, returnData, ec.Logs, nil
}
