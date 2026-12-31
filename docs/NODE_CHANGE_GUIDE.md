# Node change and release guide

Use this alongside the [development plan](DEVELOPMENT_PLAN.md). The worked change covers block reads and readiness. Neither changes chain state, consensus, transaction encoding or key formats.

## 1. Establish the baseline

Record the branch, base SHA, platform, Go version and active module. Use a disposable data directory with no validator credentials. Run from the node root. Commands use a POSIX shell.

```sh
export GOWORK=off
git status --short --branch
git rev-parse HEAD
go version
go env GOMOD GOOS GOARCH CGO_ENABLED
go mod verify
```

Check the version against [go.mod](../go.mod). Stop if the module path points outside this checkout. Keep private keys, tokens and endpoint query strings out of fixtures and CI logs.

## 2. Trace the contract before changing it

Follow the request from [HTTP routing](../internal/rpc/server.go) through [access control](../internal/rpc/server_security.go), [handlers](../internal/rpc/server_handlers.go), [dispatch](../internal/rpc/api.go), [height parsing](../internal/rpc/block_height.go) and [block lookup](../internal/rpc/api_chain.go). Preserve request bounds and authorization on both aliases.

| Input | Expected behavior | Reason |
| --- | --- | --- |
| Count 8 from either height method | Request index 7 for the last block | [Engine.Height](../internal/consensus/engine.go) counts genesis |
| Count 0 | No tip exists | Prevent unsigned underflow |
| `[0]` or `["earliest"]` | Look up genesis | Zero is an explicit index |
| `[9007199254740993,true]` | Look up that exact integer | A compatibility flag must never trigger floating point rounding |
| `["0X2a"]` or `["42"]` | Look up index 42 | Decimal is the default |
| `[null]`, `[1.0]`, `[1e3]`, negative or overflow | Invalid parameters before lookup | No implicit genesis or partial conversion |
| Valid index absent from storage | Block not found | Keep the consumer checkpoint unchanged |

Latest, safe and finalized resolve to the same current tip on a nonempty chain. These aliases supply no independent finality evidence. A displayed block or an HTTP success cannot authorize payment. Browser clients must reject numeric values beyond their safe integer range.

## 3. Write the failing case first

Use the [parser table](../internal/rpc/block_height_test.go) for exact integer boundaries and [dispatch tests](../internal/rpc/rpc_dispatch_test.go) for JSON-RPC error codes. For probes use the real [healthcheck](../cmd/healthcheck/main.go) with a loopback listener. Record the expected failure, make the smallest change and rerun. Keep Go files below 385 lines.

```sh
go test -mod=readonly -count=1 ./cmd/healthcheck ./internal/rpc
go test -mod=readonly -coverprofile=coverage.out ./internal/rpc
go tool cover -func=coverage.out
```

Review missed lines by function. Report package coverage separately. Validate both aliases, a missing block and a valid block against an isolated node before promoting a release.

## 4. Check deployment configuration

The argument takes precedence over OENEXA_RPC_URL, then RPC_URL, then the loopback default. A root URL probes /readyz. Configure a direct HTTP(S) endpoint without credentials or query parameters. Remove redirecting proxies and custom paths from probe configuration before rollout.

| GET path | Required HTTP 200 body | Operational use |
| --- | --- | --- |
| /healthz | ok | HTTP process response |
| /livez | alive | Liveness |
| /readyz | ready | Readiness predicate when registered |

The probe waits at most three seconds, checks at most 32 body bytes plus one overflow byte and trims surrounding whitespace. A redirect, wrong marker, oversized body or 503 fails. Keep an unready node out of routing. Check store initialization and sync separately. Do not restart a validator solely because it is catching up.

## 5. Verify the release candidate

```sh
CGO_ENABLED=0 go build -mod=readonly -trimpath ./...
go vet -mod=readonly ./...
golangci-lint run ./...
gosec -exclude-dir=deploy/extractions ./...
govulncheck ./...
go test -mod=readonly -count=1 -timeout=5m ./...
(cd deploy/extractions/oenexa-identity && go test -mod=readonly -count=1 ./...)
CGO_ENABLED=1 go test -mod=readonly -race -count=1 -timeout=5m ./...
go test -mod=readonly -run='^$' -fuzz=FuzzJSONRPCDispatch -fuzztime=5s ./internal/rpc
```

Run the race gate on a supported host with a C compiler. Check all six fuzz targets, secret checks and image build in [CI](../.github/workflows/ci.yml). Attach the commit, test output, tool versions, scan findings and comparison against [benchmark baselines](BENCHMARKS.md). Investigate any regression before release. Follow the [release checklist](RELEASE_CHECKLIST.md) for signing and artifact review.

## 6. Canary and rollback

Use one non-signing staging replica first. Compare chain ID and a fixed block hash with an independently verified peer. Check readiness, block progression, RPC error rates and latency against the previous build. Investigate rising invalid-parameter counts for older clients sending exponent or fractional forms. Record method, error category and request correlation ID only.

Stop promotion on a hash mismatch, persistent readiness failure or unexpected checkpoint movement. Drain the candidate, restore the previous approved image and matching probe configuration, then repeat the same fixed-height and readiness checks. Never rewind chain data, duplicate a signing identity or manually credit a wallet during recovery. Record the incident and revert the change through review.
