#!/usr/bin/env bash
# Runs golangci-lint's protobufnil analyzer strictly on Go lines added or
# modified since BASE (diff ratchet). Existing hits on untouched lines are
# skipped so legacy call sites burn down without breaking optional-submessage
# patch semantics.
set -euo pipefail

base=${1:-}
shift || true
if [ -z "$base" ]; then
  exit 0
fi

git cat-file -e "$base^{commit}" 2>/dev/null || git fetch --depth=1 origin "$base"

pkgs=("$@")
if [ "${#pkgs[@]}" -eq 0 ]; then
  seen=" "
  while IFS= read -r f; do
    [ -n "$f" ] || continue
    d=$(dirname "$f")
    [ -d "$d" ] || continue
    case "$seen" in
      *" $d "*) continue ;;
    esac
    seen="$seen$d "
    if [ "$d" = "." ]; then
      pkgs+=(".")
    else
      pkgs+=("./$d")
    fi
  done < <(git diff --name-only --diff-filter=ACMR "$base" -- '*.go')
fi

if [ "${#pkgs[@]}" -eq 0 ]; then
  exit 0
fi

exec .tools/bin/golangci-lint run --enable-only=protobufnil --new-from-rev="$base" "${pkgs[@]}"
