# OENEXA Node Development Plan

## Scope and starting point

This plan covers incremental improvements to node lifecycle handling, health reporting, API data presentation, benchmarks, developer tooling and documentation. It draws on the node entry point and lifecycle, healthcheck, metrics, Rosetta data responses, benchmark CLI and reporting code, version formatting, existing tests and operator documentation. It is not a complete review of every package.

The node is assembled in `internal/node`. The CLI starts it through `cmd/node`, while `cmd/onx-bench` runs the benchmark suite in `internal/benchmark`. The repository declares Go 1.27.5 in `go.mod`. A file count found 387 Go files, all below the repository's 385-line ceiling at the time of this review.

## Findings to address

| Priority | Finding | Evidence |
| --- | --- | --- |
| 1 | The healthcheck accepts any HTTP 200 response, including a JSON-RPC error or an invalid response body. The tests in `healthcheck_test.go` exercise the test server directly. | `cmd/healthcheck/main.go`, `cmd/healthcheck/healthcheck_test.go` |
| 1 | The Rosetta transaction converter labels every operation `SUCCESS`, including when called for a pending transaction. It calculates the fee from the gas limit and price without consulting the stored receipt. | `internal/rosetta/data_block.go`, `internal/rosetta/data_network.go`, `internal/storage/blockchain.go` |
| 1 | Benchmark reports can retain the default network label after `-net-delay` changes. Comparisons show a zero percentage when the baseline is zero and do not flag different workloads. | `cmd/onx-bench/main.go`, `internal/benchmark/spec.go`, `internal/benchmark/report.go` |
| 1 | `SaveJSON` describes its write as atomic, but currently calls `os.WriteFile` directly. An interrupted write can leave a partial report. | `internal/benchmark/report.go` |
| 2 | The benchmark context does not reach the execution benchmark's setup or loops. Cancellation can be delayed until that phase ends. | `internal/benchmark/report.go`, `internal/benchmark/suite_cluster.go` |
| 2 | Shutdown closes stores after a five second wait even when tracked goroutines have not finished. The timeout behavior needs a defined outcome and a reproducible lifecycle test. | `internal/node/node.go` |
| 3 | `BlockProductionDuration` is declared as a histogram, but the reviewed source search found no observation calls. Confirm where the measurement should start and end. | `internal/metrics/metrics.go`, `internal/node/node.go` |
| 3 | Resource reporting calls a before and after goroutine difference `PeakGoroutines`. The heap difference also drops decreases to zero. Clarify what each metric measures. | `internal/benchmark/metrics.go`, `internal/benchmark/spec.go` |
| 3 | The operator guide lists Go 1.27.4 while `go.mod` requires 1.27.5. | `docs/OPERATOR_GUIDE.md`, `go.mod` |

These are source observations. Confirm the behavior with focused tests before changing implementation.

## Step 1. Establish the baseline

1. Record the Go version, branch, operating system and relevant build settings.
2. Run the existing benchmark package and CLI tests with `GOWORK=off` and `-mod=readonly`. Record results and failures without changing dependencies.
3. Capture a quick benchmark report and its configuration. Keep it as a local comparison artifact.

**Done when** another contributor can reproduce the baseline and identify the workload used.

## Step 2. Make health and runtime reporting useful

1. Add tests that call `runHealthcheck` with a valid response, a JSON-RPC error, malformed JSON and a missing result.
2. Parse the response and report success only for the expected successful response. Keep transport and HTTP failures distinguishable in the output.
3. Decide which production interval the block duration histogram should measure. Add an observation at the matching lifecycle point and test it. Check existing consumers before changing the metric name or removing it.

**Done when** healthcheck exit status reflects the RPC result and the duration metric has a documented, testable meaning.

## Step 3. Align Rosetta responses with recorded outcomes

1. Add response tests for a committed success, a committed failure, a missing receipt and a pending transaction.
2. Trace the existing receipt access from the Rosetta handler. Use recorded outcomes and fees for committed operations where available.
3. Define and document how to represent pending transactions and missing data. Preserve response compatibility where possible and test any intentional change.

**Done when** responses reflect the available records and tests cover each outcome.

## Step 4. Correct benchmark reports

1. Add tests for a changed delay, an explicit profile label, a zero baseline and reports with different workloads.
2. Derive the default label from the final configuration. Show an unavailable percentage when the baseline is zero and warn when configurations differ.
3. Write JSON through a temporary file in the destination directory, close it before replacement, and clean it up on failure. Check replacement behavior on supported operating systems and document any limits.
4. Preserve existing JSON fields where possible. If a format change is necessary, version the schema and test reading older reports.

**Done when** focused tests cover the cases and a report identifies its actual workload and comparison limits.

## Step 5. Make benchmark cancellation predictable

1. Add tests for a context canceled before the run and during execution setup or iteration.
2. Pass the context into the execution phase and check it between units of work.
3. Return the context error with the phase name and ensure temporary resources are cleaned up.

**Done when** cancellation returns within the documented bounds and the CLI reports the failure clearly.

## Step 6. Define node shutdown behavior

1. Write a lifecycle test with a controlled background task that exits promptly, then one that exceeds the shutdown deadline.
2. Define when tasks receive cancellation, when stores may close and what is reported if a task does not stop in time.
3. Implement the smallest lifecycle change that meets the chosen behavior. Keep repeated shutdown calls safe and preserve the existing public interface.

**Done when** tests show the expected close order and timeout behavior without relying on fixed sleeps.

## Step 7. Clarify measurements and operator guidance

1. Define whether resource values represent snapshots, differences or sampled peaks. Align names and Markdown labels with those definitions while preserving report compatibility.
2. Add focused tests for decreasing heap usage and goroutine counts.
3. Align the operator guide with `go.mod` and document the benchmark flags, interpretation and comparison limits.
4. Update the changelog when implementation lands.

**Done when** report labels, tests and operator examples describe the same behavior.

## Step 8. Verify and review each change

1. Run the affected package tests and build the required binaries with `GOWORK=off`, `-mod=readonly` and `CGO_ENABLED=0`.
2. Repeat the quick benchmark with the same configuration. Record the host, Go version, workload and output alongside any comparison.
3. Review changes in small commits. Keep each step independently reversible and retain the prior report format during migration where feasible.

## Rollback

Revert the commit for the affected step. Retain the previous binary and benchmark artifacts until the replacement has been checked. If shutdown behavior changes, stop the test node and restore the previous binary before restarting it.
