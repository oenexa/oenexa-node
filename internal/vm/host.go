package vm

import (
	"context"
	"math"

	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/tetratelabs/wazero/api"
)

const maxLogBytes uint32 = 4096

func asUint32(v uint64) uint32 {
	if v > math.MaxUint32 {
		panic("invalid i32 host argument")
	}
	return uint32(v)
}

// Gas costs for host functions.
const (
	gasCostGet         uint64 = 200
	gasCostSet         uint64 = 500
	gasCostLog         uint64 = 100
	gasCostCaller      uint64 = 50
	gasCostBlockHeight uint64 = 10
	gasCostValue       uint64 = 10
	gasCostTransfer    uint64 = 1000
	gasCostBalance     uint64 = 100
)

// hostGas implements env.__onxc_gas(amount i64) -> () for deterministic WASM step metering.
func hostGas() api.GoModuleFunc {
	return func(ctx context.Context, _ api.Module, stack []uint64) {
		ec := GetExecCtx(ctx)
		if ec == nil {
			return
		}
		if err := ec.UseStepGas(stack[0]); err != nil {
			panic(ErrOutOfGas)
		}
	}
}

// hostGet implements env.onxc_get(slot i32) -> i64
func hostGet() api.GoModuleFunc {
	return func(ctx context.Context, mod api.Module, stack []uint64) {
		ec := GetExecCtx(ctx)
		if ec == nil || ec.State == nil {
			stack[0] = 0
			return
		}
		if err := ec.UseGas(gasCostGet); err != nil {
			panic(ErrOutOfGas)
		}
		slot := asUint32(stack[0])
		stack[0] = ec.State.GetStorage(ec.ContractAddr, slot)
	}
}

// hostSet implements env.onxc_set(slot i32, value i64)
func hostSet() api.GoModuleFunc {
	return func(ctx context.Context, mod api.Module, stack []uint64) {
		ec := GetExecCtx(ctx)
		if ec == nil || ec.State == nil {
			return
		}
		if ec.ReadOnly {
			panic("write to storage in a read-only context")
		}
		if err := ec.UseGas(gasCostSet); err != nil {
			panic(ErrOutOfGas)
		}
		slot := asUint32(stack[0])
		if err := ec.RecordStorageWrite(slot); err != nil {
			panic(err)
		}
		value := stack[1]
		ec.State.SetStorage(ec.ContractAddr, slot, value)
	}
}

// hostTransfer implements env.onxc_transfer(to_ptr i32, amount i64)
func hostTransfer() api.GoModuleFunc {
	return func(ctx context.Context, mod api.Module, stack []uint64) {
		ec := GetExecCtx(ctx)
		if ec == nil || ec.State == nil {
			stack[0] = 0
			return
		}
		if ec.ReadOnly {
			panic("transfer in a read-only context")
		}
		if err := ec.UseGas(gasCostTransfer); err != nil {
			panic(ErrOutOfGas)
		}

		mem := mod.Memory()
		if mem == nil {
			panic("no memory")
		}

		toPtr := asUint32(stack[0])
		amount := stack[1]

		b, ok := mem.Read(toPtr, crypto.AddressSize)
		if !ok || len(b) != crypto.AddressSize {
			panic("invalid address pointer")
		}

		var toAddr [crypto.AddressSize]byte
		copy(toAddr[:], b)

		if err := ec.State.Transfer(ec.ContractAddr, toAddr, amount); err != nil {
			stack[0] = 0 // fail
		} else {
			stack[0] = 1 // success
		}
	}
}

// hostBalance implements env.onxc_balance(addr_ptr i32) -> i64
func hostBalance() api.GoModuleFunc {
	return func(ctx context.Context, mod api.Module, stack []uint64) {
		ec := GetExecCtx(ctx)
		if ec == nil || ec.State == nil {
			stack[0] = 0
			return
		}
		if err := ec.UseGas(gasCostBalance); err != nil {
			panic(ErrOutOfGas)
		}

		mem := mod.Memory()
		if mem == nil {
			panic("no memory")
		}

		addrPtr := asUint32(stack[0])
		b, ok := mem.Read(addrPtr, crypto.AddressSize)
		if !ok || len(b) != crypto.AddressSize {
			panic("invalid address pointer")
		}

		var addr [crypto.AddressSize]byte
		copy(addr[:], b)

		stack[0] = ec.State.GetBalance(addr)
	}
}

