#!/usr/bin/env bash
# =============================================================================
# OENEXA (ONX Chain / ONXC) — Pre-Mainnet Chaos, Partition & Soak Campaign Runner
# Runs multi-node BFT split-brain safety, asymmetric partition heal, rolling
# validator crash recovery, WAN jitter/drop chaos, snapshot fast-sync, and
# sustained RPC/block soak suites under configurable durations.
#
# Usage:
#   bash scripts/run-chaos-soak.sh              # Standard pre-mainnet campaign
#   OENEXA_CHAOS_DURATION=30s OENEXA_SOAK_DURATION=30s bash scripts/run-chaos-soak.sh
#   USE_RACE=1 bash scripts/run-chaos-soak.sh   # With Go -race detector (requires cgo/gcc)
# =============================================================================
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

export GOWORK="${GOWORK:-off}"
export GOSUMDB="${GOSUMDB:-sum.golang.org}"

CHAOS_DURATION="${OENEXA_CHAOS_DURATION:-4s}"
SOAK_DURATION="${OENEXA_SOAK_DURATION:-6s}"
TEST_TIMEOUT="${CHAOS_TIMEOUT:-10m}"

RACE_FLAG=""
if [ "${USE_RACE:-0}" = "1" ] && [ "${CGO_ENABLED:-1}" != "0" ]; then
  export CGO_ENABLED=1
  RACE_FLAG="-race"
else
  export CGO_ENABLED="${CGO_ENABLED:-0}"
fi

echo "▶ Running OENEXA pre-mainnet chaos, partition & soak campaign"
echo "  OENEXA_CHAOS_DURATION=${CHAOS_DURATION} | OENEXA_SOAK_DURATION=${SOAK_DURATION} | RACE=${USE_RACE:-0}"

OENEXA_CHAOS_DURATION="${CHAOS_DURATION}" \
OENEXA_SOAK_DURATION="${SOAK_DURATION}" \
go test -mod=readonly ${RACE_FLAG} -count=1 -v -timeout="${TEST_TIMEOUT}" \
  ./internal/consensus/... ./internal/p2p/... \
  -run "TestValidatorSet_HasOneThird|TestEngine_ProcessVoteSkips|TestNode_BlockPeer"

OENEXA_CHAOS_DURATION="${CHAOS_DURATION}" \
OENEXA_SOAK_DURATION="${SOAK_DURATION}" \
go test -mod=readonly ${RACE_FLAG} -count=1 -v -timeout="${TEST_TIMEOUT}" \
  ./test \
  -run "TestChaos_|TestCluster_|TestSoak_"

echo "✓ OENEXA chaos, partition & soak resilience campaign passed"
