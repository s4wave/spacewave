#!/bin/bash
set -euo pipefail

# Usage: dispatch-staging-producers.sh <commit> <version>
#
# Dispatches the staging entrypoint-release and plugin-release workflows for
# master <commit> when that workflow does not already have a successful or
# active run on <commit>, retrying commits whose previous runs failed or were
# cancelled up to STAGING_MAX_RUNS_PER_COMMIT total runs per workflow.
#
# Environment:
# - STAGING_MAX_RUNS_PER_COMMIT: max runs allowed per workflow for one commit
#   before stopping retries (default 3).
# - STAGING_RELEASE_REV: explicit rev input for entrypoint-release.yml
#   (defaults to current UTC timestamp YYYYMMDDHHMMSS).

if [ "$#" -ne 2 ]; then
  echo "usage: $0 <commit> <version>" >&2
  exit 2
fi
commit=$1
version=$2

max_runs=${STAGING_MAX_RUNS_PER_COMMIT:-3}
case "$max_runs" in
  '' | *[!0-9]*)
    echo "STAGING_MAX_RUNS_PER_COMMIT must be a positive integer (got '$max_runs')" >&2
    exit 2
    ;;
esac
max_runs=$((10#$max_runs))
if [ "$max_runs" -lt 1 ]; then
  echo "STAGING_MAX_RUNS_PER_COMMIT must be a positive integer (got '$max_runs')" >&2
  exit 2
fi

rev=${STAGING_RELEASE_REV:-$(date -u +%Y%m%d%H%M%S)}

# dispatch_workflow inspects existing master workflow_dispatch runs for one
# workflow on $commit and dispatches it with the remaining arguments unless it
# already has a blocking run or reached $max_runs total runs.
#
# A run blocks dispatch if it has not completed (for example queued,
# in_progress, waiting, requested, or pending) or completed with anything other
# than a retryable failure or cancellation (for example success, neutral,
# skipped, or action_required).
dispatch_workflow() {
  local workflow=$1
  shift
  local runs_json counts total_runs blocking_runs

  runs_json=$(gh run list \
    --workflow "$workflow" \
    --branch master \
    --event workflow_dispatch \
    --commit "$commit" \
    --limit 100 \
    --json databaseId,status,conclusion)

  counts=$(jq -er '
    def retryable:
      .status == "completed"
      and (.conclusion == "failure"
        or .conclusion == "cancelled"
        or .conclusion == "timed_out"
        or .conclusion == "startup_failure");
    if type != "array" then error("expected JSON array") else
      "\(length) \([.[] | select(retryable | not)] | length)"
    end
  ' <<< "$runs_json")

  read -r total_runs blocking_runs <<< "$counts"
  if [ -z "$total_runs" ] || [ -z "$blocking_runs" ]; then
    echo "unexpected run count output for $workflow on $commit" >&2
    exit 1
  fi

  if [ "$blocking_runs" -gt 0 ]; then
    echo "skipping $workflow for master $commit: already has a successful or active run ($total_runs total, $blocking_runs blocking)"
    return 0
  fi

  if [ "$total_runs" -ge "$max_runs" ]; then
    echo "skipping $workflow for master $commit: reached max $max_runs runs ($total_runs existing)"
    return 0
  fi

  local attempt=$((total_runs + 1))
  gh workflow run "$workflow" --ref master "$@"
  echo "dispatched $workflow for master $commit (attempt $attempt/$max_runs)"
}

dispatch_workflow entrypoint-release.yml \
  -f environment=staging \
  -f version="$version" \
  -f rev="$rev" \
  -f sign_artifacts=false

dispatch_workflow plugin-release.yml \
  -f environment=staging \
  -f selection=everything
