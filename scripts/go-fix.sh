#!/usr/bin/env bash
set -euo pipefail

# Run go fix to a fixed point without hiding diagnostics or masking errors.
#
# In Go 1.27, cmd/go discards a package's vet.fix.zip archive whenever the fix
# tool exits non-zero (for example when two analyzers propose overlapping edits
# in the same package and fix exits 1 with "applied N of M fixes"). When a pass
# stops making diff progress with strictly conflict-only output, this script
# runs the reported analyzers individually on only the conflicting packages to
# break cross-analyzer overlaps, and stops cleanly if only stable unresolvable
# conflicts remain.

GO_BIN="${GO_BIN:-go}"
GO_FIX_MAX_PASSES="${GO_FIX_MAX_PASSES:-5}"

if [ "$#" -eq 0 ]; then
  set -- ./...
fi

tmp_dir=$(mktemp -d)
cleanup() {
  rm -rf "$tmp_dir"
}
trap cleanup EXIT HUP INT TERM

diff_hash() {
  git diff -- . ':!go.mod' ':!go.sum' | git hash-object --stdin
}

run_go_fix() {
  local out_file="$1"
  shift
  local status=0
  set +e
  "$GO_BIN" fix "$@" 2>&1 | tee "$out_file"
  status="${PIPESTATUS[0]}"
  set -e
  return "$status"
}

is_conflict_line() {
  local line="$1"
  [[ "$line" =~ ^fix:\ applied\ [0-9]+\ of\ [0-9]+\ fix(es)?\;\ [0-9]+\ file(s)?\ updated\.\ \(Re-run\ the\ command\ to\ apply\ more\.\)$ ]] ||
    [[ "$line" =~ ^fix:\ [0-9]+\ of\ [0-9]+\ fix(es)?\ skipped\ \(e\.g\.\ due\ to\ conflicts\)$ ]]
}

# Succeeds only when output contains at least one go fix conflict line and every
# other non-empty line is a benign go package header or module download line.
is_conflict_only_output() {
  local out_file="$1"
  local conflict_count=0
  local line
  while IFS= read -r line || [ -n "$line" ]; do
    if [[ "$line" =~ ^[[:space:]]*$ ]]; then
      continue
    fi
    if is_conflict_line "$line"; then
      conflict_count=$((conflict_count + 1))
      continue
    fi
    if [[ "$line" =~ ^go:\ downloading\  ]] || [[ "$line" =~ ^#\  ]]; then
      continue
    fi
    return 1
  done <"$out_file"
  [ "$conflict_count" -gt 0 ]
}

# Print unique package import paths that reported a conflict in out_file.
extract_conflict_packages() {
  local out_file="$1"
  local current_pkg=""
  local line
  local seen=$'\n'
  while IFS= read -r line || [ -n "$line" ]; do
    if [[ "$line" =~ ^#\ ([^\[][^[:space:]]*) ]]; then
      current_pkg="${BASH_REMATCH[1]}"
      current_pkg="${current_pkg%_test}"
      continue
    fi
    if is_conflict_line "$line" && [ -n "$current_pkg" ]; then
      if [[ "$seen" != *$'\n'"$current_pkg"$'\n'* ]]; then
        seen="${seen}${current_pkg}"$'\n'
        printf '%s\n' "$current_pkg"
      fi
    fi
  done <"$out_file"
}

# Run each reported analyzer (excluding embedlit) individually on the
# conflicting packages to break cross-analyzer overlaps.
resolve_conflicting_packages() {
  local fixtool
  fixtool="$("$GO_BIN" env GOTOOLDIR)/fix"
  if [ ! -x "$fixtool" ]; then
    return 0
  fi

  local vet_out="${tmp_dir}/vet-json.out"
  local vet_status=0
  set +e
  "$GO_BIN" vet -vettool="$fixtool" -json -embedlit=false "$@" >"$vet_out" 2>&1
  vet_status=$?
  set -e
  if [ "$vet_status" -ne 0 ]; then
    cat "$vet_out"
    return "$vet_status"
  fi

  local analyzers=()
  local analyzer
  while IFS= read -r analyzer; do
    if [ -n "$analyzer" ] && [ "$analyzer" != "embedlit" ]; then
      analyzers+=("$analyzer")
    fi
  done < <(awk '/^\t\t"[a-z0-9_-]+": \[($|[^\]])/ { sub(/^\t\t"/, ""); sub(/": \[.*$/, ""); print }' "$vet_out" | sort -u)

  if [ "${#analyzers[@]}" -eq 0 ]; then
    return 0
  fi

  local an_out="${tmp_dir}/analyzer.out"
  local an_status
  for analyzer in "${analyzers[@]}"; do
    an_status=0
    run_go_fix "$an_out" "-${analyzer}" "$@" || an_status=$?
    if [ "$an_status" -gt 1 ]; then
      return "$an_status"
    fi
    if [ "$an_status" -eq 1 ] && ! is_conflict_only_output "$an_out"; then
      return 1
    fi
  done
  return 0
}

pass_out="${tmp_dir}/pass.out"
converged=false
for pass in $(seq 1 "$GO_FIX_MAX_PASSES"); do
  before=$(diff_hash)
  status=0
  run_go_fix "$pass_out" -embedlit=false "$@" || status=$?
  if [ "$status" -gt 1 ]; then
    exit "$status"
  fi
  if [ "$status" -eq 1 ] && ! is_conflict_only_output "$pass_out"; then
    exit 1
  fi

  after=$(diff_hash)
  echo "go fix pass $pass: diff $before -> $after"
  if [ "$before" = "$after" ]; then
    if [ "$status" -eq 0 ]; then
      converged=true
      break
    fi

    conflict_pkgs=()
    while IFS= read -r pkg; do
      if [ -n "$pkg" ]; then
        conflict_pkgs+=("$pkg")
      fi
    done < <(extract_conflict_packages "$pass_out")

    if [ "${#conflict_pkgs[@]}" -gt 0 ]; then
      resolve_conflicting_packages "${conflict_pkgs[@]}"
      resolved_after=$(diff_hash)
      echo "go fix pass $pass conflict resolution: diff $after -> $resolved_after"
      if [ "$resolved_after" != "$after" ]; then
        continue
      fi
    fi

    echo "go fix pass $pass: only stable conflicting fixes remain; stopping at fixed point."
    converged=true
    break
  fi
done

if [ "$converged" != true ]; then
  echo "go fix did not converge after $GO_FIX_MAX_PASSES passes."
  git --no-pager diff --stat
  exit 1
fi
