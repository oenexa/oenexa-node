package vm

import (
	"context"
	"errors"
	"testing"

	"github.com/oenexa/oenexa/internal/crypto"
)

func TestPhase1_WASM_ElseAndNestedEndGasBypassClosed(t *testing.T) {
	ctx := context.Background()
	v, err := NewVM(ctx)
	if err != nil {
		t.Fatalf("NewVM: %v", err)
	}
	defer v.Close(ctx)

	// Build a valid WASM binary exporting:
	// loop $L;
	//   i32.const 0;
	//   if               (0x04 0x40)
	//     nop            (0x01)
	//   else             (0x05)
	//     block          (0x02 0x40)
	//       br 0         (0x0c 0x00)
	//     end            (0x0b)
	//     nop x 8        (operations AFTER nested end!)
	//   end              (0x0b)
	//   br $L            (0x0c 0x00)
	// end                (0x0b)
	body := []byte{
		0x00,       // 0 locals
		0x03, 0x40, // loop
		0x41, 0x00, // i32.const 0 (forces false -> else branch)
		0x04, 0x40, // if
		0x01,       // nop
		0x05,       // else
		0x02, 0x40, // block
		0x0c, 0x00, // br 0
		0x0b,                                           // end block
		0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, // post-end ops
		0x0b,       // end if
		0x0c, 0x00, // br loop
		0x0b, // end loop
		0x0b, // end fn
	}
	wasm := []byte{
		0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
		0x01, 0x04, 0x01, 0x60, 0x00, 0x00,
		0x03, 0x02, 0x01, 0x00,
		0x07, 0x08, 0x01, 0x04, 'b', 'y', 'p', 's', 0x00, 0x00,
		0x0a, byte(len(body) + 2), 0x01, byte(len(body)),
	}
	wasm = append(wasm, body...)

	addr := crypto.Hash256([]byte("wasm_else_end_test"))
	if err := v.Deploy(ctx, addr, wasm); err != nil {
		t.Fatalf("Deploy: %v", err)
	}
	codeHash := crypto.Hash256(wasm)

	// Intentionally pass context.Background() WITHOUT WithExecCtx to verify VM.Call attaches ec automatically.
	ec := &ExecutionContext{
		ContractAddr: addr,
		GasLimit:     120,
	}
	_, callErr := v.Call(ctx, ec, codeHash, "byps")
	if !errors.Is(callErr, ErrOutOfGas) {
		t.Fatalf("expected deterministic ErrOutOfGas on else/post-end loop, got %v (gasUsed=%d)", callErr, ec.TotalGasUsed())
	}
}
