#!/bin/bash
set -euo pipefail

# Test for scripts/release/prune-draft-release-assets.sh and
# upload-draft-release.sh. A stubbed gh serves a fixture release whose state
# (missing, true for a draft, false once published) lives in a file, supports
# per-asset upload failure injection, and logs every mutating call, so the test
# proves what each script changes without reaching GitHub.

repo_dir=$(cd -- "$(dirname -- "$0")/../.." && pwd)
script="$repo_dir/scripts/release/prune-draft-release-assets.sh"
upload_script="$repo_dir/scripts/release/upload-draft-release.sh"
temp_dir=$(mktemp -d)
cleanup() {
  rm -rf "$temp_dir"
}
trap cleanup EXIT HUP INT TERM

mkdir -p "$temp_dir/bin" "$temp_dir/out/installers" "$temp_dir/out/cli"
cat > "$temp_dir/bin/gh" <<'EOF'
#!/bin/bash
set -euo pipefail
state=$(cat "${FIXTURE_STATE:?}")
case "$*" in
  *"--json isDraft"*)
    [ "$state" != missing ] || exit 1
    echo "$state"
    ;;
  *"--json assets"*) cat "${FIXTURE_ASSETS:?}" ;;
  "release create "*)
    echo "create $3" >> "${CALL_LOG:?}"
    echo true > "$FIXTURE_STATE"
    ;;
  "release edit "*) echo "edit $3" >> "${CALL_LOG:?}" ;;
  "release upload "*)
    has_clobber=0
    for arg in "$@"; do
      if [ "$arg" = "--clobber" ]; then
        has_clobber=1
      fi
    done
    if [ "$has_clobber" -ne 1 ]; then
      echo "upload missing --clobber: $*" >&2
      exit 99
    fi
    asset_name=$(basename -- "$4")
    echo "upload $3 $asset_name" >> "${CALL_LOG:?}"
    if [ -n "${FAIL_UPLOAD_ASSET:-}" ] && [ "$asset_name" = "$FAIL_UPLOAD_ASSET" ]; then
      fails=0
      if [ -f "${FAIL_UPLOAD_STATE:?}" ]; then
        fails=$(cat "$FAIL_UPLOAD_STATE")
      fi
      if [ "$fails" -lt "${FAIL_UPLOAD_COUNT:-0}" ]; then
        echo "$((fails + 1))" > "$FAIL_UPLOAD_STATE"
        echo "HTTP 408: Upload body timed out due to inactivity ($asset_name)" >&2
        exit "${FAIL_UPLOAD_EXIT:-1}"
      fi
    fi
    ;;
  "release delete-asset "*)
    echo "delete-asset $4" >> "${CALL_LOG:?}"
    echo "$4" >> "${DELETE_LOG:?}"
    ;;
  *) echo "unexpected gh $*" >&2; exit 1 ;;
esac
EOF
chmod +x "$temp_dir/bin/gh"

# Stub sleep so backoff timing is verified deterministically without waiting.
cat > "$temp_dir/bin/sleep" <<'EOF'
#!/bin/bash
set -euo pipefail
echo "$1" >> "${SLEEP_LOG:?}"
EOF
chmod +x "$temp_dir/bin/sleep"

export PATH="$temp_dir/bin:$PATH"
export FIXTURE_ASSETS="$temp_dir/assets.txt"
export DELETE_LOG="$temp_dir/deleted.txt"
export CALL_LOG="$temp_dir/calls.txt"
export SLEEP_LOG="$temp_dir/sleep.txt"
export FIXTURE_STATE="$temp_dir/state.txt"
export FAIL_UPLOAD_STATE="$temp_dir/fail-count.txt"
notes="$temp_dir/notes.md"
echo notes > "$notes"

# This run's output: the 0.57.34 asset set.
uploaded=("$temp_dir/out/checksums.txt")
for name in spacewave-linux-amd64 spacewave-linux-arm64 \
  spacewave-macos-amd64.dmg spacewave-macos-arm64.dmg \
  spacewave-windows-amd64.exe spacewave-windows-arm64.exe; do
  uploaded+=("$temp_dir/out/installers/$name")
done
for name in spacewave-cli-linux-amd64.tar.gz spacewave-cli-macos-arm64.zip; do
  uploaded+=("$temp_dir/out/cli/$name")
done

