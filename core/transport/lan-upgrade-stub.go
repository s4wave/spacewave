//go:build js || tinygo

package transport

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	transport_controller "github.com/s4wave/spacewave/net/transport/controller"
	"github.com/sirupsen/logrus"
)

// startLANUpgrade is a no-op on browser/WASM targets where raw UDP sockets are
// unavailable.
func (t *SessionTransport) startLANUpgrade(
	context.Context,
	*logrus.Entry,
	bus.Bus,
	*transport_controller.Controller,
	bool,
) (func(), error) {
	return nil, nil
}
