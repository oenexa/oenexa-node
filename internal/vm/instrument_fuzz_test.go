package vm

import "testing"

// FuzzWASMInstrumentGas ensures arbitrary or malformed WASM binaries passed to
// the bytecode gas-metering pass never panic or exhaust memory.
func FuzzWASMInstrumentGas(f *testing.F) {
	// Minimal empty WASM module + infinite-loop WASM + truncated header
	f.Add([]byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00})
	f.Add([]byte{})
	f.Add([]byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00, 0x01, 0x04, 0x01, 0x60, 0x00, 0x00})

	f.Fuzz(func(t *testing.T, wasmBytes []byte) {
		if len(wasmBytes) > 256*1024 {
			return
		}
		_, _ = InstrumentGas(wasmBytes)
	})
}