# The draft holds this run's output, two retired AppImages and a tag-assets archive.
{
  for path in "${uploaded[@]}"; do basename -- "$path"; done
  echo spacewave-linux-amd64.AppImage
  echo spacewave-linux-arm64.AppImage
  echo bifrost_Linux_x86_64.tar.gz
} > "$FIXTURE_ASSETS"

# A draft loses exactly the assets this run did not upload.
: > "$DELETE_LOG"
echo true > "$FIXTURE_STATE"
bash "$script" v0.0.0 "${uploaded[@]}" > /dev/null
expected=$'spacewave-linux-amd64.AppImage\nspacewave-linux-arm64.AppImage'
if [ "$(cat "$DELETE_LOG")" != "$expected" ]; then
  echo "draft prune deleted:" >&2
  cat "$DELETE_LOG" >&2
  exit 1
fi

# A published release fails and loses nothing.
: > "$DELETE_LOG"
echo false > "$FIXTURE_STATE"
if bash "$script" v0.0.0 "${uploaded[@]}" 2> /dev/null; then
  echo "prune accepted a published release" >&2
  exit 1
fi
if [ -s "$DELETE_LOG" ]; then
  echo "prune deleted assets from a published release" >&2
  exit 1
fi

# An empty upload set fails instead of emptying the draft.
echo true > "$FIXTURE_STATE"
if bash "$script" v0.0.0 2> /dev/null; then
  echo "prune accepted an empty upload set" >&2
  exit 1
fi

# upload_calls runs upload-draft-release.sh from the given release state and
# prints its mutating gh calls on one line.
upload_calls() {
  echo "$1" > "$FIXTURE_STATE"
  : > "$CALL_LOG"
  : > "$DELETE_LOG"
  : > "$SLEEP_LOG"
  rm -f "$FAIL_UPLOAD_STATE"
  UPLOAD_RETRY_DELAY_SECONDS=0 \
    bash "$upload_script" v0.0.0 "$notes" "${uploaded[@]}" > /dev/null 2>&1 || echo "exit=$?" >> "$CALL_LOG"
  tr '\n' ' ' < "$CALL_LOG"
}

expected_uploads=""
for path in "${uploaded[@]}"; do
  expected_uploads="${expected_uploads}upload v0.0.0 $(basename -- "$path") "
done
expected_deletes="delete-asset spacewave-linux-amd64.AppImage delete-asset spacewave-linux-arm64.AppImage "

# A published release fails before any edit, upload or delete.
got=$(upload_calls false)
if [ "$got" != "exit=1 " ]; then
  echo "upload on a published release made calls: $got" >&2
  exit 1
fi

# An existing draft is edited, uploaded and pruned, in that order.
got=$(upload_calls true)
want="edit v0.0.0 ${expected_uploads}${expected_deletes}"
if [ "$got" != "$want" ]; then
  echo "upload on a draft made calls: $got" >&2
  exit 1
fi

# A missing release is created as a draft, then uploaded and pruned.
got=$(upload_calls missing)
want="create v0.0.0 ${expected_uploads}${expected_deletes}"
if [ "$got" != "$want" ]; then
  echo "upload on a missing release made calls: $got" >&2
  exit 1
fi

# Transient upload failures on attempts 1 and 2 retry only the failing asset with
# exponential backoff, succeed on attempt 3, and still prune stale assets.
echo true > "$FIXTURE_STATE"
: > "$CALL_LOG"
: > "$DELETE_LOG"
: > "$SLEEP_LOG"
rm -f "$FAIL_UPLOAD_STATE"
stderr_log="$temp_dir/transient-stderr.txt"
UPLOAD_MAX_ATTEMPTS=4 \
  UPLOAD_RETRY_DELAY_SECONDS=5 \
  FAIL_UPLOAD_ASSET=spacewave-linux-arm64 \
  FAIL_UPLOAD_COUNT=2 \
  bash "$upload_script" v0.0.0 "$notes" "${uploaded[@]}" > /dev/null 2> "$stderr_log"

arm64_attempts=$(grep -c '^upload v0.0.0 spacewave-linux-arm64$' "$CALL_LOG")
if [ "$arm64_attempts" -ne 3 ]; then
  echo "expected 3 upload attempts for spacewave-linux-arm64, got $arm64_attempts" >&2
  exit 1
