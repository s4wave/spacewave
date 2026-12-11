#!/bin/bash
set -euo pipefail

# gen-homebrew-cask.sh emits a Homebrew Cask definition for a published
# Spacewave macOS release.
#
# Usage:
#   gen-homebrew-cask.sh VERSION SHA256_ARM64 SHA256_AMD64 [OUTPUT_PATH]

VERSION="${1:?usage: gen-homebrew-cask.sh VERSION SHA256_ARM64 SHA256_AMD64 [OUTPUT_PATH]}"
SHA256_ARM64="${2:?usage: gen-homebrew-cask.sh VERSION SHA256_ARM64 SHA256_AMD64 [OUTPUT_PATH]}"
SHA256_AMD64="${3:?usage: gen-homebrew-cask.sh VERSION SHA256_ARM64 SHA256_AMD64 [OUTPUT_PATH]}"
OUTPUT_PATH="${4:-}"

VERSION="${VERSION#v}"

render_cask() {
  cat <<EOF
cask "spacewave" do
  arch arm: "arm64", intel: "amd64"

  version "${VERSION}"
  sha256 arm:   "${SHA256_ARM64}",
         intel: "${SHA256_AMD64}"

  url "https://github.com/s4wave/spacewave/releases/download/v#{version}/spacewave-macos-#{arch}.dmg"
  name "Spacewave"
  desc "Local-first collaborative workspaces"
  homepage "https://spacewave.app/"

  depends_on macos: ">= :ventura"

  app "Spacewave.app"

  zap trash: [
    "~/Library/Application Support/Spacewave",
    "~/Library/Application Support/spacewave",
    "~/Library/Caches/us.aperture.spacewave",
    "~/Library/Preferences/us.aperture.spacewave.plist",
  ]
end
EOF
}

if [ -n "$OUTPUT_PATH" ]; then
  mkdir -p "$(dirname "$OUTPUT_PATH")"
  render_cask > "$OUTPUT_PATH"
else
  render_cask
fi
