#!/bin/bash
set -euo pipefail

# Test for scripts/release/dispatch-staging-producers.sh. A stubbed gh returns
# fixture JSON for gh run list and records gh workflow run invocations, while
# the real jq filters the fixture data, proving retry, skip, cap, and error
# handling without reaching GitHub.

repo_dir=$(cd -- "$(dirname -- "$0")/../.." && pwd)
script="$repo_dir/scripts/release/dispatch-staging-producers.sh"
temp_dir=$(mktemp -d)
cleanup() {
  rm -rf "$temp_dir"
}
trap cleanup EXIT HUP INT TERM

mkdir -p "$temp_dir/bin"
cat > "$temp_dir/bin/gh" <<'EOF'
#!/bin/bash
set -euo pipefail
case "$1 $2" in
  "run list")
    workflow=""
    branch=""
    event=""
    commit=""
    prev=""
    for arg in "$@"; do
      case "$prev" in
        --workflow) workflow=$arg ;;
        --branch) branch=$arg ;;
        --event) event=$arg ;;
        --commit) commit=$arg ;;
      esac
      prev=$arg
    done
    if [ "$branch" != "master" ] || [ "$event" != "workflow_dispatch" ] || [ -z "$commit" ]; then
      echo "unexpected gh run list args: $*" >&2
      exit 99
    fi
    if [ "${FAIL_RUN_LIST:-0}" = "1" ]; then
      echo "gh api error" >&2
      exit 17
    fi
    case "$workflow" in
      entrypoint-release.yml) cat "${ENTRYPOINT_RUNS:?}" ;;
      plugin-release.yml) cat "${PLUGIN_RUNS:?}" ;;
      *) echo "unexpected workflow $workflow" >&2; exit 1 ;;
    esac
    ;;
  "workflow run")
    echo "$*" >> "${DISPATCH_LOG:?}"
    ;;
  *)
    echo "unexpected gh $*" >&2
    exit 1
    ;;
esac
EOF
chmod +x "$temp_dir/bin/gh"

export PATH="$temp_dir/bin:$PATH"
export ENTRYPOINT_RUNS="$temp_dir/entrypoint-runs.json"
export PLUGIN_RUNS="$temp_dir/plugin-runs.json"
export DISPATCH_LOG="$temp_dir/dispatches.txt"

run_case() {
  local entrypoint_json=$1
  local plugin_json=$2
  shift 2
  printf '%s\n' "$entrypoint_json" > "$ENTRYPOINT_RUNS"
  printf '%s\n' "$plugin_json" > "$PLUGIN_RUNS"
  : > "$DISPATCH_LOG"
  env STAGING_RELEASE_REV=20261229130000 "$@" \
    bash "$script" deadbeef01 0.57.35-staging > "$temp_dir/stdout.txt"
}

assert_dispatches() {
  local want=$1
  local got
  got=$(cat "$DISPATCH_LOG")
  if [ "$got" != "$want" ]; then
    echo "dispatch mismatch" >&2
    echo "want:" >&2
    printf '%s\n' "$want" >&2
    echo "got:" >&2
    printf '%s\n' "$got" >&2
    exit 1
  fi
}

want_entrypoint="workflow run entrypoint-release.yml --ref master -f environment=staging -f version=0.57.35-staging -f rev=20261229130000 -f sign_artifacts=false"
want_plugin="workflow run plugin-release.yml --ref master -f environment=staging -f selection=everything"
want_both="${want_entrypoint}"$'\n'"${want_plugin}"

# Fresh commit with no runs dispatches both producers.
run_case '[]' '[]'
assert_dispatches "$want_both"

# Failed, cancelled, timed_out, and startup_failure runs are retried below cap.
run_case \
  '[{"databaseId":1,"status":"completed","conclusion":"failure"}]' \
  '[{"databaseId":2,"status":"completed","conclusion":"cancelled"}]'
assert_dispatches "$want_both"

run_case \
  '[{"databaseId":1,"status":"completed","conclusion":"failure"},{"databaseId":2,"status":"completed","conclusion":"timed_out"}]' \
  '[{"databaseId":3,"status":"completed","conclusion":"startup_failure"},{"databaseId":4,"status":"completed","conclusion":"cancelled"}]'
assert_dispatches "$want_both"

