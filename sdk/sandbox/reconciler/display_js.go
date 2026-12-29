//go:build !tinygo && (js || wasip1)

package s4wave_sandbox_reconciler

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	display_virtual "github.com/s4wave/spacewave/media/display/virtual"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// startVirtualDisplayController is a no-op on browser and WASI targets.
func startVirtualDisplayController(
	_ context.Context,
	_ *logrus.Entry,
	_ bus.Bus,
	_ peer.ID,
	_ string,
	_ *display_virtual.SessionRegistry,
	_ string,
) (string, func(), error) {
	return "", func() {}, nil
}
