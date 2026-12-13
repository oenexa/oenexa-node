#!/usr/bin/env bash
# =============================================================================
# OENEXA (ONX Chain) — Incremental Delta Testing & Task Checkpoint Runner
# Prevents redundant re-runs of already-verified packages, fuzzers, and CI
# gates by combining Git change detection, Go dependency-graph analysis, and
# content-addressed task stamps.
# =============================================================================
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
STAMP_DIR="${DELTA_STAMP_DIR:-$ROOT_DIR/.cache/stamps}"

export GOWORK="${GOWORK:-off}"
export GOSUMDB="${GOSUMDB:-sum.golang.org}"

MODULE="github.com/oenexa/oenexa"

# ── Helpers ──────────────────────────────────────────────────────────────────

sha256_stream() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 | awk '{print $1}'
  else
    openssl dgst -sha256 | awk '{print $NF}'
  fi
}

sha256_file() {
  local f="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$f" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$f" | awk '{print $1}'
  else
    openssl dgst -sha256 "$f" | awk '{print $NF}'
  fi
}

collect_changed_files() {
  local base_ref="${1:-${DELTA_BASE_REF:-}}"
  local files=""

  if git -C "$ROOT_DIR" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    if git -C "$ROOT_DIR" rev-parse --verify HEAD >/dev/null 2>&1; then
      files+=$'\n'"$(git -C "$ROOT_DIR" diff --name-only HEAD 2>/dev/null || true)"
    else
      files+=$'\n'"$(git -C "$ROOT_DIR" diff --name-only --cached 2>/dev/null || true)"
    fi
    files+=$'\n'"$(git -C "$ROOT_DIR" ls-files --others --exclude-standard 2>/dev/null || true)"

    if [[ -n "$base_ref" ]] && git -C "$ROOT_DIR" rev-parse --verify "${base_ref}^{commit}" >/dev/null 2>&1; then
      local range_diff
      range_diff="$(git -C "$ROOT_DIR" diff --name-only "${base_ref}...HEAD" 2>/dev/null || git -C "$ROOT_DIR" diff --name-only "${base_ref}..HEAD" 2>/dev/null || true)"
      files+=$'\n'"$range_diff"
    else
      # When working tree matches HEAD cleanly, fall back to the latest commit diff.
      if [[ -z "$(printf '%s\n' "$files" | sed '/^[[:space:]]*$/d')" ]] && git -C "$ROOT_DIR" rev-parse --verify "HEAD~1^{commit}" >/dev/null 2>&1; then
        files+=$'\n'"$(git -C "$ROOT_DIR" diff --name-only HEAD~1..HEAD 2>/dev/null || true)"
      fi
    fi
  fi

  printf '%s\n' "$files" | tr -d '\r' | sed '/^[[:space:]]*$/d' | sort -u
}