# Mixed pair: failed entrypoint retries while successful plugin is skipped.
run_case \
  '[{"databaseId":1,"status":"completed","conclusion":"failure"}]' \
  '[{"databaseId":2,"status":"completed","conclusion":"success"}]'
assert_dispatches "$want_entrypoint"

# Reverse mixed pair: successful entrypoint is skipped while cancelled plugin retries.
run_case \
  '[{"databaseId":1,"status":"completed","conclusion":"success"}]' \
  '[{"databaseId":2,"status":"completed","conclusion":"cancelled"}]'
assert_dispatches "$want_plugin"

# Reaching the per-commit cap (default 3) stops retries.
three_failures='[{"databaseId":1,"status":"completed","conclusion":"failure"},{"databaseId":2,"status":"completed","conclusion":"cancelled"},{"databaseId":3,"status":"completed","conclusion":"failure"}]'
run_case "$three_failures" "$three_failures"
assert_dispatches ""

# Custom STAGING_MAX_RUNS_PER_COMMIT cap is enforced.
two_failures='[{"databaseId":1,"status":"completed","conclusion":"failure"},{"databaseId":2,"status":"completed","conclusion":"failure"}]'
run_case "$two_failures" "$two_failures" STAGING_MAX_RUNS_PER_COMMIT=2
assert_dispatches ""

# Active runs block dispatch even alongside earlier failures.
for active_status in in_progress queued waiting requested pending; do
  active_with_failure="[{\"databaseId\":1,\"status\":\"completed\",\"conclusion\":\"failure\"},{\"databaseId\":2,\"status\":\"${active_status}\",\"conclusion\":\"\"}]"
  run_case "$active_with_failure" "$active_with_failure"
  assert_dispatches ""
done

# Null conclusion on an in_progress run also blocks dispatch.
run_case \
  '[{"databaseId":1,"status":"in_progress","conclusion":null}]' \
  '[{"databaseId":2,"status":"in_progress","conclusion":null}]'
assert_dispatches ""

# Success alongside an earlier failure skips dispatch.
run_case \
  '[{"databaseId":1,"status":"completed","conclusion":"failure"},{"databaseId":2,"status":"completed","conclusion":"success"}]' \
  '[{"databaseId":3,"status":"completed","conclusion":"success"}]'
assert_dispatches ""

# Completed non-retryable conclusions fail closed and skip dispatch.
for other_conclusion in action_required neutral skipped; do
  other_json="[{\"databaseId\":1,\"status\":\"completed\",\"conclusion\":\"${other_conclusion}\"}]"
  run_case "$other_json" "$other_json"
  assert_dispatches ""
done

# gh run list failure exits nonzero without dispatching.
printf '[]\n' > "$ENTRYPOINT_RUNS"
printf '[]\n' > "$PLUGIN_RUNS"
: > "$DISPATCH_LOG"
status=0
FAIL_RUN_LIST=1 bash "$script" deadbeef01 0.57.35-staging > /dev/null 2>&1 || status=$?
if [ "$status" -ne 17 ]; then
  echo "expected exit 17 on gh run list failure, got $status" >&2
  exit 1
fi
assert_dispatches ""

# Malformed or non-array JSON from gh run list exits nonzero without dispatching.
for bad_json in '{"not":"array"}' 'not-json' ''; do
  printf '%s\n' "$bad_json" > "$ENTRYPOINT_RUNS"
  printf '[]\n' > "$PLUGIN_RUNS"
  : > "$DISPATCH_LOG"
  if bash "$script" deadbeef01 0.57.35-staging > /dev/null 2>&1; then
    echo "expected failure for bad JSON: $bad_json" >&2
    exit 1
  fi
  assert_dispatches ""
done

# Invalid STAGING_MAX_RUNS_PER_COMMIT fails with exit 2 before dispatching.
for bad_cap in 0 abc -1; do
  : > "$DISPATCH_LOG"
  status=0
  STAGING_MAX_RUNS_PER_COMMIT="$bad_cap" bash "$script" deadbeef01 0.57.35-staging > /dev/null 2>&1 || status=$?
  if [ "$status" -ne 2 ]; then
    echo "expected exit 2 for STAGING_MAX_RUNS_PER_COMMIT=$bad_cap, got $status" >&2
    exit 1
  fi
  assert_dispatches ""
done

echo 'dispatch-staging-producers.test.sh: ok'
