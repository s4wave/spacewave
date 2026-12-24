//go:build !linux

package guest_command

import (
	"os"
	"syscall"

	sandbox_command "github.com/s4wave/spacewave/forge/sandbox/command"
)

// checkPlatform reports whether this platform can supervise commands.
func checkPlatform() error { return sandbox_command.ErrUnsupportedPlatform }

// newGroupAttr is unused: checkPlatform refuses every start.
func newGroupAttr() *syscall.SysProcAttr { return nil }

// awaitExit is unused: checkPlatform refuses every start.
func awaitExit(int) {}

// terminateGroup is unused: checkPlatform refuses every start.
func terminateGroup(int) {}

// killGroup is unused: checkPlatform refuses every start.
func killGroup(int) {}

// reapGroup is unused: checkPlatform refuses every start.
func reapGroup(int) {}

// exitStatus is unused: checkPlatform refuses every start.
func exitStatus(state *os.ProcessState) (int32, int32) { return int32(state.ExitCode()), 0 }