fi
amd64_attempts=$(grep -c '^upload v0.0.0 spacewave-linux-amd64$' "$CALL_LOG")
if [ "$amd64_attempts" -ne 1 ]; then
  echo "expected 1 upload attempt for spacewave-linux-amd64, got $amd64_attempts" >&2
  exit 1
fi
if [ "$(cat "$SLEEP_LOG")" != $'5\n10' ]; then
  echo "unexpected backoff sleeps on transient failure: $(tr '\n' ',' < "$SLEEP_LOG")" >&2
  exit 1
fi
if [ "$(cat "$DELETE_LOG")" != "$expected" ]; then
  echo "transient retry did not prune stale assets:" >&2
  cat "$DELETE_LOG" >&2
  exit 1
fi

# Exhausting UPLOAD_MAX_ATTEMPTS returns the failing gh exit status, reports
# the failing asset, does not upload later assets, and does not prune.
echo true > "$FIXTURE_STATE"
: > "$CALL_LOG"
: > "$DELETE_LOG"
: > "$SLEEP_LOG"
rm -f "$FAIL_UPLOAD_STATE"
stderr_log="$temp_dir/exhaust-stderr.txt"
status=0
UPLOAD_MAX_ATTEMPTS=3 \
  UPLOAD_RETRY_DELAY_SECONDS=2 \
  FAIL_UPLOAD_ASSET=spacewave-linux-arm64 \
  FAIL_UPLOAD_COUNT=99 \
  FAIL_UPLOAD_EXIT=42 \
  bash "$upload_script" v0.0.0 "$notes" "${uploaded[@]}" > /dev/null 2> "$stderr_log" || status=$?

if [ "$status" -ne 42 ]; then
  echo "expected exit status 42 after retry exhaustion, got $status" >&2
  exit 1
fi
if ! grep -Fq 'failed to upload spacewave-linux-arm64 to v0.0.0 after 3 attempt(s) (exit 42)' "$stderr_log"; then
  echo "missing failing asset report on exhaustion:" >&2
  cat "$stderr_log" >&2
  exit 1
fi
arm64_attempts=$(grep -c '^upload v0.0.0 spacewave-linux-arm64$' "$CALL_LOG")
if [ "$arm64_attempts" -ne 3 ]; then
  echo "expected 3 upload attempts before exhaustion, got $arm64_attempts" >&2
  exit 1
fi
if grep -Fq 'spacewave-macos-amd64.dmg' "$CALL_LOG"; then
  echo "uploaded later assets after exhausting retries" >&2
  exit 1
fi
if [ "$(cat "$SLEEP_LOG")" != $'2\n4' ]; then
  echo "unexpected backoff sleeps on exhaustion: $(tr '\n' ',' < "$SLEEP_LOG")" >&2
  exit 1
fi
if [ -s "$DELETE_LOG" ]; then
  echo "pruned assets after upload failure" >&2
  exit 1
fi

# Zero retry delay skips sleeping entirely.
echo true > "$FIXTURE_STATE"
: > "$SLEEP_LOG"
rm -f "$FAIL_UPLOAD_STATE"
UPLOAD_MAX_ATTEMPTS=3 \
  UPLOAD_RETRY_DELAY_SECONDS=0 \
  FAIL_UPLOAD_ASSET=spacewave-linux-arm64 \
  FAIL_UPLOAD_COUNT=1 \
  bash "$upload_script" v0.0.0 "$notes" "${uploaded[@]}" > /dev/null 2>&1
if [ -s "$SLEEP_LOG" ]; then
  echo "slept when UPLOAD_RETRY_DELAY_SECONDS=0" >&2
  exit 1
fi

# Invalid retry configuration fails before making any gh call.
for bad_env in "UPLOAD_MAX_ATTEMPTS=0" "UPLOAD_MAX_ATTEMPTS=abc" "UPLOAD_RETRY_DELAY_SECONDS=-1"; do
  : > "$CALL_LOG"
  status=0
  env "$bad_env" bash "$upload_script" v0.0.0 "$notes" "${uploaded[@]}" > /dev/null 2>&1 || status=$?
  if [ "$status" -ne 2 ]; then
    echo "expected exit 2 for $bad_env, got $status" >&2
    exit 1
  fi
  if [ -s "$CALL_LOG" ]; then
    echo "called gh despite invalid $bad_env" >&2
    exit 1
  fi
done

echo 'prune-draft-release-assets.test.sh: ok'
