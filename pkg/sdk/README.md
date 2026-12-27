# ONX Chain Go SDK (`github.com/oenexa/oenexa/pkg/sdk`)

Production Go client and offline post-quantum signing SDK (NIST FIPS 204 `ML-DSA-65`) for **ONX Chain** (`Chain ID: 1`, `ONXC`, 9 decimals).

## Features

- **Canonical Wire Codec (`ONXTX01`)**: Byte-for-byte identical transaction serialization and signing payload encoding shared with the TypeScript SDK (`sdk/typescript`) and verified against `sdk/test-vectors/tx-vectors.json`.
- **Offline ML-DSA-65 Signing**: Generate, seed-derive, sign, verify, and `Zeroize()` keypairs completely offline for air-gapped exchange cold custody and HSM workflows.
- **Exact Integer Monetary Arithmetic**: `ParseONXC` / `FormatONXC` use pure 64-bit integer math in atomic `nano-ONXC` (`1 ONXC = 10^9 nano-ONXC`), preventing floating-point drift.
- **Resilient JSON-RPC 2.0 Client**: `context.Context` cancellation, Bearer auth, typed `*RPCError`, finality polling (`WaitForFinality`), and automatic exponential-backoff retries exclusively on idempotent read RPCs (never auto-retrying `onxc_sendRawTransaction`).

## Quick Start

```go
package main

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/oenexa/oenexa/pkg/sdk"
)

func main() {
	net := sdk.MainnetNetwork()
	client, err := sdk.NewClient(sdk.ClientConfig{
		Endpoint:   net.RPCEndpoint,
		Timeout:    10 * time.Second,
		MaxRetries: 2,
	})
	if err != nil {
		log.Fatal(err)
	}

	// Offline ML-DSA-65 keypair
	kp, err := sdk.GenerateKeypair()
	if err != nil {
		log.Fatal(err)
	}
	defer kp.Zeroize()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	nonce, err := client.Nonce(ctx, kp.Address())
	if err != nil {
		log.Fatal(err)
	}
	fees, err := client.FeeEstimate(ctx)
	if err != nil {
		log.Fatal(err)
	}
	amount, err := sdk.ParseONXC("12.5")
	if err != nil {
		log.Fatal(err)
	}
	recipient, err := sdk.ParseAddress("0x0000000000000000000000000000000000000000000000000000000000000001")
	if err != nil {
		log.Fatal(err)
	}

	tx := sdk.NewTransfer(net.ChainID, kp.Address(), recipient, nonce, amount, fees.BaseFee+fees.StandardTip)
	if err := tx.Sign(kp); err != nil {
		log.Fatal(err)
	}
	txHash, err := client.SendRawTransaction(ctx, tx)
	if err != nil {
		log.Fatal(err)
	}
	finality, err := client.WaitForFinality(ctx, txHash, 500*time.Millisecond)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Finalized tx %s in block #%d (success=%v)\n", finality.TxHash, finality.BlockHeight, finality.Success)
}
```

## Semantic Versioning & Compatibility

- Current version: `v0.1.0` (`sdk.SDKVersion`).
- Wire compatibility: emits canonical `ONXTX01` binary transactions accepted by `onxc_sendRawTransaction` and Rosetta `/construction/combine`, while `DecodeTransaction` also decodes legacy Go `gob` transactions.
