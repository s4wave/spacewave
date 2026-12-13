#!/bin/bash
set -euo pipefail

# Usage: prune-draft-release-assets.sh <tag> <uploaded file>...
#
# Deletes every asset on the draft GitHub release <tag> whose name is not the
# basename of an uploaded file, so the draft holds exactly this run's output.
# gh release upload --clobber replaces same-name assets but keeps assets a
# build no longer makes, such as the AppImages 0.57.34 stopped producing.
#
# Contract:
# - Fails without deleting anything when the release is not a draft: a
#   published release is what users download, so it is never pruned.
# - Fails when no uploaded file is given, which would otherwise empty the draft.
# - Keeps bifrost_* archives. tag-assets.yml attaches them to the same tag's
#   release after the release-tag step, while the release is still a draft.
# Reads the release twice and deletes one asset per stale name.

if [ "$#" -lt 2 ]; then
  echo "usage: $0 <tag> <uploaded file>..." >&2
  exit 2
fi
tag=$1
shift

uploaded=""
for path in "$@"; do
  uploaded="${uploaded}$(basename -- "$path")
"
done

is_draft=$(gh release view "$tag" --json isDraft --jq .isDraft)
if [ "$is_draft" != "true" ]; then
  echo "release $tag is not a draft (isDraft=$is_draft); refusing to prune" >&2
  exit 1
fi

current=$(gh release view "$tag" --json assets --jq '.assets[].name')
while IFS= read -r name; do
  [ -n "$name" ] || continue
  if grep -Fxq -- "$name" <<< "$uploaded"; then
    continue
  fi
  case "$name" in
    bifrost_*) continue ;;
  esac
  echo "deleting stale asset $name from draft $tag"
  gh release delete-asset "$tag" "$name" --yes
done <<EOF
$current
EOF
