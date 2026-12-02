package vm

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/crypto"
)

func TestUseGas_OverflowSafe(t *testing.T) {
	ec := &ExecutionContext{
		GasLimit: math.MaxUint64,
		GasUsed:  math.MaxUint64 - 5,
	}
	if err := ec.UseGas(10); !errors.Is(err, ErrOutOfGas) {
		t.Fatalf("expected ErrOutOfGas on uint64 wraparound, got %v (GasUsed=%d)", err, ec.GasUsed)
	}
}

func TestVMSandbox_DeterministicInfiniteLoopGas(t *testing.T) {
	ctx := context.Background()
	execVM, err := NewVM(ctx)
	if err != nil {
		t.Fatalf("NewVM: %v", err)
	}
	defer execVM.Close(ctx)

	infiniteLoopWASM := []byte{
		0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
		0x01, 0x04, 0x01, 0x60, 0x00, 0x00,
		0x03, 0x02, 0x01, 0x00,
		0x07, 0x11, 0x01, 0x0d, 0x69, 0x6e, 0x66, 0x69, 0x6e, 0x69, 0x74, 0x65, 0x5f, 0x6c, 0x6f, 0x6f, 0x70, 0x00, 0x00,
		0x0a, 0x09, 0x01, 0x07, 0x00, 0x03, 0x40, 0x0c, 0x00, 0x0b, 0x0b,
	}
	contractAddr := crypto.Hash256([]byte("loop_contract"))
	if err := execVM.Deploy(ctx, contractAddr, infiniteLoopWASM); err != nil {
		t.Fatalf("Deploy: %v", err)
	}
	codeHash := crypto.Hash256(infiniteLoopWASM)

	ec := &ExecutionContext{
		ContractAddr: contractAddr,
		GasLimit:     1_000,
	}
	// Very long context timeout so we specifically verify deterministic instruction/loop gas stops it fast.
	longCtx, cancel := context.WithTimeout(WithExecCtx(ctx, ec), 10*time.Second)
	defer cancel()

	start := time.Now()
	_, err = execVM.Call(longCtx, ec, codeHash, "infinite_loop")
	elapsed := time.Since(start)

	if !errors.Is(err, ErrOutOfGas) {
		t.Fatalf("expected deterministic ErrOutOfGas, got %v (elapsed=%v)", err, elapsed)
	}
	if elapsed > time.Second {
		t.Fatalf("loop took too long (%v); metering appears wall-clock bound instead of deterministic gas", elapsed)
	}
}

func TestHost_Full32ByteCallerABI(t *testing.T) {
	ctx := context.Background()
	v, err := NewVM(ctx)
	if err != nil {
		t.Fatalf("NewVM: %v", err)
	}
	defer v.Close(ctx)

	// Build a minimal WASM binary calling env.onxc_caller_bytes(i32(0)) and env.onxc_balance(i32(0)).
	typeContent := []byte{
		0x03,
		0x60, 0x01, 0x7f, 0x00, // type 0: (i32) -> ()
		0x60, 0x01, 0x7f, 0x01, 0x7e, // type 1: (i32) -> (i64)
		0x60, 0x00, 0x01, 0x7e, // type 2: () -> (i64)
	}
	addImp := func(buf []byte, name string, typeIdx byte) []byte {
		buf = append(buf, 0x03, 'e', 'n', 'v', byte(len(name)))
		buf = append(buf, []byte(name)...)
		buf = append(buf, 0x00, typeIdx)
		return buf
	}
	impContent := []byte{0x02}
	impContent = addImp(impContent, "onxc_caller_bytes", 0) // func 0
	impContent = addImp(impContent, "onxc_balance", 1)      // func 1

	funcContent := []byte{0x01, 0x02}
	memContent := []byte{0x01, 0x00, 0x01}
	expContent := []byte{
		0x01,
		0x0e, 'c', 'a', 'l', 'l', 'e', 'r', '_', 'b', 'a', 'l', 'a', 'n', 'c', 'e', 0x00, 0x02,
	}
	body := []byte{
		0x00,
		0x41, 0x00, // ptr=0
		0x10, 0x00, // onxc_caller_bytes(0)
		0x41, 0x00, // ptr=0
		0x10, 0x01, // onxc_balance(0) -> i64
		0x0b,
	}
	codeContent := append([]byte{0x01, byte(len(body))}, body...)

	mod := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}
	mod = appendSection(mod, 0x01, typeContent)
	mod = appendSection(mod, 0x02, impContent)
	mod = appendSection(mod, 0x03, funcContent)
	mod = appendSection(mod, 0x05, memContent)
	mod = appendSection(mod, 0x07, expContent)
	mod = appendSection(mod, 0x0a, codeContent)

	contractAddr := [32]byte{0x99}
	callerA := [32]byte{1, 2, 3, 4, 5, 6, 7, 8, 0x01}
	callerB := [32]byte{1, 2, 3, 4, 5, 6, 7, 8, 0x02} // identical first 8 bytes, differs at byte 8!

	st := newMemStateAccessor()
	st.balances[callerA] = 111
	st.balances[callerB] = 222

	if err := v.Deploy(ctx, contractAddr, mod); err != nil {
		t.Fatalf("Deploy full caller WASM: %v", err)
	}
	codeHash := crypto.Hash256(mod)

	for _, tc := range []struct {
		caller [32]byte
		want   uint64
	}{
		{callerA, 111},
		{callerB, 222},
	} {
		ec := &ExecutionContext{
			State:        st,
			ContractAddr: contractAddr,
			CallerAddr:   tc.caller,
			GasLimit:     100_000,
		}
		res, err := v.Call(WithExecCtx(ctx, ec), ec, codeHash, "caller_balance")
		if err != nil || len(res) != 1 || res[0] != tc.want {
			t.Fatalf("caller %x expected balance %d, got res=%v err=%v", tc.caller[:9], tc.want, res, err)
		}
	}
	_ = binary.BigEndian
}
