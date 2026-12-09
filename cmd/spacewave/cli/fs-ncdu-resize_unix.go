//go:build !js && !windows

package spacewave_cli

import (
	"os"
	"os/signal"
	"syscall"
)

// watchTerminalResize returns a channel signaled on terminal resize (SIGWINCH)
// and a stop function.
func watchTerminalResize() (<-chan os.Signal, func()) {
	// Subscribe to SIGWINCH and return a cleanup callback.
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGWINCH)
	return ch, func() { signal.Stop(ch) }
}
