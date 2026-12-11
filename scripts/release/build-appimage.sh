#!/bin/bash
set -euo pipefail
ARCH="${1:-amd64}"
VERSION="${2:-}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"

case "$ARCH" in
  amd64|arm64) ;;
  *) echo "ERROR: unsupported ARCH: $ARCH (want amd64 or arm64)" >&2; exit 1 ;;
esac

BINARY="$REPO_ROOT/.tmp/dist/linux-${ARCH}/spacewave"
HELPER="$REPO_ROOT/dist/helper/linux-${ARCH}/spacewave-helper"
ICONS="$REPO_ROOT/.tmp/icons"
ICON="$ICONS/icon-256.png"
METAINFO_TEMPLATE="$REPO_ROOT/templates/release/linux/us.aperture.spacewave.metainfo.xml"
OUT="$REPO_ROOT/dist/installers"
APPDIR="$REPO_ROOT/.tmp/Spacewave.AppDir-${ARCH}"

if [ ! -f "$BINARY" ]; then
  echo "ERROR: missing entrypoint binary: $BINARY" >&2
  exit 1
fi

rm -rf "$APPDIR"
mkdir -p "$OUT" "$APPDIR/usr/bin"

# 1. Copy entrypoint binary.
cp "$BINARY" "$APPDIR/usr/bin/spacewave"

# 2. Copy helper binary.
if [ -f "$HELPER" ]; then
  cp "$HELPER" "$APPDIR/usr/bin/spacewave-helper"
fi

# 3. Copy the desktop entry and icons. appimagetool reads the entry and the
#    icon it names from the AppDir root, and a file manager reads .DirIcon as
#    the AppImage's thumbnail. A tool that integrates the AppImage into the
#    desktop copies the usr/share tree, so the same entry and each icon size
#    also sit at their XDG paths.
cp "$ICON" "$APPDIR/spacewave.png"
ln -s spacewave.png "$APPDIR/.DirIcon"
cp "$REPO_ROOT/.tmp/spacewave.desktop" "$APPDIR/spacewave.desktop"
mkdir -p "$APPDIR/usr/share/applications"
cp "$REPO_ROOT/.tmp/spacewave.desktop" "$APPDIR/usr/share/applications/spacewave.desktop"
for size in 16 32 48 64 128 256 512; do
  if [ -f "$ICONS/icon-${size}.png" ]; then
    mkdir -p "$APPDIR/usr/share/icons/hicolor/${size}x${size}/apps"
    cp "$ICONS/icon-${size}.png" "$APPDIR/usr/share/icons/hicolor/${size}x${size}/apps/spacewave.png"
  fi
done

# 4. Describe the app to software centers and AppImage managers with AppStream
#    metainfo. A release names its version and date; a build without a version
#    ships no release entry.
RELEASES=""
if [ -n "$VERSION" ]; then
  RELEASE_DATE="$(date -u -d "@${SOURCE_DATE_EPOCH:-$(date +%s)}" +%Y-%m-%d 2>/dev/null \
    || date -u -r "${SOURCE_DATE_EPOCH:-$(date +%s)}" +%Y-%m-%d)"
  RELEASES="<releases><release version=\"$VERSION\" date=\"$RELEASE_DATE\"/></releases>"
fi
mkdir -p "$APPDIR/usr/share/metainfo"
sed -e "s|{{RELEASES}}|$RELEASES|" "$METAINFO_TEMPLATE" \
  > "$APPDIR/usr/share/metainfo/us.aperture.spacewave.metainfo.xml"

# 5. AppRun is the launcher itself. The runtime executes AppRun, and a link
#    needs no shell on the host.
ln -s usr/bin/spacewave "$APPDIR/AppRun"

# 6. Pack via spacewave-builder container. appimagetool is a Linux binary
#    not available on darwin / windows hosts, so we run it inside the same
#    image used for helper cross-compilation (docker cp pattern, no bind
#    mounts -- works on Lima / colima / Docker Desktop the same way).
APPIMAGE="$OUT/spacewave-linux-${ARCH}.AppImage"
IMAGE="spacewave-builder"

# appimagetool's --runtime-arch flag takes the GOARCH-style suffix that matches
# the embedded runtime filename shipped inside appimagetool. It accepts
# x86_64/aarch64/armhf/i686; we pass the target arch via ARCH env.
case "$ARCH" in
  amd64) APPIMAGE_ARCH="x86_64" ;;
  arm64) APPIMAGE_ARCH="aarch64" ;;
esac

if ! docker image inspect "$IMAGE" >/dev/null 2>&1; then
  echo "=== building $IMAGE image ==="
  docker build --platform linux/amd64 -t "$IMAGE" "$REPO_ROOT/desktop/"
fi

echo "=== [appimage/$ARCH] start container ==="
# appimagetool records a set VERSION in the entry as X-AppImage-Version.
CONTAINER_ENV=(-e ARCH="$APPIMAGE_ARCH" -e APPIMAGE_EXTRACT_AND_RUN=1)
if [ -n "$VERSION" ]; then
  CONTAINER_ENV+=(-e VERSION="$VERSION")
fi
CID="$(docker create --platform linux/amd64 --rm \
    "${CONTAINER_ENV[@]}" \
    "$IMAGE" tail -f /dev/null)"
trap "docker rm -f '$CID' >/dev/null 2>&1 || true" EXIT
docker start "$CID" >/dev/null

echo "=== [appimage/$ARCH] copy AppDir ==="
docker exec "$CID" mkdir -p /work
docker cp "$APPDIR/." "$CID":/work/AppDir/

echo "=== [appimage/$ARCH] validate metainfo ==="
docker exec "$CID" appstreamcli validate --no-net \
    /work/AppDir/usr/share/metainfo/us.aperture.spacewave.metainfo.xml

# The runtime is the image's pinned copy, so the pack step downloads nothing.
# --no-appstream skips appimagetool's own metadata check, which looks only for
# the legacy name spacewave.appdata.xml; the step above validated the file.
echo "=== [appimage/$ARCH] pack ==="
docker exec "$CID" appimagetool --no-appstream \
    --runtime-file "/opt/appimage-runtime/runtime-${APPIMAGE_ARCH}" \
    /work/AppDir /work/out.AppImage

echo "=== [appimage/$ARCH] copy artifact ==="
docker cp "$CID:/work/out.AppImage" "$APPIMAGE"

docker rm -f "$CID" >/dev/null
trap - EXIT

echo "Built: $APPIMAGE"
