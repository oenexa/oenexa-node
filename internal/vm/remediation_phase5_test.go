package vm

import (
	"context"
	"encoding/binary"
	"errors"
	"strings"
	"testing"

	"github.com/oenexa/oenexa/internal/crypto"
)

func buildSimpleWASM(typeSec, funcSec, globalSec, codeBody []byte) []byte {
	var out []byte
	out = append(out, 0x00, 'a', 's', 'm', 0x01, 0x00, 0x00, 0x00)
	addSec := func(id byte, payload []byte) {
		if len(payload) == 0 {
			return
		}
		out = append(out, id)
		out = appendULEB128(out, uint32(len(payload)))
		out = append(out, payload...)
	}
	addSec(1, typeSec)
	addSec(3, funcSec)
	addSec(6, globalSec)
	addSec(10, codeBody)
	return out
}

func TestPhase5_WASMRejectsFloatsAndSIMD(t *testing.T) {
	// 1. Module containing f32.const (0x43) inside body must be rejected.
	f32Body := []byte{
		0x01,             // 1 code body
		0x08,             // body size
		0x00,             // 0 locals
		0x43, 0, 0, 0, 0, // f32.const 0.0
		0x1a, // drop
		0x0b, // end
	}
	modF32 := buildSimpleWASM([]byte{0x01, 0x60, 0x00, 0x00}, []byte{0x01, 0x00}, nil, f32Body)
	if _, err := InstrumentGas(modF32); err == nil || !errors.Is(err, errNonDeterministicWASM) {
		t.Fatalf("expected non-deterministic WASM error for f32.const, got %v", err)
	}

	// 2. Module declaring an f64 signature param in Type section (even with empty code) must fail.
	modF64Sig := buildSimpleWASM([]byte{0x01, 0x60, 0x01, 0x7c, 0x00}, []byte{0x01, 0x00}, nil, nil)
	if _, err := InstrumentGas(modF64Sig); err == nil || !errors.Is(err, errNonDeterministicWASM) {
		t.Fatalf("expected non-deterministic WASM error for f64 param type, got %v", err)
	}

	// 3. Module with v128 local (0x7b) must be rejected.
	v128Body := []byte{
		0x01,
		0x04,
		0x01, 0x01, 0x7b, // 1 local of v128
		0x0b,
	}
	modV128 := buildSimpleWASM([]byte{0x01, 0x60, 0x00, 0x00}, []byte{0x01, 0x00}, nil, v128Body)
	if _, err := InstrumentGas(modV128); err == nil || !errors.Is(err, errNonDeterministicWASM) {
		t.Fatalf("expected non-deterministic WASM error for v128 local, got %v", err)
	}

	// 4. Module with f32 global (0x7d) must fail in global section even via VM.Deploy.
	modF32Global := buildSimpleWASM([]byte{0x01, 0x60, 0x00, 0x00}, []byte{0x01, 0x00}, []byte{0x01, 0x7d, 0x00, 0x43, 0, 0, 0, 0, 0x0b}, nil)
	vmInst, err := NewVM(context.Background())
	if err != nil {
		t.Fatalf("NewVM: %v", err)
	}
	defer vmInst.Close(context.Background())
	if err := vmInst.Deploy(context.Background(), [crypto.AddressSize]byte{1}, modF32Global); err == nil {
		t.Fatal("expected VM.Deploy to reject module with f32 global")
	}

	// 5. Valid integer-only module deploys cleanly and passes InstrumentGas.
	i64Body := []byte{0x01, 0x05, 0x00, 0x42, 0x2a, 0x1a, 0x0b}
	modValid := buildSimpleWASM([]byte{0x01, 0x60, 0x00, 0x00}, []byte{0x01, 0x00}, nil, i64Body)
	if err := vmInst.Deploy(context.Background(), [crypto.AddressSize]byte{2}, modValid); err != nil {
		t.Fatalf("expected valid i64 contract to deploy, got %v", err)
	}
}

func TestPhase5_StorageWriteQuotaExceeded(t *testing.T) {
	memState := newMemStateAccessor()
	ec := &ExecutionContext{
		State:        memState,
		ContractAddr: [crypto.AddressSize]byte{9},
		GasLimit:     1_000_000_000,
	}

	// Rewriting the same slot multiple times counts as 1 distinct slot.
	for i := 0; i < 10; i++ {
		if err := ec.RecordStorageWrite(42); err != nil {
			t.Fatalf("rewrite same slot should succeed, got %v", err)
		}
	}

	// Filling distinct slots up to MaxStorageWritesPerCall must succeed, then overflow fails.
	for s := uint32(1000); len(ec.storageWrites) < MaxStorageWritesPerCall; s++ {
		if err := ec.RecordStorageWrite(s); err != nil {
			t.Fatalf("slot write within quota failed at count=%d: %v", len(ec.storageWrites), err)
		}
	}

	// Invoking hostSet on one more distinct slot must panic with ErrStorageQuotaExceeded.
	var panicked interface{}
	func() {
		defer func() { panicked = recover() }()
		ctx := WithExecCtx(context.Background(), ec)
		stack := []uint64{999_999, binary.BigEndian.Uint64([]byte{0, 0, 0, 0, 0, 0, 0, 1})}
		hostSet()(ctx, nil, stack)
	}()

	errVal, ok := panicked.(error)
	if !ok || (!errors.Is(errVal, ErrStorageQuotaExceeded) && !strings.Contains(errVal.Error(), "quota")) {
		t.Fatalf("expected ErrStorageQuotaExceeded panic, got %v", panicked)
	}
}
