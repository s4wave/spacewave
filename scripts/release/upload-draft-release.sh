#!/bin/bash
set -euo pipefail

# Usage: upload-draft-release.sh <tag> <notes file> <asset file>...
#
# Creates the draft GitHub release <tag>, or updates it while it is still a
# draft, uploads each asset with --clobber and bounded retries, and prunes
# every other asset with prune-draft-release-assets.sh, so the draft holds
# exactly this run's output.
#
# Fails before any edit or upload when <tag>'s release is already published:
# gh release edit --draft would otherwise pull the release users download back
# into a draft. A missing release is created as a draft.
#
# Environment:
# - UPLOAD_MAX_ATTEMPTS: total attempts per asset before failing (default 4).
# - UPLOAD_RETRY_DELAY_SECONDS: initial retry delay in seconds, doubled after
#   each failed attempt (default 5; set 0 for immediate retries in tests).

if [ "$#" -lt 3 ]; then
  echo "usage: $0 <tag> <notes file> <asset file>..." >&2
  exit 2
fi
tag=$1
notes=$2
shift 2

max_attempts=${UPLOAD_MAX_ATTEMPTS:-4}
case "$max_attempts" in
  '' | *[!0-9]*)
    echo "UPLOAD_MAX_ATTEMPTS must be a positive integer (got '$max_attempts')" >&2
    exit 2
    ;;
esac
max_attempts=$((10#$max_attempts))
if [ "$max_attempts" -lt 1 ]; then
  echo "UPLOAD_MAX_ATTEMPTS must be a positive integer (got '$max_attempts')" >&2
  exit 2
fi

retry_delay=${UPLOAD_RETRY_DELAY_SECONDS:-5}
case "$retry_delay" in
  '' | *[!0-9]*)
    echo "UPLOAD_RETRY_DELAY_SECONDS must be a non-negative integer (got '$retry_delay')" >&2
    exit 2
    ;;
esac
retry_delay=$((10#$retry_delay))

if is_draft=$(gh release view "$tag" --json isDraft --jq .isDraft 2> /dev/null); then
  if [ "$is_draft" != "true" ]; then
    echo "release $tag is already published (isDraft=$is_draft); refusing to edit or upload" >&2
    exit 1
  fi
  gh release edit "$tag" --title "$tag" --notes-file "$notes" --draft
else
  gh release create "$tag" --title "$tag" --notes-file "$notes" --draft
fi

# upload_asset uploads one file to the draft release, retrying failed attempts
# with exponential backoff. It returns the failing exit status when retries are
# exhausted so permanent errors fail cleanly without masking the exit code.
upload_asset() {
  local asset=$1
  local name
  name=$(basename -- "$asset")
  local attempt=1
  local delay=$retry_delay
  local status=0

  while true; do
    status=0
    gh release upload "$tag" "$asset" --clobber || status=$?
    if [ "$status" -eq 0 ]; then
      return 0
    fi

    if [ "$attempt" -ge "$max_attempts" ]; then
      echo "failed to upload $name to $tag after $attempt attempt(s) (exit $status)" >&2
      return "$status"
    fi

    echo "upload of $name to $tag failed (attempt $attempt/$max_attempts, exit $status); retrying in ${delay}s" >&2
    if [ "$delay" -gt 0 ]; then
      sleep "$delay"
    fi
    attempt=$((attempt + 1))
    delay=$((delay * 2))
  done
}

for asset in "$@"; do
  upload_asset "$asset"
done

bash "$(dirname -- "$0")/prune-draft-release-assets.sh" "$tag" "$@"
