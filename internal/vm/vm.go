package vm

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

const (
	// MaxMemoryPages limits each WASM instance to 256 * 64 KiB = 16 MiB.
	MaxMemoryPages = 256
	// MaxWASMBytes caps deployed contract bytecode at 512 KiB.
	MaxWASMBytes = 512 * 1024
	// DefaultCallTimeout caps WASM contract execution as a secondary watchdog alongside deterministic gas.
	DefaultCallTimeout = 5 * time.Second
	// MaxCompiledModules caps the in-memory compiled WASM module cache to prevent OOM.
	MaxCompiledModules = 512
)

// VM manages WASM contract compilation, deterministic gas instrumentation, and execution via wazero.
type VM struct {
	mu          sync.RWMutex
	rt          wazero.Runtime
	modules     map[string]wazero.CompiledModule // codeHash hex -> compiled module
	moduleOrder []string                         // FIFO eviction ring for MaxCompiledModules
	seq         atomic.Uint64                    // unique suffix for module instance names
}

// NewVM creates a new VM and registers the OENEXA host module.
func NewVM(ctx context.Context) (*VM, error) {
	features := api.CoreFeaturesV2.
		SetEnabled(api.CoreFeatureSIMD, false).
		SetEnabled(api.CoreFeatureNonTrappingFloatToIntConversion, false)
	cfg := wazero.NewRuntimeConfig().
		WithCoreFeatures(features).
		WithCloseOnContextDone(true).
		WithMemoryLimitPages(MaxMemoryPages)
	rt := wazero.NewRuntimeWithConfig(ctx, cfg)
	v := &VM{
		rt:      rt,
		modules: make(map[string]wazero.CompiledModule),
	}
	if err := v.registerHostModule(ctx); err != nil {
		_ = rt.Close(ctx)
		return nil, err
	}
	return v, nil
}

// registerHostModule installs all OENEXA host functions under the "env" module.
func (v *VM) registerHostModule(ctx context.Context) error {
	_, err := v.rt.NewHostModuleBuilder("env").
		NewFunctionBuilder().
		WithGoModuleFunction(hostGet(), []api.ValueType{api.ValueTypeI32}, []api.ValueType{api.ValueTypeI64}).
		Export("onxc_get").
		NewFunctionBuilder().
		WithGoModuleFunction(hostSet(), []api.ValueType{api.ValueTypeI32, api.ValueTypeI64}, []api.ValueType{}).
		Export("onxc_set").
		NewFunctionBuilder().
		WithGoModuleFunction(hostTransfer(), []api.ValueType{api.ValueTypeI32, api.ValueTypeI64}, []api.ValueType{api.ValueTypeI64}).
		Export("onxc_transfer").
		NewFunctionBuilder().
		WithGoModuleFunction(hostBalance(), []api.ValueType{api.ValueTypeI32}, []api.ValueType{api.ValueTypeI64}).
		Export("onxc_balance").
		NewFunctionBuilder().
		WithGoModuleFunction(hostLog(), []api.ValueType{api.ValueTypeI32, api.ValueTypeI32}, []api.ValueType{}).
		Export("onxc_log").
		NewFunctionBuilder().
		WithGoModuleFunction(hostCaller(), []api.ValueType{}, []api.ValueType{api.ValueTypeI64}).
		Export("onxc_caller").
		NewFunctionBuilder().
		WithGoModuleFunction(hostCallerBytes(), []api.ValueType{api.ValueTypeI32}, []api.ValueType{}).
		Export("onxc_caller_bytes").
		NewFunctionBuilder().
		WithGoModuleFunction(hostSelfBytes(), []api.ValueType{api.ValueTypeI32}, []api.ValueType{}).
		Export("onxc_self_bytes").
		NewFunctionBuilder().
		WithGoModuleFunction(hostBlockHeight(), []api.ValueType{}, []api.ValueType{api.ValueTypeI64}).
		Export("onxc_block_height").
		NewFunctionBuilder().
		WithGoModuleFunction(hostBlockTimestamp(), []api.ValueType{}, []api.ValueType{api.ValueTypeI64}).
		Export("onxc_block_timestamp").
		NewFunctionBuilder().
		WithGoModuleFunction(hostValue(), []api.ValueType{}, []api.ValueType{api.ValueTypeI64}).
		Export("onxc_value").
		NewFunctionBuilder().
		WithGoModuleFunction(hostGas(), []api.ValueType{api.ValueTypeI64}, []api.ValueType{}).
		Export(gasImportName).
		Instantiate(ctx)
	return err
}