is_full_scope_file() {
  case "$1" in
    go.mod|go.sum|Makefile|.golangci.yml|.golangci.yaml|scripts/delta-check.sh|.github/workflows/*)
      return 0
      ;;
    *)
      return 1
      ;;
  esac
}

is_doc_file() {
  case "$1" in
    *.md|docs/*)
      return 0
      ;;
    *)
      return 1
      ;;
  esac
}

load_pkg_graph() {
  (cd "$ROOT_DIR" && go list -mod=readonly -f '{{.ImportPath}}|{{join .Imports " "}}|{{join .TestImports " "}} {{join .XTestImports " "}}' ./... 2>/dev/null) | tr -d '\r'
}

map_file_to_pkg_rel() {
  local f="$1"
  is_doc_file "$f" && return 1
  case "$f" in
    deploy/extractions/*) return 1 ;;
    configs/*)
      printf '%s\n' "./internal/config"
      return 0
      ;;
  esac

  local dir
  if [[ "$f" == */* ]]; then
    dir="${f%/*}"
  else
    dir="."
  fi

  while [[ "$dir" != "." && -n "$dir" ]]; do
    if compgen -G "$ROOT_DIR/$dir/*.go" >/dev/null 2>&1; then
      printf './%s\n' "$dir"
      return 0
    fi
    if [[ "$dir" == */* ]]; then
      dir="${dir%/*}"
    else
      dir="."
    fi
  done

  if compgen -G "$ROOT_DIR/*.go" >/dev/null 2>&1; then
    printf '.\n'
    return 0
  fi
  return 1
}

# ── Subcommand: docs-only ────────────────────────────────────────────────────

cmd_docs_only() {
  local base_ref="${1:-}"
  local changed
  changed="$(collect_changed_files "$base_ref")"
  [[ -n "$changed" ]] || return 1

  while IFS= read -r f; do
    is_doc_file "$f" || return 1
  done <<< "$changed"
  return 0
}

# ── Subcommand: submodule-changed ────────────────────────────────────────────

cmd_submodule_changed() {
  local base_ref="${1:-}"
  local changed
  changed="$(collect_changed_files "$base_ref")"
  [[ -n "$changed" ]] || return 0

  while IFS= read -r f; do
    if is_full_scope_file "$f" || [[ "$f" == deploy/extractions/oenexa-identity/* ]]; then
      return 0
    fi
  done <<< "$changed"
  return 1
}

# ── Subcommand: changed-pkgs ─────────────────────────────────────────────────

cmd_changed_pkgs() {
  local base_ref="${1:-}"
  local changed
  changed="$(collect_changed_files "$base_ref")"

  if [[ -z "$changed" ]]; then
    return 0
  fi

  local f
  while IFS= read -r f; do
    if is_full_scope_file "$f"; then
      printf './...\n'
      return 0
    fi
  done <<< "$changed"

  local seeds=""
  local mapped
  while IFS= read -r f; do
    if mapped="$(map_file_to_pkg_rel "$f")"; then
      seeds+=$'\n'"$mapped"
    fi
  done <<< "$changed"

  seeds="$(printf '%s\n' "$seeds" | sed '/^[[:space:]]*$/d' | sort -u)"
  [[ -n "$seeds" ]] || return 0

  local graph
  graph="$(load_pkg_graph)"
  if [[ -z "$graph" ]]; then
    printf './...\n'
    return 0
  fi

  awk -v mod="$MODULE" -v seed_list="$seeds" '
    function to_rel(imp,   r) {
      if (imp == mod) return "."
      if (index(imp, mod "/") == 1) {
        r = substr(imp, length(mod) + 2)
        return "./" r
      }
      return ""
    }
    BEGIN {
      n = split(seed_list, sarr, "\n")
      for (i = 1; i <= n; i++) {
        if (sarr[i] != "") seed[sarr[i]] = 1
      }
    }
    {
      split($0, parts, "|")
      pkg_imp = parts[1]
      pkg_rel = to_rel(pkg_imp)
      if (pkg_rel == "") next
      valid[pkg_rel] = 1

      nc = split(parts[2], carr, " ")
      for (i = 1; i <= nc; i++) {
        drel = to_rel(carr[i])
        if (drel != "" && drel != pkg_rel) {
          rev_code[drel, pkg_rel] = 1
        }
      }

      nt = split(parts[3], tarr, " ")
      for (i = 1; i <= nt; i++) {
        drel = to_rel(tarr[i])
        if (drel != "" && drel != pkg_rel) {
          rev_test[drel, pkg_rel] = 1
        }
      }
    }
    END {
      # First propagate through non-test package imports (transitive build impact).
      for (s in seed) {
        if (valid[s]) {
          code_dirty[s] = 1
          final_dirty[s] = 1
        }
      }
      changed_flag = 1
      while (changed_flag) {
        changed_flag = 0
        for (pair in rev_code) {
          split(pair, kv, SUBSEP)
          d = kv[1]; p = kv[2]
          if (code_dirty[d] && !code_dirty[p] && valid[p]) {
            code_dirty[p] = 1
            final_dirty[p] = 1
            changed_flag = 1
          }
        }
      }
      # Add packages whose tests import any affected package.
      for (pair in rev_test) {
        split(pair, kv, SUBSEP)
        d = kv[1]; p = kv[2]
        if (code_dirty[d] && valid[p]) {
          final_dirty[p] = 1
        }
      }
      for (p in final_dirty) {
        print p
      }
    }
  ' <<< "$graph" | sort -u
}

# ── Subcommand: test-changed ─────────────────────────────────────────────────

cmd_test_changed() {
  local base_ref=""
  local -a test_flags=()
  local parsing_flags=0

  while [[ $# -gt 0 ]]; do
    if [[ "$parsing_flags" -eq 1 ]]; then
      test_flags+=("$1")
    elif [[ "$1" == "--" ]]; then
      parsing_flags=1
    elif [[ -z "$base_ref" ]]; then
      base_ref="$1"
    else
      test_flags+=("$1")
    fi
    shift
  done

  if [[ ${#test_flags[@]} -eq 0 ]]; then
    test_flags=(-mod=readonly -timeout=180s)
  fi

  local -a pkgs=()
  while IFS= read -r line; do
    [[ -n "$line" ]] && pkgs+=("$line")
  done < <(cmd_changed_pkgs "$base_ref")

  if [[ ${#pkgs[@]} -eq 0 ]]; then
    echo "[delta/skip] No affected Go packages in root module."
  else
    echo "[delta/run] go test ${test_flags[*]} ${pkgs[*]}"
    (cd "$ROOT_DIR" && go test "${test_flags[@]}" "${pkgs[@]}")
  fi

  if cmd_submodule_changed "$base_ref"; then
    echo "[delta/run] submodule deploy/extractions/oenexa-identity: go test ${test_flags[*]} ./..."
    (cd "$ROOT_DIR/deploy/extractions/oenexa-identity" && go test "${test_flags[@]}" ./...)
  else
    echo "[delta/skip] Submodule deploy/extractions/oenexa-identity unchanged."
  fi
}

# ── Subcommand: fuzz-changed ─────────────────────────────────────────────────

cmd_fuzz_changed() {
  local base_ref="${1:-}"
  local fuzztime="${DELTA_FUZZTIME:-5s}"
  local -a pkgs=()
  while IFS= read -r line; do
    [[ -n "$line" ]] && pkgs+=("$line")
  done < <(cmd_changed_pkgs "$base_ref")

  if [[ ${#pkgs[@]} -eq 0 ]]; then
    echo "[delta/skip] No affected packages for fuzz smoke tests."
    return 0
  fi

  local full=0
  local p
  for p in "${pkgs[@]}"; do
    [[ "$p" == "./..." ]] && full=1
  done

  run_fuzz_if_affected() {
    local pkg="$1"
    local target="$2"
    if [[ "$full" -eq 1 ]]; then
      echo "[fuzz/run] $target ($pkg)"
      (cd "$ROOT_DIR" && go test -mod=readonly -run='^$' -fuzz="$target" -fuzztime="$fuzztime" "$pkg")
      return 0
    fi
    local item
    for item in "${pkgs[@]}"; do
      if [[ "$item" == "$pkg" ]]; then
        echo "[fuzz/run] $target ($pkg)"
        (cd "$ROOT_DIR" && go test -mod=readonly -run='^$' -fuzz="$target" -fuzztime="$fuzztime" "$pkg")
        return 0
      fi
    done
    echo "[fuzz/skip] $target ($pkg unaffected)"
  }

  run_fuzz_if_affected "./internal/core" "FuzzTransactionValidate"
  run_fuzz_if_affected "./internal/storage" "FuzzBinaryBlockDecode"
  run_fuzz_if_affected "./internal/p2p" "FuzzP2PPacketDecode"
  run_fuzz_if_affected "./internal/rpc" "FuzzJSONRPCDispatch"
  run_fuzz_if_affected "./internal/vm" "FuzzWASMInstrumentGas"
  run_fuzz_if_affected "./test" "FuzzTransactionGobDecode"
}

# ── Subcommand: stamp ────────────────────────────────────────────────────────

compute_scope_fingerprint() {
  local task_cmd="$1"
  shift
  local -a scopes=("$@")
  {
    echo "go=$(go version 2>/dev/null || echo unknown)"
    echo "env=${GOOS:-}|${GOARCH:-}|${CGO_ENABLED:-}|${GOWORK:-}|${GOFLAGS:-}"
    echo "cmd=$task_cmd"
    if git -C "$ROOT_DIR" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
      echo "---ls-files---"
      git -C "$ROOT_DIR" ls-files -s -- "${scopes[@]}" 2>/dev/null || true
      echo "---diff---"
      git -C "$ROOT_DIR" diff -- "${scopes[@]}" 2>/dev/null || true
      echo "---untracked---"
      while IFS= read -r uf; do
        [[ -n "$uf" && -f "$ROOT_DIR/$uf" ]] || continue
        echo "$uf:$(sha256_file "$ROOT_DIR/$uf")"
      done < <(git -C "$ROOT_DIR" ls-files --others --exclude-standard -- "${scopes[@]}" 2>/dev/null | sort -u)
    else
      # Non-git fallback: hash file paths, sizes, and mtimes/contents.
      local s
      for s in "${scopes[@]}"; do
        if [[ -e "$ROOT_DIR/$s" ]]; then
          find "$ROOT_DIR/$s" -type f | sort | while IFS= read -r fp; do
            echo "$fp:$(sha256_file "$fp")"
          done
        fi
      done
    fi
  } | sha256_stream
}

cmd_stamp() {
  if [[ $# -lt 3 ]]; then
    echo "Usage: $0 stamp <task-name> <scope...> -- <cmd...>" >&2
    return 2
  fi

  local task_name="$1"
  shift
  local safe_name="${task_name//[^A-Za-z0-9._-]/_}"

  local -a scopes=()
  while [[ $# -gt 0 && "$1" != "--" ]]; do
    scopes+=("$1")
    shift
  done

  if [[ "${1:-}" != "--" ]]; then
    echo "Error: missing '--' separator in stamp command" >&2
    return 2
  fi
  shift

  if [[ $# -eq 0 ]]; then
    echo "Error: missing command after '--'" >&2
    return 2
  fi
  if [[ ${#scopes[@]} -eq 0 ]]; then
    scopes=(".")
  fi

  local -a cmd=("$@")
  local fp
  fp="$(compute_scope_fingerprint "${cmd[*]}" "${scopes[@]}")"
  local short_fp="${fp:0:12}"
  local stamp_file="$STAMP_DIR/${safe_name}.stamp"

  if [[ "${DELTA_FORCE:-0}" != "1" && -f "$stamp_file" ]]; then
    local existing
    existing="$(tr -d '[:space:]' < "$stamp_file")"
    if [[ "$existing" == "$fp" ]]; then
      echo "[cached/skipped] $task_name (unchanged: $short_fp)"
      return 0
    fi
  fi

  echo "[run] $task_name (fingerprint: $short_fp)"
  (cd "$ROOT_DIR" && "${cmd[@]}")
  mkdir -p "$STAMP_DIR"
  printf '%s\n' "$fp" > "$stamp_file"
}

# ── Subcommand: stamp-pkgs ───────────────────────────────────────────────────

cmd_stamp_pkgs() {
  local -a test_flags=(-mod=readonly -timeout=180s)
  local suffix=""
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --race)
        test_flags=(-mod=readonly -race -timeout=300s)
        suffix="_race"
        ;;
      *)
        test_flags+=("$1")
        ;;
    esac
    shift
  done

  local graph
  graph="$(load_pkg_graph)"
  if [[ -z "$graph" ]]; then
    echo "Error: failed to load module package graph" >&2
    return 1
  fi

  local pkg_scopes
  pkg_scopes="$(awk -v mod="$MODULE" '
    function to_rel(imp,   r) {
      if (imp == mod) return "."
      if (index(imp, mod "/") == 1) {
        r = substr(imp, length(mod) + 2)
        return "./" r
      }
      return ""
    }
    function to_dir(rel) {
      if (rel == ".") return "."
      sub(/^\.\//, "", rel)
      return rel
    }
    {
      split($0, parts, "|")
      pkg_rel = to_rel(parts[1])
      if (pkg_rel == "") next
      pkgs[pkg_rel] = 1
      nc = split(parts[2], carr, " ")
      for (i = 1; i <= nc; i++) {
        drel = to_rel(carr[i])
        if (drel != "") code_edge[pkg_rel, drel] = 1
      }
      nt = split(parts[3], tarr, " ")
      for (i = 1; i <= nt; i++) {
        drel = to_rel(tarr[i])
        if (drel != "") test_edge[pkg_rel, drel] = 1
      }
    }
    END {
      for (p in pkgs) {
        delete seen
        delete queue
        head = 1; tail = 0
        seen[p] = 1; queue[++tail] = p
        # Seed with direct test imports so their transitive non-test deps are tracked too.
        for (pair in test_edge) {
          split(pair, kv, SUBSEP)
          if (kv[1] == p && !(kv[2] in seen)) {
            seen[kv[2]] = 1
            queue[++tail] = kv[2]
          }
        }
        while (head <= tail) {
          cur = queue[head++]
          for (pair in code_edge) {
            split(pair, kv, SUBSEP)
            if (kv[1] == cur && !(kv[2] in seen)) {
              seen[kv[2]] = 1
              queue[++tail] = kv[2]
            }
          }
        }
        out = ""
        for (s in seen) {
          out = out " " to_dir(s)
        }
        printf "%s|%s\n", p, substr(out, 2)
      }
    }
  ' <<< "$graph" | sort)"

  local -a stale_pkgs=()
  local -a stale_stamps=()
  local -a stale_fps=()
  local pkg dirs_str
  while IFS='|' read -r pkg dirs_str; do
    [[ -n "$pkg" ]] || continue
    local task_id="pkg_${pkg#./}${suffix}"
    task_id="${task_id//\//_}"
    local safe_name="${task_id//[^A-Za-z0-9._-]/_}"
    local -a scopes=("go.mod" "go.sum")
    local d
    for d in $dirs_str; do
      scopes+=("$d")
    done
    local fp
    fp="$(compute_scope_fingerprint "go test ${test_flags[*]} $pkg" "${scopes[@]}")"
    local stamp_file="$STAMP_DIR/${safe_name}.stamp"
    if [[ "${DELTA_FORCE:-0}" != "1" && -f "$stamp_file" ]] && [[ "$(tr -d '[:space:]' < "$stamp_file")" == "$fp" ]]; then
      echo "[cached/skipped] $task_id (unchanged: ${fp:0:12})"
    else
      stale_pkgs+=("$pkg")
      stale_stamps+=("$stamp_file")
      stale_fps+=("$fp")
    fi
  done <<< "$pkg_scopes"

  if [[ ${#stale_pkgs[@]} -gt 0 ]]; then
    echo "[run/batch] Testing ${#stale_pkgs[@]} affected package(s): ${stale_pkgs[*]}"
    (cd "$ROOT_DIR" && go test "${test_flags[@]}" "${stale_pkgs[@]}")
    mkdir -p "$STAMP_DIR"
    local idx
    for ((idx = 0; idx < ${#stale_pkgs[@]}; idx++)); do
      printf '%s\n' "${stale_fps[$idx]}" > "${stale_stamps[$idx]}"
    done
  fi

  cmd_stamp "submodule_oenexa-identity${suffix}" "deploy/extractions/oenexa-identity" -- \
    bash -c 'cd "$1" && shift && go test "$@" ./...' _ "$ROOT_DIR/deploy/extractions/oenexa-identity" "${test_flags[@]}"
}

# ── Subcommand: stamp-status / stamp-clear ───────────────────────────────────

cmd_stamp_status() {
  if [[ ! -d "$STAMP_DIR" ]] || ! compgen -G "$STAMP_DIR/*.stamp" >/dev/null 2>&1; then
    echo "No checkpoints recorded in $STAMP_DIR"
    return 0
  fi
  local sf name fp
  for sf in "$STAMP_DIR"/*.stamp; do
    name="$(basename "$sf" .stamp)"
    fp="$(tr -d '[:space:]' < "$sf")"
    printf '%-42s %s\n' "$name" "${fp:0:12}"
  done
}

cmd_stamp_clear() {
  local target="${1:-}"
  if [[ -z "$target" ]]; then
    rm -rf "$STAMP_DIR"
    echo "Cleared all checkpoints in $STAMP_DIR"
  else
    local safe_name="${target//[^A-Za-z0-9._-]/_}"
    rm -f "$STAMP_DIR/${safe_name}.stamp"
    echo "Cleared checkpoint $safe_name"
  fi
}

# ── Dispatch ─────────────────────────────────────────────────────────────────

usage() {
  cat <<'EOF'
Usage: scripts/delta-check.sh <subcommand> [args...]

Subcommands:
  docs-only [base-ref]                 Exit 0 if only Markdown/docs files changed
  submodule-changed [base-ref]         Exit 0 if oenexa-identity submodule needs testing
  changed-pkgs [base-ref]              Print affected Go package paths (with reverse deps)
  test-changed [base-ref] [-- flags]   Test only affected Go packages (+ submodule if touched)
  fuzz-changed [base-ref]              Run fuzz smoke tests only for affected packages
  stamp <name> <scopes...> -- <cmd...> Run command only if scoped content fingerprint changed
  stamp-pkgs [--race]                  Test and checkpoint every Go package by transitive deps
  stamp-status                         List recorded task checkpoints
  stamp-clear [name]                   Remove one or all task checkpoints
EOF
}

main() {
  local sub="${1:-}"
  shift || true
  case "$sub" in
    docs-only)         cmd_docs_only "$@" ;;
    submodule-changed) cmd_submodule_changed "$@" ;;
    changed-pkgs)      cmd_changed_pkgs "$@" ;;
    test-changed)      cmd_test_changed "$@" ;;
    fuzz-changed)      cmd_fuzz_changed "$@" ;;
    stamp)             cmd_stamp "$@" ;;
    stamp-pkgs)        cmd_stamp_pkgs "$@" ;;
    stamp-status)      cmd_stamp_status "$@" ;;
    stamp-clear)       cmd_stamp_clear "$@" ;;
    -h|--help|"")      usage ;;
    *)
      echo "Unknown subcommand: $sub" >&2
      usage >&2
      exit 2
      ;;
  esac
}

main "$@"
