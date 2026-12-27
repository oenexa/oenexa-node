package state

import (
	"errors"
	"fmt"
	"math/bits"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/vm"
)

// BlockResult summarises the outcome of applying a full block to state.
type BlockResult struct {
	GasUsed         uint64
	FeeCollected    uint64 // total fees paid by all senders
	BurnedFees      uint64 // base-fee portion burned (removed from supply)
	ValidatorTip    uint64 // priority-tip portion credited to validator
	BlockReward     uint64 // coinbase subsidy
	ShieldedBalance uint64 // total nano-ONXC in shielded pool
	TxResults       []*TxResult
}

// TotalValidatorIncome returns the sum credited to the validator for this block.
// = ValidatorTip + BlockReward (BurnedFees are NOT included — they are destroyed)
func (r *BlockResult) TotalValidatorIncome() uint64 {
	return r.ValidatorTip + r.BlockReward
}

// ApplyBlock applies every transaction in blk to st, splits each fee into
// burned (base-fee) and validator tip, then credits tip + block subsidy
// to validatorAddr.
//
// BurnedFees are implicitly removed from supply: they are deducted from
// senders but never credited to anyone — effective deflation.
func ApplyBlock(
	st *DB,
	blk *core.Block,
	validatorAddr [crypto.AddressSize]byte,
	execVM *vm.VM,
) (*BlockResult, error) {
	if st == nil || blk == nil {
		return nil, errors.New("state DB and block must not be nil")
	}

	// Execute on a disposable snapshot so failed blocks leave caller state untouched.
	snap := st.Snapshot()
	baseFee := blk.Header.BaseFee
	remainingGas := core.BlockGasLimit
	result := &BlockResult{}

	for _, tx := range blk.Txs {
		txRes, err := ApplyTransactionWithBlockContext(snap, tx, remainingGas, execVM, baseFee, blk.Header.Height, blk.Header.Timestamp, false)
		if err != nil {
			return nil, fmt.Errorf("tx %s failed: %w", crypto.ToHex(tx.Hash), err)
		}
		remainingGas -= txRes.GasUsed
		var c1, c2, c3, c4 uint64
		result.GasUsed, c1 = bits.Add64(result.GasUsed, txRes.GasUsed, 0)
		result.FeeCollected, c2 = bits.Add64(result.FeeCollected, txRes.FeeCollected, 0)
		result.BurnedFees, c3 = bits.Add64(result.BurnedFees, txRes.BurnedFee, 0)
		result.ValidatorTip, c4 = bits.Add64(result.ValidatorTip, txRes.ValidatorTip, 0)
		if c1 != 0 || c2 != 0 || c3 != 0 || c4 != 0 {
			return nil, errors.New("block fee accumulator overflow")
		}
		result.TxResults = append(result.TxResults, txRes)
	}

	// ── Credit validator: tip + block subsidy ────────────────────────────────
	// BurnedFees are NOT credited — they simply vanish, reducing supply.
	reward := core.BlockReward(blk.Header.Height)
	result.BlockReward = reward

	income, carry := bits.Add64(result.ValidatorTip, reward, 0)
	if carry != 0 {
		return nil, errors.New("validator income overflow")
	}
	if income > 0 {
		validator := snap.GetAccount(validatorAddr)
		newBal, balCarry := bits.Add64(validator.Balance, income, 0)
		if balCarry != 0 {
			return nil, errors.New("validator balance overflow")
		}
		validator.Balance = newBal
		snap.SetAccount(validatorAddr, validator)
	}

	if err := core.CheckSupplyCap(core.CirculatingSupply(blk.Header.Height)); err != nil {
		return nil, fmt.Errorf("supply cap violation: %w", err)
	}

	result.ShieldedBalance = snap.GetShieldedBalance()
	st.Apply(snap)
	return result, nil
}
