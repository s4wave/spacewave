//go:build !tinygo && (js || wasip1)

package s4wave_sandbox_reconciler

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// startSandboxCommandHandler is a no-op on non-native targets, which run no
// sandbox that supervises commands.
func startSandboxCommandHandler(
	_ context.Context,
	_ *logrus.Entry,
	_ bus.Bus,
	_ peer.ID,
	_ string,
	_ string,
	_ *guestAttacher,
	_ func(ctx context.Context, rev uint64) error,
) func() {
	return func() {}
}
