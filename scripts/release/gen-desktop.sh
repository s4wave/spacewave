#!/bin/bash
set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
mkdir -p "$REPO_ROOT/.tmp"

# The entry is installed as spacewave.desktop. Its base name and
# StartupWMClass must equal the identity the Electron windows report (the
# Wayland app_id and the X11 WM_CLASS), which Electron derives from the app
# name "Spacewave" as "spacewave". A desktop shell matches a window to its
# launcher, icon and pinned entry only through that identity.
cat > "$REPO_ROOT/.tmp/spacewave.desktop" <<'DESKTOP'
[Desktop Entry]
Type=Application
Name=Spacewave
Comment=Self-host anything in the browser
Exec=spacewave
Icon=spacewave
Terminal=false
Categories=Network;P2P;FileTransfer;
Keywords=self-hosted;cloud;sync;files;drive;p2p;local-first;
StartupNotify=true
StartupWMClass=spacewave
DESKTOP
echo "Generated $REPO_ROOT/.tmp/spacewave.desktop"
