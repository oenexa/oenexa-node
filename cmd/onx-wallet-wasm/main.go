//go:build js && wasm

package main

import (
	"encoding/json"
	"syscall/js"
)

func argString(args []js.Value, idx int) string {
	if idx >= len(args) {
		return ""
	}
	v := args[idx]
	if v.IsUndefined() || v.IsNull() {
		return ""
	}
	return v.String()
}

func wrapAsync(fn func(args []js.Value) (any, error)) js.Func {
	return js.FuncOf(func(_ js.Value, args []js.Value) any {
		argCopy := append([]js.Value(nil), args...)
		promiseConstructor := js.Global().Get("Promise")
		var handler js.Func
		handler = js.FuncOf(func(_ js.Value, promArgs []js.Value) any {
			resolve := promArgs[0]
			reject := promArgs[1]
			go func() {
				out, err := fn(argCopy)
				if err != nil {
					reject.Invoke(js.Global().Get("Error").New(err.Error()))
					return
				}
				payload, mErr := json.Marshal(out)
				if mErr != nil {
					reject.Invoke(js.Global().Get("Error").New(mErr.Error()))
					return
				}
				resolve.Invoke(string(payload))
			}()
			return nil
		})
		prom := promiseConstructor.New(handler)
		handler.Release()
		return prom
	})
}

func main() {
	api := js.Global().Get("Object").New()
	api.Set("ready", true)

	api.Set("createKeystore", wrapAsync(func(args []js.Value) (any, error) {
		return CreateKeystoreJSON(argString(args, 0), argString(args, 1))
	}))

	api.Set("recoverKeystore", wrapAsync(func(args []js.Value) (any, error) {
		return RecoverKeystoreJSON(argString(args, 0), argString(args, 1), argString(args, 2))
	}))

	api.Set("peekKeystoreAddress", wrapAsync(func(args []js.Value) (any, error) {
		addr, err := PeekKeystoreAddress(argString(args, 0))
		if err != nil {
			return nil, err
		}
		return map[string]string{"address": addr}, nil
	}))

	api.Set("unlockKeystore", wrapAsync(func(args []js.Value) (any, error) {
		return UnlockKeystoreJSON(argString(args, 0), argString(args, 1))
	}))

	api.Set("signTransaction", wrapAsync(func(args []js.Value) (any, error) {
		return SignTransactionFromKeystore(argString(args, 0))
	}))

	api.Set("signWalletBindingChallenge", wrapAsync(func(args []js.Value) (any, error) {
		return SignWalletBindingChallenge(argString(args, 0))
	}))

	js.Global().Set("onxWalletWasm", api)

	// Keep the WASM module alive cleanly for browser Promise invocations.
	select {}
}
