package rollup

import (
	"errors"
	"fmt"
	"math/bits"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/state"
)

// executeL2Transfer validates and atomically applies one L2 transfer transaction against
// caller-provided state accessors so Sequencer and L1Bridge fraud verification share one transition function.
func executeL2Transfer(
	getAcct func([crypto.AddressSize]byte) *state.Account,
	setAcct func([crypto.AddressSize]byte, *state.Account),
	tx *core.Transaction,
	feeCollector [crypto.AddressSize]byte,
) error {
	if tx == nil {
		return errors.New("rollup tx is nil")
	}
	if tx.Version != core.ProtocolVersion {
		return fmt.Errorf("unsupported tx version %d", tx.Version)
	}
	if tx.Type != core.TxTransfer {
		return fmt.Errorf("unsupported L2 tx type 0x%02x", tx.Type)
	}
	if tx.ChainID != 0 && tx.ChainID != core.ChainID {
		return fmt.Errorf("invalid chain ID %d (expected %d)", tx.ChainID, core.ChainID)
	}
	if err := tx.Verify(); err != nil {
		return fmt.Errorf("invalid tx signature: %w", err)
	}

	sender := getAcct(tx.From)
	if tx.Nonce != sender.Nonce {
		return fmt.Errorf("invalid nonce: got %d, want %d", tx.Nonce, sender.Nonce)
	}

	hi, gasFee := bits.Mul64(tx.GasLimit, tx.GasPrice)
	if hi != 0 {
		return errors.New("gas fee multiplication overflow")
	}
	required, carry := bits.Add64(tx.Amount, gasFee, 0)
	if carry != 0 || sender.Balance < required {
		return errors.New("insufficient L2 sender balance")
	}

	var updatedRecv *state.Account
	if tx.From != tx.To {
		receiver := getAcct(tx.To)
		newRecvBal, c2 := bits.Add64(receiver.Balance, tx.Amount, 0)
		if c2 != 0 {
			return errors.New("recipient balance overflow")
		}
		receiver.Balance = newRecvBal
		updatedRecv = receiver
		sender.Balance -= required
	} else {
		sender.Balance -= gasFee
	}
	sender.Nonce = tx.Nonce + 1

	var updatedCollector *state.Account
	zeroAddr := [crypto.AddressSize]byte{}
	if gasFee > 0 && feeCollector != zeroAddr {
		switch {
		case feeCollector == tx.From:
			nb, c3 := bits.Add64(sender.Balance, gasFee, 0)
			if c3 != 0 {
				return errors.New("fee collector balance overflow")
			}
			sender.Balance = nb
		case updatedRecv != nil && feeCollector == tx.To:
			nb, c3 := bits.Add64(updatedRecv.Balance, gasFee, 0)
			if c3 != 0 {
				return errors.New("fee collector balance overflow")
			}
			updatedRecv.Balance = nb
		default:
			coll := getAcct(feeCollector)
			nb, c3 := bits.Add64(coll.Balance, gasFee, 0)
			if c3 != 0 {
				return errors.New("fee collector balance overflow")
			}
			coll.Balance = nb
			updatedCollector = coll
		}
	}

	setAcct(tx.From, sender)
	if updatedRecv != nil {
		setAcct(tx.To, updatedRecv)
	}
	if updatedCollector != nil {
		setAcct(feeCollector, updatedCollector)
	}
	return nil
}
