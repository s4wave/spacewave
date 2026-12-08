//go:build !tinygo && (js || wasip1)

package s4wave_forge_world

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
)

// osImageFactories returns no factories: the Spacewave OS image controllers
// need native s4db volumes, which this platform lacks.
func osImageFactories(bus.Bus) []controller.Factory {
	return nil
}
