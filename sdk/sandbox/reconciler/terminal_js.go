//go:build tinygo || js || wasip1

package s4wave_sandbox_reconciler

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// startSandboxTerminalHandler is a no-op on non-native targets without a
// host SandboxRuntime.
func startSandboxTerminalHandler(
	_ context.Context,
	_ *logrus.Entry,
	_ bus.Bus,
	_ peer.ID,
	_ string,
	_ string,
	_ forge_sandbox.SandboxRuntime,
	_ string,
) func() {
	return func() {}
}
