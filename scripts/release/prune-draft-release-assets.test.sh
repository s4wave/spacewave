#!/bin/bash
set -euo pipefail

# Test for scripts/release/prune-draft-release-assets.sh and
# upload-draft-release.sh. A stubbed gh serves a fixture release whose state
# (missing, true for a draft, false once published) lives in a file, and logs
# every mutating call, so the test proves what each script changes without
# reaching GitHub.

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
  "release edit "* | "release upload "*) echo "$2 $3" >> "${CALL_LOG:?}" ;;
  "release delete-asset "*)
    echo "delete-asset $4" >> "${CALL_LOG:?}"
    echo "$4" >> "${DELETE_LOG:?}"
    ;;
  *) echo "unexpected gh $*" >&2; exit 1 ;;
esac
EOF
chmod +x "$temp_dir/bin/gh"
export PATH="$temp_dir/bin:$PATH"
export FIXTURE_ASSETS="$temp_dir/assets.txt"
export DELETE_LOG="$temp_dir/deleted.txt"
export CALL_LOG="$temp_dir/calls.txt"
export FIXTURE_STATE="$temp_dir/state.txt"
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
  bash "$upload_script" v0.0.0 "$notes" "${uploaded[@]}" > /dev/null 2>&1 || echo "exit=$?" >> "$CALL_LOG"
  tr '\n' ' ' < "$CALL_LOG"
}

# A published release fails before any edit, upload or delete.
got=$(upload_calls false)
if [ "$got" != "exit=1 " ]; then
  echo "upload on a published release made calls: $got" >&2
  exit 1
fi

# An existing draft is edited, uploaded and pruned, in that order.
got=$(upload_calls true)
want="edit v0.0.0 upload v0.0.0 delete-asset spacewave-linux-amd64.AppImage delete-asset spacewave-linux-arm64.AppImage "
if [ "$got" != "$want" ]; then
  echo "upload on a draft made calls: $got" >&2
  exit 1
fi

# A missing release is created as a draft, then uploaded and pruned.
got=$(upload_calls missing)
want="create v0.0.0 upload v0.0.0 delete-asset spacewave-linux-amd64.AppImage delete-asset spacewave-linux-arm64.AppImage "
if [ "$got" != "$want" ]; then
  echo "upload on a missing release made calls: $got" >&2
  exit 1
fi

echo 'prune-draft-release-assets.test.sh: ok'
