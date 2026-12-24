//go:build !tinygo && (js || wasip1)

package s4wave_sandbox_reconciler

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// startSandboxGuestHandler does nothing on targets without a host SandboxRuntime.
func startSandboxGuestHandler(
	_ context.Context,
	_ *logrus.Entry,
	_ bus.Bus,
	_ peer.ID,
	_ string,
	_ string,
	_ *guestAttacher,
) func() {
	return func() {}
}
