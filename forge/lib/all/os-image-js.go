//go:build js || wasip1

package forge_lib

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller/resolver/static"
)

// addOSImageFactories registers nothing: the Spacewave OS image controllers
// need native s4db volumes, which this platform lacks.
func addOSImageFactories(bus.Bus, *static.Resolver) {}
