#!/bin/bash
set -euo pipefail

# gen-winget-manifest.sh emits the three-file winget 1.6.0 manifest set for a
# published Spacewave Windows release.
#
# Usage:
#   gen-winget-manifest.sh VERSION SHA256_AMD64 SHA256_ARM64 OUTPUT_DIR

VERSION="${1:?usage: gen-winget-manifest.sh VERSION SHA256_AMD64 SHA256_ARM64 OUTPUT_DIR}"
SHA256_AMD64="${2:?usage: gen-winget-manifest.sh VERSION SHA256_AMD64 SHA256_ARM64 OUTPUT_DIR}"
SHA256_ARM64="${3:?usage: gen-winget-manifest.sh VERSION SHA256_AMD64 SHA256_ARM64 OUTPUT_DIR}"
OUTPUT_DIR="${4:?usage: gen-winget-manifest.sh VERSION SHA256_AMD64 SHA256_ARM64 OUTPUT_DIR}"

VERSION="${VERSION#v}"
SHA256_AMD64="$(printf '%s' "$SHA256_AMD64" | tr '[:lower:]' '[:upper:]')"
SHA256_ARM64="$(printf '%s' "$SHA256_ARM64" | tr '[:lower:]' '[:upper:]')"
PACKAGE_ID="ApertureRobotics.Spacewave"
BASE_URL="https://github.com/s4wave/spacewave/releases/download/v${VERSION}"

mkdir -p "$OUTPUT_DIR"

cat <<EOF > "$OUTPUT_DIR/${PACKAGE_ID}.yaml"
PackageIdentifier: ${PACKAGE_ID}
PackageVersion: ${VERSION}
DefaultLocale: en-US
ManifestType: version
ManifestVersion: 1.6.0
EOF

cat <<EOF > "$OUTPUT_DIR/${PACKAGE_ID}.installer.yaml"
PackageIdentifier: ${PACKAGE_ID}
PackageVersion: ${VERSION}
InstallerType: exe
Scope: user
InstallModes:
  - silent
InstallerSwitches:
  Silent: install --silent
  SilentWithProgress: install --silent
UpgradeBehavior: install
Installers:
  - Architecture: x64
    InstallerUrl: ${BASE_URL}/spacewave-windows-amd64.exe
    InstallerSha256: ${SHA256_AMD64}
  - Architecture: arm64
    InstallerUrl: ${BASE_URL}/spacewave-windows-arm64.exe
    InstallerSha256: ${SHA256_ARM64}
ManifestType: installer
ManifestVersion: 1.6.0
EOF

cat <<EOF > "$OUTPUT_DIR/${PACKAGE_ID}.locale.en-US.yaml"
PackageIdentifier: ${PACKAGE_ID}
PackageVersion: ${VERSION}
PackageLocale: en-US
Publisher: Aperture Robotics, LLC.
PublisherUrl: https://aperture.us/
PackageName: Spacewave
PackageUrl: https://spacewave.app/
License: Proprietary
ShortDescription: Local-first collaborative workspaces
ManifestType: defaultLocale
ManifestVersion: 1.6.0
EOF
