#!/usr/bin/env bash
set -euo pipefail

repo_dir=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
script="${repo_dir}/scripts/go-fix.sh"
temp_dir=$(mktemp -d)
cleanup() {
  rm -rf "$temp_dir"
}
trap cleanup EXIT HUP INT TERM

make_repo() {
  local name="$1"
  local dir="${temp_dir}/${name}"
  mkdir -p "$dir" "${dir}/bin" "${dir}/tooldir"
  cat >"${dir}/tooldir/fix" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF
  chmod 755 "${dir}/tooldir/fix"
  git -C "$dir" init -q
  git -C "$dir" config user.name "Test"
  git -C "$dir" config user.email "test@example.com"
  printf 'package main\n' >"${dir}/main.go"
  git -C "$dir" add main.go
  git -C "$dir" commit -q -m "init"
  printf '%s\n' "$dir"
}

assert_contains() {
  local file="$1"
  local needle="$2"
  if ! grep -F "$needle" "$file" >/dev/null 2>&1; then
    echo "expected output in ${file} to contain: ${needle}" >&2
    cat "$file" >&2
    exit 1
  fi
}

# 1. Clean success with no changes.
dir=$(make_repo clean-noop)
cat >"${dir}/bin/go" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
echo "$*" >> "$FAKE_GO_LOG"
exit 0
EOF
chmod 755 "${dir}/bin/go"
(
  cd "$dir"
  GO_BIN="${dir}/bin/go" FAKE_GO_LOG="${dir}/calls.log" "$script" ./... >"${dir}/out.log" 2>&1
)
assert_contains "${dir}/out.log" "go fix pass 1:"
test "$(wc -l <"${dir}/calls.log" | tr -d ' ')" = "1"

# 2. Partial progress: pass 1 modifies file and exits 1 with conflict output;
# pass 2 exits 0 cleanly and converges.
dir=$(make_repo partial-progress)
cat >"${dir}/bin/go" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
count_file="${FAKE_GO_COUNT}"
n=0
if [ -f "$count_file" ]; then n=$(cat "$count_file"); fi
n=$((n + 1))
echo "$n" > "$count_file"
if [ "$n" -eq 1 ]; then
  printf 'package main\n// pass 1\n' > main.go
  printf '# example.com/pkg\n# [example.com/pkg]\nfix: applied 1 of 2 fixes; 1 file updated. (Re-run the command to apply more.)\n' >&2
  exit 1
fi
exit 0
EOF
chmod 755 "${dir}/bin/go"
(
  cd "$dir"
  GO_BIN="${dir}/bin/go" FAKE_GO_COUNT="${dir}/count" "$script" ./... >"${dir}/out.log" 2>&1
)
assert_contains "${dir}/out.log" "fix: applied 1 of 2 fixes; 1 file updated."
assert_contains "${dir}/out.log" "go fix pass 2:"
test "$(cat "${dir}/count")" = "2"

# 3. Cross-analyzer conflict deadlock (Go 1.27 discards vet.fix.zip on exit 1):
# pass 1 makes no diff change and reports conflict on example.com/pkg;
# conflict resolution queries go vet -json, runs individual analyzers
# (excluding embedlit), updates main.go; pass 2 converges with exit 0.
dir=$(make_repo cross-analyzer-resolve)
cat >"${dir}/bin/go" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
echo "$*" >> "$FAKE_GO_LOG"
case "$1" in
  env)
    printf '%s\n' "$FAKE_TOOLDIR"
    exit 0
    ;;
  vet)
    cat <<'JSON'
{
	"example.com/pkg": {
		"embedlit": [],
		"slicescontains": [{}],
		"stringsseq": [{}]
	}
}
JSON
    exit 0
    ;;
  fix)
    shift
    if [ "$1" = "-slicescontains" ]; then
      printf 'package main\n// resolved by slicescontains\n' > main.go
      exit 0
    fi
    if [ "$1" = "-stringsseq" ]; then
      exit 0
    fi
    if grep -F "resolved by slicescontains" main.go >/dev/null 2>&1; then
      exit 0
    fi
    printf '# example.com/pkg\n# [example.com/pkg]\nfix: applied 1 of 2 fixes; 1 file updated. (Re-run the command to apply more.)\n' >&2
    exit 1
    ;;
esac
EOF
chmod 755 "${dir}/bin/go"
(
  cd "$dir"
  GO_BIN="${dir}/bin/go" FAKE_GO_LOG="${dir}/calls.log" FAKE_TOOLDIR="${dir}/tooldir" "$script" ./... >"${dir}/out.log" 2>&1
)
assert_contains "${dir}/calls.log" "fix -slicescontains example.com/pkg"
assert_contains "${dir}/calls.log" "fix -stringsseq example.com/pkg"
if grep -F "fix -embedlit " "${dir}/calls.log" >/dev/null 2>&1; then
  echo "embedlit analyzer must never be enabled during conflict resolution" >&2
  exit 1
fi
assert_contains "${dir}/out.log" "go fix pass 1 conflict resolution:"
assert_contains "${dir}/out.log" "go fix pass 2:"

