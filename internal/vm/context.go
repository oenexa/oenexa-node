package vm

import (
	"context"
	"errors"
	"math/bits"

	"github.com/oenexa/oenexa/internal/crypto"
)

// ErrOutOfGas is returned when a contract exceeds its gas allowance.
var ErrOutOfGas = errors.New("out of gas")

// ErrFunctionNotFound indicates an optional entrypoint (such as _init) is not exported.
var ErrFunctionNotFound = errors.New("exported function not found")

// ErrStorageQuotaExceeded is returned when a contract call exceeds MaxStorageWritesPerCall distinct slots.
var ErrStorageQuotaExceeded = errors.New("contract storage write quota exceeded")

// MaxStorageWritesPerCall bounds distinct contract storage slots written in a single call.
const (
	MaxStorageWritesPerCall = 1024
	MaxLogsPerCall          = 64
)

// ExecCtxKey is the context key for ExecutionContext.
type ExecCtxKey struct{}

// StateAccessor allows the VM to securely read and write the blockchain state.
type StateAccessor interface {
	GetStorage(addr [crypto.AddressSize]byte, slot uint32) uint64
	SetStorage(addr [crypto.AddressSize]byte, slot uint32, value uint64)
	GetBalance(addr [crypto.AddressSize]byte) uint64
	Transfer(from, to [crypto.AddressSize]byte, amount uint64) error
}

// ExecutionContext holds the runtime environment for a single contract call.
type ExecutionContext struct {
	State         StateAccessor
	ContractAddr  [crypto.AddressSize]byte
	CallerAddr    [crypto.AddressSize]byte
	Value         uint64 // ONXC (in nano-ONXC) sent with the call
	BlockHeight   uint64
	BlockTime     int64
	GasLimit      uint64
	GasUsed       uint64 // Host operation gas
	StepsUsed     uint64 // Deterministic WASM instruction / branch gas
	ReadOnly      bool
	Logs          [][]byte
	storageWrites map[uint32]struct{}

	lastErr error
}

// AddLog records a contract event log entry in memory up to MaxLogsPerCall.
func (ec *ExecutionContext) AddLog(entry []byte) {
	if ec == nil || len(ec.Logs) >= MaxLogsPerCall {
		return
	}
	cp := make([]byte, len(entry))
	copy(cp, entry)
	ec.Logs = append(ec.Logs, cp)
}

// RecordStorageWrite tracks distinct storage slots modified in this call and rejects
// calls that exceed MaxStorageWritesPerCall.
func (ec *ExecutionContext) RecordStorageWrite(slot uint32) error {
	if ec == nil {
		return ErrOutOfGas
	}
	if ec.storageWrites == nil {
		ec.storageWrites = make(map[uint32]struct{})
	}
	if _, exists := ec.storageWrites[slot]; exists {
		return nil
	}
	if len(ec.storageWrites) >= MaxStorageWritesPerCall {
		ec.lastErr = ErrStorageQuotaExceeded
		return ErrStorageQuotaExceeded
	}
	ec.storageWrites[slot] = struct{}{}
	return nil
}

// UseGas charges host-call gas safely without uint64 overflow, bounded by GasLimit.
func (ec *ExecutionContext) UseGas(amount uint64) error {
	if ec == nil {
		return ErrOutOfGas
	}
	used, carry := bits.Add64(ec.GasUsed, ec.StepsUsed, 0)
	if carry != 0 || used > ec.GasLimit || amount > ec.GasLimit-used {
		ec.lastErr = ErrOutOfGas
		return ErrOutOfGas
	}
	ec.GasUsed += amount
	return nil
}

// UseStepGas charges deterministic WASM execution step gas without uint64 overflow.
func (ec *ExecutionContext) UseStepGas(amount uint64) error {
	if ec == nil {
		return ErrOutOfGas
	}
	used, carry := bits.Add64(ec.GasUsed, ec.StepsUsed, 0)
	if carry != 0 || used > ec.GasLimit || amount > ec.GasLimit-used {
		ec.lastErr = ErrOutOfGas
		return ErrOutOfGas
	}
	ec.StepsUsed += amount
	return nil
}

// TotalGasUsed returns the sum of host-call gas and deterministic WASM execution gas.
func (ec *ExecutionContext) TotalGasUsed() uint64 {
	total, carry := bits.Add64(ec.GasUsed, ec.StepsUsed, 0)
	if carry != 0 {
		return ^uint64(0)
	}
	return total
}

// WithExecCtx returns a new context carrying the given ExecutionContext.
func WithExecCtx(ctx context.Context, ec *ExecutionContext) context.Context {
	return context.WithValue(ctx, ExecCtxKey{}, ec)
}

// GetExecCtx retrieves the ExecutionContext from a context or nil.
func GetExecCtx(ctx context.Context) *ExecutionContext {
	ec, _ := ctx.Value(ExecCtxKey{}).(*ExecutionContext)
	return ec
}