// HasModule reports whether a contract with codeHash is already compiled in the VM cache.
func (v *VM) HasModule(codeHash [crypto.HashSize]byte) bool {
	if v == nil {
		return false
	}
	v.mu.RLock()
	_, ok := v.modules[crypto.ToHex(codeHash)]
	v.mu.RUnlock()
	return ok
}

// Deploy validates, instruments with deterministic gas metering, and caches a contract's WASM bytecode.
func (v *VM) Deploy(ctx context.Context, _ [crypto.AddressSize]byte, code []byte) error {
	if len(code) > MaxWASMBytes {
		return fmt.Errorf("contract bytecode %d exceeds max %d bytes", len(code), MaxWASMBytes)
	}
	codeHash := crypto.Hash256(code)
	key := crypto.ToHex(codeHash)

	v.mu.RLock()
	_, exists := v.modules[key]
	v.mu.RUnlock()
	if exists {
		return nil
	}

	// Validate unmodified binary first via wazero before deterministic gas instrumentation.
	rawMod, err := v.rt.CompileModule(ctx, code)
	if err != nil {
		return fmt.Errorf("compile WASM: %w", err)
	}
	_ = rawMod.Close(ctx)

	instrumented, err := InstrumentGas(code)
	if err != nil {
		return fmt.Errorf("instrument WASM gas: %w", err)
	}

	compiled, err := v.rt.CompileModule(ctx, instrumented)
	if err != nil {
		return fmt.Errorf("compile metered WASM: %w", err)
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	if _, exists := v.modules[key]; exists {
		_ = compiled.Close(ctx)
		return nil
	}
	if len(v.modules) >= MaxCompiledModules && len(v.moduleOrder) > 0 {
		evict := v.moduleOrder[0]
		v.moduleOrder = v.moduleOrder[1:]
		if old, ok := v.modules[evict]; ok {
			_ = old.Close(ctx)
			delete(v.modules, evict)
		}
	}
	v.modules[key] = compiled
	v.moduleOrder = append(v.moduleOrder, key)
	return nil
}

// Call invokes a named export function of the contract identified by codeHash.
func (v *VM) Call(
	ctx context.Context,
	ec *ExecutionContext,
	codeHash [crypto.HashSize]byte,
	funcName string,
	params ...uint64,
) ([]uint64, error) {
	if ec != nil {
		ec.lastErr = nil
		ctx = WithExecCtx(ctx, ec)
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultCallTimeout)
		defer cancel()
	}

	key := crypto.ToHex(codeHash)
	v.mu.RLock()
	compiled, ok := v.modules[key]
	v.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("contract isn't deployed: %s", key)
	}

	instanceName := fmt.Sprintf("contract_%s_%d", key[:8], v.seq.Add(1))
	cfg := wazero.NewModuleConfig().WithName(instanceName)
	mod, err := v.rt.InstantiateModule(ctx, compiled, cfg)
	if err != nil {
		if ec != nil && ec.lastErr != nil {
			return nil, fmt.Errorf("instantiate module: %w", ec.lastErr)
		}
		return nil, fmt.Errorf("instantiate module: %w", err)
	}
	defer func() {
		_ = mod.Close(context.Background())
	}()

	fn := mod.ExportedFunction(funcName)
	if fn == nil {
		return nil, fmt.Errorf("%w: %q", ErrFunctionNotFound, funcName)
	}

	result, err := fn.Call(ctx, params...)
	if err != nil {
		if ec != nil && ec.lastErr != nil {
			return nil, fmt.Errorf("call %q: %w", funcName, ec.lastErr)
		}
		return nil, fmt.Errorf("call %q: %w", funcName, err)
	}
	return result, nil
}

// Close releases all wazero resources.
func (v *VM) Close(ctx context.Context) {
	_ = v.rt.Close(ctx)
}
