#!/usr/bin/env bash
# ci-gate refuses a production release of a commit unless
# TestBrowserFormatUpgrade has passed on that exact revision in chromium and
# webkit. Unless SKIP_CI_GATE=true, it also requires a successful full run of
# the CI and E2E workflows on that commit.
#
# A full workflow run is a dispatched run, or a pull request run into release.
# Release lands that pull request by fast-forward, so the run's head commit is
# the released commit. SKIP_CI_GATE skips only that workflow wait.
#
# A passing browser result is a successful Actions check on that commit whose
# name contains TestBrowserFormatUpgrade, whose log contains a passing line for
# that test, and which names one browser in the job name or as
# E2E_RELEASE_WASM_BROWSER. The release client runs in both browsers. A pass in
# chromium does not cover webkit, and a result for any other commit does not
# count.
#
# Usage: GH_TOKEN=... ci-gate.sh <commit>
set -euo pipefail

if [[ $# -ne 1 || -z "${1:-}" ]]; then
  echo "usage: ci-gate.sh <commit>" >&2
  exit 2
fi

commit="$1"
repo="${GITHUB_REPOSITORY:?GITHUB_REPOSITORY is required}"

if [[ ! "$commit" =~ ^[0-9a-fA-F]{7,40}$ ]]; then
  echo "ci-gate: bad commit: ${commit}" >&2
  exit 2
fi
commit=$(printf '%s' "$commit" | tr '[:upper:]' '[:lower:]')

# Resolve a short SHA so the result lookup cannot match a different revision.
resolved=$(gh api "repos/${repo}/commits/${commit}" --jq .sha)
resolved=$(printf '%s' "$resolved" | tr '[:upper:]' '[:lower:]' | tr -d '[:space:]')
if [[ ! "$resolved" =~ ^[0-9a-f]{40}$ ]]; then
  echo "ci-gate: ${commit} did not resolve to a commit" >&2
  exit 1
fi
if [[ ${#commit} -eq 40 && "$resolved" != "$commit" ]]; then
  echo "ci-gate: ${commit} resolved to ${resolved}" >&2
  exit 1
fi
commit="$resolved"

# full_workflow refuses unless this commit has a successful full run.
full_workflow() {
  local workflow="$1"
  local runs
  runs=$(gh api --paginate     "repos/${repo}/actions/workflows/${workflow}/runs?head_sha=${commit}&status=success&per_page=100"     --jq '.workflow_runs[]
      | select(.event == "workflow_dispatch"
        or (.event == "pull_request" and any(.pull_requests[]; .base.ref == "release")))
      | .html_url')
  if [[ -z "$runs" ]]; then
    echo "No successful full ${workflow} run for ${commit}. Open a pull request" >&2
    echo "into release and let its checks pass, or dispatch again with" >&2
    echo "skip_ci_gate to deploy anyway." >&2
    exit 1
  fi
  echo "Full ${workflow} passed for ${commit}:"
  echo "$runs"
}

if [[ "${SKIP_CI_GATE:-}" == "true" ]]; then
  echo "skip_ci_gate set; full CI and E2E runs are not required"
else
  for workflow in ci.yml e2e.yml; do
    full_workflow "$workflow"
  done
fi

# browser_from_name prints chromium or webkit when the job is that browser's
# upgrade test, and returns 1 when the name names neither or both.
browser_from_name() {
  local name lower webkit chromium
  name="$1"
  lower=$(printf '%s' "$name" | tr '[:upper:]' '[:lower:]')
  case "$lower" in
    *testbrowserformatupgrade*) ;;
    *) return 1 ;;
  esac
  webkit=0
  chromium=0
  case "$lower" in
    *webkit*) webkit=1 ;;
  esac
  case "$lower" in
    *chromium*) chromium=1 ;;
  esac
  if [[ "$webkit" == 1 && "$chromium" == 1 ]]; then
    return 1
  fi
  if [[ "$webkit" == 1 ]]; then
    printf '%s\n' webkit
    return 0
  fi
  if [[ "$chromium" == 1 ]]; then
    printf '%s\n' chromium
    return 0
  fi
  return 1
}

# browser_from_log prints the single browser the test run recorded.
browser_from_log() {
  local log webkit chromium
  log="$1"
  webkit=0
  chromium=0
  if [[ "$log" == *"E2E_RELEASE_WASM_BROWSER=webkit"* ]]; then
    webkit=1
  fi
  if [[ "$log" == *"E2E_RELEASE_WASM_BROWSER=chromium"* ]]; then
    chromium=1
  fi
  if [[ "$webkit" == 1 && "$chromium" == 1 ]]; then
    return 1
  fi
  if [[ "$webkit" == 1 ]]; then
    printf '%s\n' webkit
    return 0
  fi
  if [[ "$chromium" == 1 ]]; then
    printf '%s\n' chromium
    return 0
  fi
  return 1
}

# passed_log reports whether the log passed TestBrowserFormatUpgrade.
passed_log() {
  local log="$1"
  case "$log" in
    *"--- PASS: TestBrowserFormatUpgrade"*) ;;
    *) return 1 ;;
  esac
  case "$log" in
    *"--- FAIL: TestBrowserFormatUpgrade"*|*"--- SKIP: TestBrowserFormatUpgrade"*)
      return 1
      ;;
  esac
  return 0
}

chromium_url=""
webkit_url=""

checks=$(gh api --paginate   "repos/${repo}/commits/${commit}/check-runs?per_page=100"   --jq ".check_runs[] | select(.conclusion == \"success\" and .head_sha == \"${commit}\") | [.id, .name, .html_url] | @tsv")

while IFS=$'\t' read -r id name url; do
  [[ -n "$id" ]] || continue
  case "$id" in
    *[!0-9]*) continue ;;
  esac
  [[ -n "$url" ]] || continue
  lower=$(printf '%s' "$name" | tr '[:upper:]' '[:lower:]')
  case "$lower" in
    *testbrowserformatupgrade*) ;;
    *) continue ;;
  esac
  log=$(gh api "repos/${repo}/actions/jobs/${id}/logs" || true)
  passed_log "$log" || continue
  name_browser=$(browser_from_name "$name" || true)
  log_browser=$(browser_from_log "$log" || true)
  if [[ -n "$name_browser" && -n "$log_browser" && "$name_browser" != "$log_browser" ]]; then
    continue
  fi
  browser="${log_browser:-$name_browser}"
  [[ -n "$browser" ]] || continue
  case "$browser" in
    chromium)
      if [[ -z "$chromium_url" ]]; then
        chromium_url="$url"
      fi
      ;;
    webkit)
      if [[ -z "$webkit_url" ]]; then
        webkit_url="$url"
      fi
      ;;
  esac
done <<< "$checks"

missing=""
if [[ -z "$chromium_url" ]]; then
  missing="${missing} chromium"
fi
if [[ -z "$webkit_url" ]]; then
  missing="${missing} webkit"
fi
if [[ -n "$missing" ]]; then
  echo "No passing TestBrowserFormatUpgrade result for ${commit}:${missing}." >&2
  echo "A release must not ship until TestBrowserFormatUpgrade has passed at this revision in chromium and webkit." >&2
  exit 1
fi

echo "TestBrowserFormatUpgrade passed for ${commit}:"
echo "chromium: ${chromium_url}"
echo "webkit: ${webkit_url}"
