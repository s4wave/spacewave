//go:build !js && windows

package spacewave_cli

import "os"

// watchTerminalResize returns an inactive channel on platforms without SIGWINCH.
func watchTerminalResize() (<-chan os.Signal, func()) {
	// Return a nil channel that never fires.
	return nil, func() {}
}
