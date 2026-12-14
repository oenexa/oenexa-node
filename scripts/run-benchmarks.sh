#!/usr/bin/env bash
# =============================================================================
# ONX Chain (oenexa-node) — Reproducible Policy Section 21 Benchmark Runner
# Measures multi-node BFT consensus/finality, propagation, execution, state/
# snapshot sync, LevelDB growth/pruning, cold startup, and Go microbenchmarks.
# =============================================================================
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

export GOWORK="${GOWORK:-off}"
export GOSUMDB="${GOSUMDB:-sum.golang.org}"

OUT_DIR="${BENCH_OUT_DIR:-$ROOT_DIR/.cache/benchmarks}"
DOC_MD="${BENCH_DOC_MD:-$ROOT_DIR/docs/BENCHMARKS.md}"
mkdir -p "$OUT_DIR"

BASE_JSON="$OUT_DIR/baseline.json"
UPDATED_JSON="$OUT_DIR/updated.json"
TMP_MD="$OUT_DIR/suite-report.md"
MICRO_TXT="$OUT_DIR/micro-bench.txt"

VALIDATORS="${BENCH_VALIDATORS:-4}"
BLOCKS="${BENCH_BLOCKS:-5}"
TXS="${BENCH_TXS:-25}"
ACCOUNTS="${BENCH_ACCOUNTS:-100}"
RETAIN="${BENCH_RETAIN:-2}"
UPDATED_TXS="${BENCH_UPDATED_TXS:-50}"

echo "=== [1/3] Running Baseline Multi-Node Suite (${VALIDATORS} validators, ${BLOCKS} blocks x ${TXS} txs, 0ms delay) ==="
go run -mod=readonly ./cmd/onx-bench \
  -validators="$VALIDATORS" \
  -blocks="$BLOCKS" \
  -txs="$TXS" \
  -accounts="$ACCOUNTS" \
  -retain="$RETAIN" \
  -net-delay=0ms \
  -net-profile="127.0.0.1 loopback (libp2p Noise+Yamux+GossipSub, baseline ${BLOCKS}x${TXS} txs, 0ms added RTT)" \
  -out-json="$BASE_JSON" > /dev/null

echo "=== [2/3] Running Updated High-Load Suite (${VALIDATORS} validators, ${BLOCKS} blocks x ${UPDATED_TXS} txs) ==="
go run -mod=readonly ./cmd/onx-bench \
  -validators="$VALIDATORS" \
  -blocks="$BLOCKS" \
  -txs="$UPDATED_TXS" \
  -accounts="$ACCOUNTS" \
  -retain="$RETAIN" \
  -net-delay=0ms \
  -net-profile="127.0.0.1 loopback (libp2p Noise+Yamux+GossipSub, updated 2x workload ${BLOCKS}x${UPDATED_TXS} txs, 0ms added RTT)" \
  -baseline="$BASE_JSON" \
  -out-json="$UPDATED_JSON" \
  -out-md="$TMP_MD" > /dev/null

echo "=== [3/3] Running Go Microbenchmarks ==="
go test -mod=readonly -run='^$' -bench='Benchmark(TransactionComputeHash|MLDSA|Mempool|MPTUpdate|MPTCommitRoot_10k|MPTGet|MPTProve|VerifyProof|EncodeAccountHash|StateDBSetGet|StateDBCommitRoot_10k|ApplyBlockSequential|ApplyBlockParallel|TPS_|StateStoreSave1kAccounts|BFT_|Storage_|Cluster_)' \
  -benchtime=50ms -benchmem -timeout=120s \
  ./internal/core ./internal/crypto ./internal/mempool ./internal/mpt ./internal/state ./internal/consensus ./internal/storage ./test \
  | tee "$MICRO_TXT"

{
  cat "$TMP_MD"
  printf '\n## 4. Reproducible Go Package Benchmarks (`go test -bench`)\n\n'
  printf 'Executed with `-benchtime=50ms -benchmem`:\n\n'
  printf '```text\n'
  grep -E '^(goos:|goarch:|pkg:|cpu:|Benchmark|PASS|ok )' "$MICRO_TXT" || cat "$MICRO_TXT"
  printf '```\n'
} > "$DOC_MD"

echo "✓ Generated Policy Section 21 benchmark report at $DOC_MD"