# 4. Stable conflict: even per-analyzer resolution leaves diff unchanged with
# strictly conflict-only output; diagnostics remain visible and script converges.
dir=$(make_repo stable-conflict)
cat >"${dir}/bin/go" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
case "$1" in
  env)
    printf '%s\n' "$FAKE_TOOLDIR"
    exit 0
    ;;
  vet)
    cat <<'JSON'
{
	"example.com/pkg": {
		"slicescontains": [{}]
	}
}
JSON
    exit 0
    ;;
  fix)
    printf '# example.com/pkg\n# [example.com/pkg]\nfix: 1 of 2 fixes skipped (e.g. due to conflicts)\n' >&2
    exit 1
    ;;
esac
EOF
chmod 755 "${dir}/bin/go"
(
  cd "$dir"
  GO_BIN="${dir}/bin/go" FAKE_TOOLDIR="${dir}/tooldir" "$script" ./... >"${dir}/out.log" 2>&1
)
assert_contains "${dir}/out.log" "fix: 1 of 2 fixes skipped (e.g. due to conflicts)"
assert_contains "${dir}/out.log" "only stable conflicting fixes remain; stopping at fixed point."

# 5. Genuine failure: exit code 2 fails immediately with status 2.
dir=$(make_repo exit-2)
cat >"${dir}/bin/go" <<'EOF'
#!/usr/bin/env bash
echo "flag provided but not defined: -bogus" >&2
exit 2
EOF
chmod 755 "${dir}/bin/go"
status=0
(
  cd "$dir"
  GO_BIN="${dir}/bin/go" "$script" ./... >"${dir}/out.log" 2>&1
) || status=$?
test "$status" -eq 2
assert_contains "${dir}/out.log" "flag provided but not defined: -bogus"

# 6. Genuine failure: exit code 1 with compile error (even alongside a conflict
# line and a file edit) fails immediately with status 1.
dir=$(make_repo genuine-exit-1)
cat >"${dir}/bin/go" <<'EOF'
#!/usr/bin/env bash
printf 'package main\n// edited\n' > main.go
printf '# example.com/pkg\nfix: applied 1 of 2 fixes; 1 file updated. (Re-run the command to apply more.)\n./main.go:1:1: undefined: broken\n' >&2
exit 1
EOF
chmod 755 "${dir}/bin/go"
status=0
(
  cd "$dir"
  GO_BIN="${dir}/bin/go" "$script" ./... >"${dir}/out.log" 2>&1
) || status=$?
test "$status" -eq 1
assert_contains "${dir}/out.log" "undefined: broken"

# 7. Genuine failure: exit code 1 with empty output must not be ignored.
dir=$(make_repo empty-exit-1)
cat >"${dir}/bin/go" <<'EOF'
#!/usr/bin/env bash
exit 1
EOF
chmod 755 "${dir}/bin/go"
status=0
(
  cd "$dir"
  GO_BIN="${dir}/bin/go" "$script" ./... >"${dir}/out.log" 2>&1
) || status=$?
test "$status" -eq 1

# 8. Genuine failure during per-analyzer conflict resolution must fail.
dir=$(make_repo resolve-failure)
cat >"${dir}/bin/go" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
case "$1" in
  env)
    printf '%s\n' "$FAKE_TOOLDIR"
    exit 0
    ;;
  vet)
    cat <<'JSON'
{
	"example.com/pkg": {
		"slicescontains": [{}]
	}
}
JSON
    exit 0
    ;;
  fix)
    shift
    if [ "$1" = "-slicescontains" ]; then
      echo "internal error in analyzer" >&2
      exit 1
    fi
    printf '# example.com/pkg\nfix: applied 1 of 2 fixes; 1 file updated. (Re-run the command to apply more.)\n' >&2
    exit 1
    ;;
esac
EOF
chmod 755 "${dir}/bin/go"
status=0
(
  cd "$dir"
  GO_BIN="${dir}/bin/go" FAKE_TOOLDIR="${dir}/tooldir" "$script" ./... >"${dir}/out.log" 2>&1
) || status=$?
test "$status" -eq 1
assert_contains "${dir}/out.log" "internal error in analyzer"

# 9. Pass limit: continuously changing files fail after GO_FIX_MAX_PASSES.
dir=$(make_repo pass-limit)
cat >"${dir}/bin/go" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
count_file="${FAKE_GO_COUNT}"
n=0
if [ -f "$count_file" ]; then n=$(cat "$count_file"); fi
n=$((n + 1))
echo "$n" > "$count_file"
printf 'package main\n// pass %s\n' "$n" > main.go
exit 0
EOF
chmod 755 "${dir}/bin/go"
status=0
(
  cd "$dir"
  GO_BIN="${dir}/bin/go" GO_FIX_MAX_PASSES=3 FAKE_GO_COUNT="${dir}/count" "$script" ./... >"${dir}/out.log" 2>&1
) || status=$?
test "$status" -eq 1
test "$(cat "${dir}/count")" = "3"
assert_contains "${dir}/out.log" "go fix did not converge after 3 passes."
assert_contains "${dir}/out.log" "main.go"

echo "PASS: scripts/go-fix.test.sh"
