#!/usr/bin/env bash
# Builds ../apriltag.wasm from the pinned AprilTag release and shim.c with zig's
# wasm32-wasi target. Run it from any directory; it needs curl, shasum and zig.
set -euo pipefail

version=3.4.5
sha256=3749f48220db78c29c375a373861f4e1f4138e5dbae3c298584e96cfcc556515
here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# Fetch and check the release source.
curl -sSL -o "$work/apriltag.tar.gz" "https://github.com/AprilRobotics/apriltag/archive/refs/tags/v$version.tar.gz"
echo "$sha256  $work/apriltag.tar.gz" | shasum -a 256 -c -
tar -xzf "$work/apriltag.tar.gz" -C "$work"
src="$work/apriltag-$version"

# Link the detector, pose estimate and tag36h11 family as a WASI reactor.
cd "$src"
common=$(ls common/*.c | grep -vE '/(getopt|pjpeg|pjpeg-idct)\.c$')
zig cc -target wasm32-wasi -O2 -mexec-model=reactor \
	-D_WASI_EMULATED_PROCESS_CLOCKS -lwasi-emulated-process-clocks \
	-Wl,--gc-sections -s -I. \
	-o "$here/../apriltag.wasm" \
	"$here/shim.c" apriltag.c apriltag_pose.c apriltag_quad_thresh.c tag36h11.c $common
cp LICENSE.md "$here/../LICENSE.apriltag.md"