// hostLog implements env.onxc_log(ptr i32, len i32), capturing bounded logs into ExecutionContext.
func hostLog() api.GoModuleFunc {
	return func(ctx context.Context, mod api.Module, stack []uint64) {
		ptr, length := asUint32(stack[0]), asUint32(stack[1])
		if length > maxLogBytes {
			length = maxLogBytes
		}
		ec := GetExecCtx(ctx)
		if ec != nil {
			if err := ec.UseGas(gasCostLog + uint64(length)); err != nil {
				panic(ErrOutOfGas)
			}
		}
		mem := mod.Memory()
		if mem == nil {
			return
		}
		b, ok := mem.Read(ptr, length)
		if !ok {
			return
		}
		if ec != nil {
			ec.AddLog(b)
		}
	}
}

// hostCaller implements legacy env.onxc_caller() -> i64 (first 8 bytes of CallerAddr).
// New contracts must use env.onxc_caller_bytes(ptr i32) for the full 32-byte address.
func hostCaller() api.GoModuleFunc {
	return func(ctx context.Context, mod api.Module, stack []uint64) {
		ec := GetExecCtx(ctx)
		if ec == nil {
			stack[0] = 0
			return
		}
		if err := ec.UseGas(gasCostCaller); err != nil {
			panic(ErrOutOfGas)
		}
		var v uint64
		for i := 0; i < 8; i++ {
			v = (v << 8) | uint64(ec.CallerAddr[i])
		}
		stack[0] = v
	}
}

// hostCallerBytes implements env.onxc_caller_bytes(out_ptr i32) writing all 32 caller address bytes.
func hostCallerBytes() api.GoModuleFunc {
	return func(ctx context.Context, mod api.Module, stack []uint64) {
		ec := GetExecCtx(ctx)
		if ec == nil {
			return
		}
		if err := ec.UseGas(gasCostCaller); err != nil {
			panic(ErrOutOfGas)
		}
		mem := mod.Memory()
		if mem == nil {
			panic("no memory")
		}
		outPtr := asUint32(stack[0])
		if !mem.Write(outPtr, ec.CallerAddr[:]) {
			panic("invalid caller output pointer")
		}
	}
}

// hostSelfBytes implements env.onxc_self_bytes(out_ptr i32) writing all 32 contract address bytes.
func hostSelfBytes() api.GoModuleFunc {
	return func(ctx context.Context, mod api.Module, stack []uint64) {
		ec := GetExecCtx(ctx)
		if ec == nil {
			return
		}
		if err := ec.UseGas(gasCostCaller); err != nil {
			panic(ErrOutOfGas)
		}
		mem := mod.Memory()
		if mem == nil {
			panic("no memory")
		}
		outPtr := asUint32(stack[0])
		if !mem.Write(outPtr, ec.ContractAddr[:]) {
			panic("invalid self output pointer")
		}
	}
}

// hostBlockHeight implements env.onxc_block_height() -> i64
func hostBlockHeight() api.GoModuleFunc {
	return func(ctx context.Context, mod api.Module, stack []uint64) {
		ec := GetExecCtx(ctx)
		if ec == nil {
			stack[0] = 0
			return
		}
		if err := ec.UseGas(gasCostBlockHeight); err != nil {
			panic(ErrOutOfGas)
		}
		stack[0] = ec.BlockHeight
	}
}

// hostBlockTimestamp implements env.onxc_block_timestamp() -> i64
func hostBlockTimestamp() api.GoModuleFunc {
	return func(ctx context.Context, mod api.Module, stack []uint64) {
		ec := GetExecCtx(ctx)
		if ec == nil {
			stack[0] = 0
			return
		}
		if err := ec.UseGas(gasCostBlockHeight); err != nil {
			panic(ErrOutOfGas)
		}
		stack[0] = uint64(ec.BlockTime) // #nosec G115 -- two's-complement WASM i64 representation
	}
}

// hostValue implements env.onxc_value() -> i64
func hostValue() api.GoModuleFunc {
	return func(ctx context.Context, mod api.Module, stack []uint64) {
		ec := GetExecCtx(ctx)
		if ec == nil {
			stack[0] = 0
			return
		}
		if err := ec.UseGas(gasCostValue); err != nil {
			panic(ErrOutOfGas)
		}
		stack[0] = ec.Value
	}
}
