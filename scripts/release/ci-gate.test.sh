#!/bin/bash
# ci-gate.test.sh proves the release gate refuses a commit without a passing
# TestBrowserFormatUpgrade result, and accepts the same commit when chromium
# and webkit both passed at that revision. A stub gh serves the fixtures, so
# the test never contacts GitHub and never publishes.
set -euo pipefail

repo_dir=$(cd -- "$(dirname -- "$0")/../.." && pwd)
script="$repo_dir/scripts/release/ci-gate.sh"
sha=0123456789abcdef0123456789abcdef01234567
other=fedcba9876543210fedcba9876543210fedcba98
temp_dir=$(mktemp -d)
cleanup() {
  rm -rf "$temp_dir"
}
trap cleanup EXIT HUP INT TERM

mkdir -p "$temp_dir/bin" "$temp_dir/home"

cat > "$temp_dir/bin/gh" <<'EOF'
#!/bin/bash
set -euo pipefail
jq_expr=""
url=""
prev=""
for arg in "$@"; do
  if [[ "$prev" == "--jq" ]]; then
    jq_expr="$arg"
  fi
  case "$arg" in
    repos/*) url="$arg" ;;
  esac
  prev="$arg"
done
if [[ -z "$url" ]]; then
  echo "stub gh: no url in: $*" >&2
  exit 1
fi
case "$url" in
  repos/*/actions/workflows/ci.yml/runs*)
    body="${GH_STUB_DIR:?}/ci-runs.json" ;;
  repos/*/actions/workflows/e2e.yml/runs*)
    body="${GH_STUB_DIR:?}/e2e-runs.json" ;;
  repos/*/commits/*/check-runs*)
    body="${GH_STUB_DIR:?}/check-runs.json" ;;
  repos/*/actions/jobs/*/logs)
    id=${url#*jobs/}
    id=${id%%/*}
    body="${GH_STUB_DIR:?}/logs/${id}"
    if [[ ! -f "$body" ]]; then
      echo "stub gh: no log for job ${id}" >&2
      exit 1
    fi
    cat "$body"
    exit 0
    ;;
  repos/*/commits/*)
    body="${GH_STUB_DIR:?}/commit.json" ;;
  *)
    echo "stub gh: unhandled url ${url}" >&2
    exit 1
    ;;
esac
if [[ ! -f "$body" ]]; then
  echo "stub gh: missing fixture ${body} for ${url}" >&2
  exit 1
fi
if [[ -n "$jq_expr" ]]; then
  jq -r "$jq_expr" "$body"
else
  cat "$body"
fi
EOF
chmod 755 "$temp_dir/bin/gh"

write_workflows() {
  local dir="$1"
  mkdir -p "$dir/logs"
  cat > "$dir/commit.json" <<EOF
{"sha":"${sha}"}
EOF
  cat > "$dir/ci-runs.json" <<EOF
{"workflow_runs":[{"event":"workflow_dispatch","html_url":"https://example.test/ci/${sha}","pull_requests":[]}]}
EOF
  cat > "$dir/e2e-runs.json" <<EOF
{"workflow_runs":[{"event":"pull_request","html_url":"https://example.test/e2e/${sha}","pull_requests":[{"base":{"ref":"release"}}]}]}
EOF
}

pass_log() {
  printf '%s\n' "--- PASS: TestBrowserFormatUpgrade (40.49s)" "PASS"
}

fail_log() {
  printf '%s\n' "--- FAIL: TestBrowserFormatUpgrade (205.87s)" "FAIL"
}

check_run() {
  local id="$1" name="$2" head="$3" conclusion="$4"
  printf '{"id":%s,"name":"%s","conclusion":"%s","head_sha":"%s","html_url":"https://example.test/jobs/%s"}' \
    "$id" "$name" "$conclusion" "$head" "$id"
}

run_gate() {
  local dir="$1"
  shift
  env -i PATH="$temp_dir/bin:/usr/bin:/bin" HOME="$temp_dir/home" \
    GITHUB_REPOSITORY=s4wave/spacewave \
    GH_STUB_DIR="$dir" \
    "$@" \
    bash "$script" "$sha"
}

expect_refuse() {
  local name="$1"
  local dir="$2"
  shift 2
  local out="$temp_dir/${name}.out"
  local err="$temp_dir/${name}.err"
  set +e
  run_gate "$dir" >"$out" 2>"$err"
  local status=$?
  set -e
  if [[ "$status" -eq 0 ]]; then
    echo "FAIL: ${name} was accepted" >&2
    cat "$out" "$err" >&2
    exit 1
  fi
  local needle
  for needle in "$@"; do
    if ! grep -q -F -- "$needle" "$err"; then
      echo "FAIL: ${name} stderr missing: ${needle}" >&2
      cat "$err" >&2
      exit 1
    fi
  done
  if grep -q -F -- "TestBrowserFormatUpgrade passed" "$out"; then
    echo "FAIL: ${name} reported a pass" >&2
    cat "$out" >&2
    exit 1
  fi
  echo "REFUSE ${name}:"
  cat "$err"
}

expect_pass() {
  local name="$1"
  local dir="$2"
  shift 2
  local out="$temp_dir/${name}.out"
  local err="$temp_dir/${name}.err"
  set +e
  run_gate "$dir" "$@" >"$out" 2>"$err"
  local status=$?
  set -e
  if [[ "$status" -ne 0 ]]; then
    echo "FAIL: ${name} was refused" >&2
    cat "$out" "$err" >&2
    exit 1
  fi
  local needle
  for needle in \
    "TestBrowserFormatUpgrade passed for ${sha}:" \
    "chromium: https://example.test/jobs/1" \
    "webkit: https://example.test/jobs/2"
  do
    if ! grep -q -F -- "$needle" "$out"; then
      echo "FAIL: ${name} stdout missing: ${needle}" >&2
      cat "$out" >&2
      exit 1
    fi
  done
  echo "PASS ${name}:"
  cat "$out"
}

# No upgrade result. Full CI and E2E passed. The old gate would accept this.
missing="$temp_dir/missing"
write_workflows "$missing"
printf '%s\n' '{"check_runs":[]}' > "$missing/check-runs.json"
expect_refuse missing "$missing" \
  "No passing TestBrowserFormatUpgrade result for ${sha}: chromium webkit." \
  "TestBrowserFormatUpgrade"

# A pass recorded on another commit does not cover this revision.
other_sha="$temp_dir/other-sha"
write_workflows "$other_sha"
{
  printf '%s' '{"check_runs":['
  check_run 1 "TestBrowserFormatUpgrade (chromium)" "$other" success
  printf '%s' ','
  check_run 2 "TestBrowserFormatUpgrade (webkit)" "$other" success
  printf '%s\n' ']}'
} > "$other_sha/check-runs.json"
pass_log > "$other_sha/logs/1"
pass_log > "$other_sha/logs/2"
expect_refuse other-sha "$other_sha" \
  "No passing TestBrowserFormatUpgrade result for ${sha}: chromium webkit."

# Chromium passed and the webkit job is green, but its log failed the test.
webkit_fail="$temp_dir/webkit-fail"
write_workflows "$webkit_fail"
{
  printf '%s' '{"check_runs":['
  check_run 1 "TestBrowserFormatUpgrade (chromium)" "$sha" success
  printf '%s' ','
  check_run 2 "TestBrowserFormatUpgrade (webkit)" "$sha" success
  printf '%s\n' ']}'
} > "$webkit_fail/check-runs.json"
pass_log > "$webkit_fail/logs/1"
fail_log > "$webkit_fail/logs/2"
expect_refuse webkit-fail "$webkit_fail" \
  "No passing TestBrowserFormatUpgrade result for ${sha}: webkit." \
  "TestBrowserFormatUpgrade"
if grep -q -F -- ": chromium" "$temp_dir/webkit-fail.err"; then
  echo "FAIL: webkit-fail blamed chromium" >&2
  cat "$temp_dir/webkit-fail.err" >&2
  exit 1
fi

# Both browsers passed at this revision.
passed="$temp_dir/passed"
write_workflows "$passed"
{
  printf '%s' '{"check_runs":['
  check_run 1 "TestBrowserFormatUpgrade (chromium)" "$sha" success
  printf '%s' ','
  check_run 2 "TestBrowserFormatUpgrade (webkit)" "$sha" success
  printf '%s' ','
  check_run 3 "E2E (cli)" "$sha" success
  printf '%s\n' ']}'
} > "$passed/check-runs.json"
pass_log > "$passed/logs/1"
printf '%s\n' "E2E_RELEASE_WASM_BROWSER=webkit" "--- PASS: TestBrowserFormatUpgrade (38.10s)" \
  > "$passed/logs/2"
expect_pass passed "$passed"

# skip_ci_gate does not skip the upgrade test, and does not ask for CI or E2E.
skipped="$temp_dir/skipped"
mkdir -p "$skipped/logs"
printf '%s\n' "{\"sha\":\"${sha}\"}" > "$skipped/commit.json"
printf '%s\n' '{"check_runs":[]}' > "$skipped/check-runs.json"
set +e
run_gate "$skipped" SKIP_CI_GATE=true >"$temp_dir/skipped-missing.out" 2>"$temp_dir/skipped-missing.err"
status=$?
set -e
if [[ "$status" -eq 0 ]]; then
  echo "FAIL: skip_ci_gate accepted a commit without TestBrowserFormatUpgrade" >&2
  exit 1
fi
if ! grep -q -F -- "TestBrowserFormatUpgrade" "$temp_dir/skipped-missing.err"; then
  echo "FAIL: skip_ci_gate refusal did not name TestBrowserFormatUpgrade" >&2
  cat "$temp_dir/skipped-missing.err" >&2
  exit 1
fi
echo "REFUSE skip_ci_gate without TestBrowserFormatUpgrade:"
cat "$temp_dir/skipped-missing.err"

cp "$passed/check-runs.json" "$skipped/check-runs.json"
cp "$passed/logs/1" "$skipped/logs/1"
cp "$passed/logs/2" "$skipped/logs/2"
expect_pass skip-ci-gate "$skipped" SKIP_CI_GATE=true
if grep -q -F -- "Full ci.yml passed" "$temp_dir/skip-ci-gate.out"; then
  echo "FAIL: skip_ci_gate still required the CI workflow" >&2
  exit 1
fi

echo "ci-gate.test.sh: ok"
