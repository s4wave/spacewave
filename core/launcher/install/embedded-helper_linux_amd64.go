package launcher_install

import "embed"

// helperFS holds the helper and version stamp the build placed for this architecture.
//
//go:embed all:helper/linux-amd64
var helperFS embed.FS

// helperDir is the helperFS directory holding this architecture's helper.
const helperDir = "helper/linux-amd64"
