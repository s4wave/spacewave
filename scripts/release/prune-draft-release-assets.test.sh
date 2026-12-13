#!/bin/bash
set -euo pipefail

# Test for scripts/release/prune-draft-release-assets.sh. A stubbed gh serves
# a fixture release and records delete-asset calls, so the test proves which
# names the script deletes without reaching GitHub.

repo_dir=$(cd -- "$(dirname -- "$0")/../.." && pwd)
script="$repo_dir/scripts/release/prune-draft-release-assets.sh"
temp_dir=$(mktemp -d)
cleanup() {
  rm -rf "$temp_dir"
}
trap cleanup EXIT HUP INT TERM

mkdir -p "$temp_dir/bin" "$temp_dir/out/installers" "$temp_dir/out/cli"
cat > "$temp_dir/bin/gh" <<'EOF'
#!/bin/bash
set -euo pipefail
case "$*" in
  *"--json isDraft"*) echo "${FIXTURE_DRAFT:?}" ;;
  *"--json assets"*) cat "${FIXTURE_ASSETS:?}" ;;
  "release delete-asset "*) echo "$4" >> "${DELETE_LOG:?}" ;;
  *) echo "unexpected gh $*" >&2; exit 1 ;;
esac
EOF
chmod +x "$temp_dir/bin/gh"
export PATH="$temp_dir/bin:$PATH"
export FIXTURE_ASSETS="$temp_dir/assets.txt"
export DELETE_LOG="$temp_dir/deleted.txt"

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
FIXTURE_DRAFT=true bash "$script" v0.0.0 "${uploaded[@]}" > /dev/null
expected=$'spacewave-linux-amd64.AppImage\nspacewave-linux-arm64.AppImage'
if [ "$(cat "$DELETE_LOG")" != "$expected" ]; then
  echo "draft prune deleted:" >&2
  cat "$DELETE_LOG" >&2
  exit 1
fi

# A published release fails and loses nothing.
: > "$DELETE_LOG"
if FIXTURE_DRAFT=false bash "$script" v0.0.0 "${uploaded[@]}" 2> /dev/null; then
  echo "prune accepted a published release" >&2
  exit 1
fi
if [ -s "$DELETE_LOG" ]; then
  echo "prune deleted assets from a published release" >&2
  exit 1
fi

# An empty upload set fails instead of emptying the draft.
if FIXTURE_DRAFT=true bash "$script" v0.0.0 2> /dev/null; then
  echo "prune accepted an empty upload set" >&2
  exit 1
fi

echo 'prune-draft-release-assets.test.sh: ok'
