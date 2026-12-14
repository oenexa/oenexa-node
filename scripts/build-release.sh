#!/usr/bin/env bash
# =============================================================================
# OENEXA (ONX Chain / ONXC) — Reproducible Signed Release Artifact Builder
# Builds static CGO_ENABLED=0 -trimpath binaries matching internal/upgrade
# asset names (node-<os>-<arch>, oenexa-cli-<os>-<arch>), generates SHA-3-256
# digests (.sha3sum + SHA3SUMS), verifies bit-for-bit reproducibility, and
# optionally signs/verifies with an ML-DSA-65 maintainer keystore.
# =============================================================================
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

export GOWORK="${GOWORK:-off}"
export CGO_ENABLED=0

VERSION="${1:-${VERSION:-$(git describe --tags --abbrev=0 2>/dev/null || echo 'v1.0.0')}}"
OUT_DIR="${OUT_DIR:-dist/release}"
TARGETS="${TARGETS:-linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64}"
LDFLAGS="-s -w -buildid= -X github.com/oenexa/oenexa/internal/upgrade.version=${VERSION}"

TMP_DIR="$(mktemp -d)"
cleanup() {
  rm -rf "$TMP_DIR"
}
trap cleanup EXIT

HOST_EXT=""
case "$(go env GOOS)" in
  windows) HOST_EXT=".exe" ;;
esac
HELPER_BIN="$TMP_DIR/oenexa-node${HOST_EXT}"

echo "▶ Building host release helper (version=${VERSION})..."
go build -mod=readonly -trimpath -ldflags="$LDFLAGS" -o "$HELPER_BIN" ./cmd/node

rm -rf "$OUT_DIR"
mkdir -p "$OUT_DIR"

build_target() {
  local goos="$1"
  local goarch="$2"
  local pkg="$3"
  local out_path="$4"
  GOOS="$goos" GOARCH="$goarch" go build -mod=readonly -trimpath -ldflags="$LDFLAGS" -o "$out_path" "$pkg"
}

echo "▶ Cross-compiling reproducible release binaries into ${OUT_DIR}..."
assets=()
for target in $TARGETS; do
  goos="${target%/*}"
  goarch="${target#*/}"
  ext=""
  if [ "$goos" = "windows" ]; then
    ext=".exe"
  fi

  node_asset="${OUT_DIR}/node-${goos}-${goarch}${ext}"
  cli_asset="${OUT_DIR}/oenexa-cli-${goos}-${goarch}${ext}"

  echo "  • ${target} -> $(basename "$node_asset"), $(basename "$cli_asset")"
  build_target "$goos" "$goarch" "./cmd/node" "$node_asset"
  build_target "$goos" "$goarch" "./cmd/oenexa-cli" "$cli_asset"

  assets+=("$node_asset" "$cli_asset")
done

if [ "${SKIP_REPRO_CHECK:-0}" != "1" ]; then
  repro_bin="$TMP_DIR/repro-node-linux-amd64"
  if [ -f "${OUT_DIR}/node-linux-amd64" ]; then
    echo "▶ Verifying deterministic reproducibility (linux/amd64 rebuild)..."
    build_target "linux" "amd64" "./cmd/node" "$repro_bin"
    h1="$("$HELPER_BIN" release checksum --file "${OUT_DIR}/node-linux-amd64" | tr -d '\r' | awk '/^sha3-256/{print $3}')"
    h2="$("$HELPER_BIN" release checksum --file "$repro_bin" | tr -d '\r' | awk '/^sha3-256/{print $3}')"
    if [ -z "$h1" ] || [ "$h1" != "$h2" ]; then
      echo "ERROR: non-reproducible build detected (${h1} != ${h2})" >&2
      exit 1
    fi
    echo "  ✓ Reproducible SHA-3-256 verified: ${h1}"
  fi
fi

echo "▶ Writing per-asset .sha3sum files and combined SHA3SUMS manifest..."
MANIFEST_FILE="${OUT_DIR}/SHA3SUMS"
: > "$MANIFEST_FILE"

for asset in "${assets[@]}"; do
  "$HELPER_BIN" release checksum --file "$asset" --write >/dev/null
  digest="$(tr -d '\r\n' < "${asset}.sha3sum")"
  printf '%s  %s\n' "$digest" "$(basename "$asset")" >> "$MANIFEST_FILE"
done

if [ -n "${RELEASE_KEYSTORE:-}" ]; then
  if [ ! -f "$RELEASE_KEYSTORE" ]; then
    echo "ERROR: RELEASE_KEYSTORE file not found: $RELEASE_KEYSTORE" >&2
    exit 1
  fi
  if [ -z "${ONXC_PASSWORD:-}" ]; then
    echo "ERROR: ONXC_PASSWORD must be exported when RELEASE_KEYSTORE is set" >&2
    exit 1
  fi

  echo "▶ Signing artifacts with ML-DSA-65 maintainer keystore..."
  pubkey_hex="$("$HELPER_BIN" release pubkey --keystore "$RELEASE_KEYSTORE" | tr -d '\r' | awk '/^PubKey/{print $3}')"
  if [ -z "$pubkey_hex" ]; then
    echo "ERROR: failed to derive ML-DSA-65 public key from keystore" >&2
    exit 1
  fi
  printf '%s\n' "$pubkey_hex" > "${OUT_DIR}/RELEASE_PUBKEY.txt"

  for asset in "${assets[@]}"; do
    "$HELPER_BIN" release sign --keystore "$RELEASE_KEYSTORE" --file "$asset" >/dev/null
    "$HELPER_BIN" release verify --file "$asset" --sha3 "${asset}.sha3sum" --sig "${asset}.sig" --pubkey "$pubkey_hex" >/dev/null
  done
  echo "  ✓ Signed and verified ${#assets[@]} release artifacts with ML-DSA-65"
else
  echo "ℹ RELEASE_KEYSTORE not set — generated reproducible binaries and SHA-3-256 digests only."
fi

echo "✓ Release artifacts ready in ${OUT_DIR}"
ls -lh "$OUT_DIR"
