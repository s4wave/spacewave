#!/bin/bash
set -euo pipefail

# Usage: upload-draft-release.sh <tag> <notes file> <asset file>...
#
# Creates the draft GitHub release <tag>, or updates it while it is still a
# draft, uploads the assets with --clobber and prunes every other asset with
# prune-draft-release-assets.sh, so the draft holds exactly this run's output.
#
# Fails before any edit or upload when <tag>'s release is already published:
# gh release edit --draft would otherwise pull the release users download back
# into a draft. A missing release is created as a draft.

if [ "$#" -lt 3 ]; then
  echo "usage: $0 <tag> <notes file> <asset file>..." >&2
  exit 2
fi
tag=$1
notes=$2
shift 2

if is_draft=$(gh release view "$tag" --json isDraft --jq .isDraft 2> /dev/null); then
  if [ "$is_draft" != "true" ]; then
    echo "release $tag is already published (isDraft=$is_draft); refusing to edit or upload" >&2
    exit 1
  fi
  gh release edit "$tag" --title "$tag" --notes-file "$notes" --draft
else
  gh release create "$tag" --title "$tag" --notes-file "$notes" --draft
fi

gh release upload "$tag" "$@" --clobber
bash "$(dirname -- "$0")/prune-draft-release-assets.sh" "$tag" "$@"
